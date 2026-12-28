package main

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"time"
)

type trendPage struct {
	Username string
	Trend    trendReport
}

func handleTrendGenerate(w http.ResponseWriter, r *http.Request, acct account) {
	period, found := reportPeriodFor(r.FormValue("period"))
	if !found {
		renderReportsPage(w, acct, "Choose a period for the trend analysis.", http.StatusBadRequest)
		return
	}
	rep, err := generateTrend(period, time.Now())
	if errors.Is(err, errPeriodExceedsRetention) {
		renderReportsPage(w, acct, "That period is longer than your data retention. Choose a shorter period, or raise Data retention under Settings.", http.StatusBadRequest)
		return
	}
	if errors.Is(err, errOpenRouterNotConfigured) {
		renderReportsPage(w, acct, "Add your OpenRouter API key and model under Settings, AI analysis first.", http.StatusBadRequest)
		return
	}
	if errors.Is(err, errNoTrendData) {
		renderReportsPage(w, acct, "There are no HTTP, DNS, or TCP checks in that period yet.", http.StatusBadRequest)
		return
	}
	if err != nil {
		log.Printf("WARNING: Failed to generate trend analysis: %v", err)
		renderReportsPage(w, acct, "Trend analysis failed. "+err.Error(), http.StatusBadGateway)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/reports/trends/%d", rep.ID), http.StatusSeeOther)
}

func handleTrendEmail(w http.ResponseWriter, r *http.Request, acct account) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	rep, found, err := store.loadTrend(id)
	if err != nil {
		log.Printf("WARNING: Failed to load trend analysis %d: %v", id, err)
		http.Error(w, "failed to load trend analysis", http.StatusInternalServerError)
		return
	}
	if !found {
		http.NotFound(w, r)
		return
	}
	rep.EmailStatus = emailTrend(acct, rep)
	if err := store.setTrendEmailStatus(rep.ID, rep.EmailStatus); err != nil {
		log.Printf("WARNING: Failed to save trend email status: %v", err)
	}
	http.Redirect(w, r, fmt.Sprintf("/reports/trends/%d", rep.ID), http.StatusSeeOther)
}

func handleTrendView(w http.ResponseWriter, r *http.Request, acct account) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	rep, found, err := store.loadTrend(id)
	if err != nil {
		log.Printf("WARNING: Failed to load trend analysis %d: %v", id, err)
		http.Error(w, "failed to load trend analysis", http.StatusInternalServerError)
		return
	}
	if !found {
		http.NotFound(w, r)
		return
	}
	renderPage(w, "trend.html", trendPage{Username: acct.username, Trend: rep}, http.StatusOK)
}
