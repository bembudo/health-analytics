package main

import (
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log"
	"math"
	"net"
	"net/http"
	"sync/atomic"
	"time"
)

//go:embed web/*.html web/static/*
var webFiles embed.FS

var pageTemplates = template.Must(template.New("").Funcs(template.FuncMap{
	"count": formatCount,
	"add":   func(a, b float64) float64 { return a + b },
	"sub":   func(a, b float64) float64 { return a - b },
}).ParseFS(webFiles, "web/*.html"))

var dashboardRefreshSeconds atomic.Int64

var configuredEndpoints atomic.Pointer[map[string]int]

var checkKinds = []string{"HTTP", "DNS", "Certificate", "TCP"}

const sparklineSamples = 40

type totalView struct {
	Kind       string `json:"kind"`
	Total      int64  `json:"total"`
	Passed     int64  `json:"passed"`
	Failed     int64  `json:"failed"`
	Configured int    `json:"configured"`
}

func setConfiguredEndpoints(endpoints []EndpointConfig) {
	counts := map[string]int{}
	for _, ep := range endpoints {
		counts[checkKind(ep)]++
	}
	configuredEndpoints.Store(&counts)
}

func configuredCount(kind string) int {
	counts := configuredEndpoints.Load()
	if counts == nil {
		return 0
	}
	return (*counts)[kind]
}

type endpointView struct {
	Kind          string  `json:"kind"`
	Label         string  `json:"label"`
	Healthy       bool    `json:"healthy"`
	PingMs        *int64  `json:"pingMs"`
	Latencies     []int64 `json:"latencies"`
	DaysLeft      *int    `json:"daysLeft"`
	Expired       bool    `json:"expired"`
	Expires       string  `json:"expires"`
	LastChecked   string  `json:"lastChecked"`
	LastCheckedAt int64   `json:"lastCheckedAt"`
}

type dashboardData struct {
	Now            int64          `json:"now"`
	Generated      string         `json:"generated"`
	RefreshSeconds int64          `json:"refreshSeconds"`
	Totals         []totalView    `json:"totals"`
	Endpoints      []endpointView `json:"endpoints"`
}

type dashboardPage struct {
	Username        string
	RefreshSeconds  int64
	Version         string
	UpdateAvailable bool
	UpdateVersion   string
	UpdateURL       string
}

type dashboardRunner struct {
	server *http.Server
	port   int
}

func (runner *dashboardRunner) apply(settings DashboardConfig) {
	dashboardRefreshSeconds.Store(int64(settings.RefreshRate / time.Second))
	if runner.server != nil && runner.port == settings.Port {
		return
	}
	addr := fmt.Sprintf(":%d", settings.Port)
	server, err := startDashboard(addr)
	if err != nil {
		log.Printf("WARNING: Failed to start dashboard on %s: %v", addr, err)
		return
	}
	if runner.server != nil {
		runner.server.Close()
	}
	runner.server = server
	runner.port = settings.Port
	log.Printf("Dashboard listening on http://localhost%s", addr)
}

func startDashboard(addr string) (*http.Server, error) {
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	server := &http.Server{Handler: dashboardHandler(), ReadHeaderTimeout: 5 * time.Second}
	go func() {
		if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("WARNING: Dashboard stopped: %v", err)
		}
	}()
	return server, nil
}

func dashboardHandler() http.Handler {
	staticFiles, err := fs.Sub(webFiles, "web/static")
	if err != nil {
		log.Fatalf("Failed to load static files: %v", err)
	}
	mux := http.NewServeMux()
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(staticFiles)))
	mux.HandleFunc("GET /login", handleLoginForm)
	mux.HandleFunc("POST /login", handleLogin)
	mux.HandleFunc("POST /logout", handleLogout)
	mux.HandleFunc("GET /password", requireSession(handlePasswordForm))
	mux.HandleFunc("POST /password", requireSession(handlePasswordChange))
	mux.HandleFunc("GET /verify", handleVerifyForm)
	mux.HandleFunc("POST /verify", handleVerify)
	mux.HandleFunc("GET /settings", requireSession(handleSettingsForm))
	mux.HandleFunc("POST /settings/password", requireSession(handlePasswordChange))
	mux.HandleFunc("POST /settings/email", requireSession(handleSettingsEmail))
	mux.HandleFunc("POST /settings/email/test", requireSession(handleSettingsTestEmail))
	mux.HandleFunc("POST /settings/email/test-connection", requireSession(handleSettingsTestConnection))
	mux.HandleFunc("POST /settings/account-email", requireSession(handleSettingsAccountEmail))
	mux.HandleFunc("POST /settings/retention", requireSession(handleSettingsRetention))
	mux.HandleFunc("POST /settings/report-retention", requireSession(handleSettingsReportRetention))
	mux.HandleFunc("GET /reports", requireSession(handleReportsForm))
	mux.HandleFunc("POST /reports", requireSession(handleReportGenerate))
	mux.HandleFunc("GET /reports/{id}", requireSession(handleReportView))
	mux.HandleFunc("POST /reports/trends", requireSession(handleTrendGenerate))
	mux.HandleFunc("GET /reports/trends/{id}", requireSession(handleTrendView))
	mux.HandleFunc("POST /reports/trends/{id}/email", requireSession(handleTrendEmail))
	mux.HandleFunc("GET /api/trend-jobs", requireAPISession(handleTrendJobs))
	mux.HandleFunc("GET /endpoints", requireSession(handleEndpointDetail))
	mux.HandleFunc("POST /settings/openrouter", requireSession(handleSettingsOpenRouter))
	mux.HandleFunc("POST /settings/openrouter/test", requireSession(handleSettingsOpenRouterTest))
	mux.HandleFunc("POST /settings/2fa", requireSession(handleSettingsTwoFactor))
	mux.HandleFunc("GET /settings/2fa/confirm", requireSession(handleTwoFactorConfirmForm))
	mux.HandleFunc("POST /settings/2fa/confirm", requireSession(handleTwoFactorConfirm))
	mux.HandleFunc("GET /{$}", requireSession(handleDashboard))
	mux.HandleFunc("GET /api/dashboard", requireAPISession(handleDashboardData))
	return mux
}

