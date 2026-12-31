package main

import (
	"encoding/json"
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

func runTrendJob(jobID int64, period reportPeriod) {
	rep, err := generateTrend(period, time.Now())
	message := ""
	var reportID int64
	if err != nil {
		log.Printf("WARNING: Trend analysis %d failed: %v", jobID, err)
		message = err.Error()
	} else {
		reportID = rep.ID
	}
	if err := store.finishTrendJob(jobID, reportID, message, time.Now()); err != nil {
		log.Printf("WARNING: Failed to save trend job %d: %v", jobID, err)
	}
}

func handleTrendGenerate(w http.ResponseWriter, r *http.Request, acct account) {
	period, found := reportPeriodFor(r.FormValue("period"))
	if !found {
		renderReportsPage(w, acct, "Choose a period for the trend analysis.", http.StatusBadRequest)
		return
	}
	_, _, err := checkTrendPeriod(period)
	if errors.Is(err, errPeriodExceedsRetention) {
		renderReportsPage(w, acct, "That period is longer than your data retention. Choose a shorter period, or raise Data retention under Settings.", http.StatusBadRequest)
		return
	}
	if errors.Is(err, errOpenRouterNotConfigured) {
		renderReportsPage(w, acct, "Add your OpenRouter API key and model under Settings, AI analysis first.", http.StatusBadRequest)
		return
	}
	if err != nil {
		log.Printf("WARNING: Failed to check trend settings: %v", err)
		http.Error(w, "failed to start trend analysis", http.StatusInternalServerError)
		return
	}
	jobID, err := store.createTrendJob(period.Label, time.Now())
	if err != nil {
		log.Printf("WARNING: Failed to create trend job: %v", err)
		http.Error(w, "failed to start trend analysis", http.StatusInternalServerError)
		return
	}
	go runTrendJob(jobID, period)
	http.Redirect(w, r, "/reports?started=trend", http.StatusSeeOther)
}

func handleTrendJobs(w http.ResponseWriter, _ *http.Request, _ account) {
	jobs, err := store.listTrendJobs(reportListLimit)
	if err != nil {
		log.Printf("WARNING: Failed to load trend jobs: %v", err)
		http.Error(w, "failed to load trend jobs", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(jobs); err != nil {
		log.Printf("WARNING: Failed to encode trend jobs: %v", err)
	}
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