func handleDashboard(w http.ResponseWriter, _ *http.Request, acct account) {
	latest, latestURL, available := latestReleaseStatus()
	renderPage(w, "dashboard.html", dashboardPage{
		Username:        acct.username,
		RefreshSeconds:  dashboardRefreshSeconds.Load(),
		Version:         version,
		UpdateAvailable: available,
		UpdateVersion:   latest,
		UpdateURL:       latestURL,
	}, http.StatusOK)
}

func handleDashboardData(w http.ResponseWriter, _ *http.Request, _ account) {
	data, err := buildDashboard(time.Now())
	if err != nil {
		log.Printf("WARNING: Failed to build dashboard: %v", err)
		http.Error(w, "failed to load dashboard", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(data); err != nil {
		log.Printf("WARNING: Failed to encode dashboard: %v", err)
	}
}

func renderPage(w http.ResponseWriter, name string, data any, status int) {
	var page bytes.Buffer
	if err := pageTemplates.ExecuteTemplate(&page, name, data); err != nil {
		log.Printf("WARNING: Failed to render %s: %v", name, err)
		http.Error(w, "failed to render page", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	page.WriteTo(w)
}

func buildDashboard(now time.Time) (dashboardData, error) {
	totals, err := store.checkTotals()
	if err != nil {
		return dashboardData{}, fmt.Errorf("failed to load check totals: %w", err)
	}
	latest, err := store.latestChecks()
	if err != nil {
		return dashboardData{}, fmt.Errorf("failed to load latest checks: %w", err)
	}

	data := dashboardData{
		Now:            now.Unix(),
		Generated:      now.Format(time.DateTime),
		RefreshSeconds: dashboardRefreshSeconds.Load(),
		Endpoints:      []endpointView{},
	}
	for _, kind := range checkKinds {
		total := totals[kind]
		data.Totals = append(data.Totals, totalView{
			Kind:       kind,
			Total:      total.total,
			Passed:     total.passed,
			Failed:     total.total - total.passed,
			Configured: configuredCount(kind),
		})
	}
	for _, record := range latest {
		row, err := endpointRow(record, now)
		if err != nil {
			return dashboardData{}, err
		}
		data.Endpoints = append(data.Endpoints, row)
	}
	return data, nil
}

func endpointRow(record checkRecord, now time.Time) (endpointView, error) {
	row := endpointView{
		Kind:          record.kind,
		Label:         record.label,
		Healthy:       record.healthy,
		LastChecked:   time.Unix(record.checkedAt, 0).Format(time.TimeOnly),
		LastCheckedAt: record.checkedAt,
	}
	if record.kind != "Certificate" {
		ping := record.latencyMs
		row.PingMs = &ping
		latencies, err := store.recentLatencies(record.kind, record.label, sparklineSamples)
		if err != nil {
			return endpointView{}, fmt.Errorf("failed to load latencies for %s: %w", record.label, err)
		}
		row.Latencies = latencies
	}
	if record.certExpiry.Valid {
		expiry := time.Unix(record.certExpiry.Int64, 0).UTC()
		remaining := expiry.Sub(now)
		days := int(math.Floor(remaining.Hours() / 24))
		row.DaysLeft = &days
		row.Expired = remaining < 0
		row.Expires = expiry.Format(time.DateOnly)
	}
	return row, nil
}
