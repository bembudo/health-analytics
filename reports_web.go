package main

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"time"
)

type reportOption struct {
	Key      string
	Label    string
	Days     int
	Disabled bool
}

type reportNotice struct {
	Started bool
	Text    string
	Link    string
	Failed  bool
}

type reportsPage struct {
	Username            string
	Options             []reportOption
	RetentionDays       int
	ReportRetentionDays int
	AccountEmail        string
	Reports             []report
	AIConfigured        bool
	Trends              []trendReport
	Jobs                []trendJob
	Notice              reportNotice
	Error               string
}

type reportPage struct {
	Username string
	Report   report
}

func reportOptions(retention int) []reportOption {
	options := make([]reportOption, 0, len(reportPeriods))
	for _, period := range reportPeriods {
		options = append(options, reportOption{
			Key:      period.Key,
			Label:    period.Label,
			Days:     period.Days,
			Disabled: period.Days > retention,
		})
	}
	return options
}

func renderReportsPage(w http.ResponseWriter, acct account, message string, status int) {
	renderReportsPageWith(w, acct, message, status, reportNotice{})
}

func renderReportsPageWith(w http.ResponseWriter, acct account, message string, status int, notice reportNotice) {
	retention, err := store.retentionDays()
	if err != nil {
		log.Printf("WARNING: Failed to load retention: %v", err)
		http.Error(w, "failed to load reports", http.StatusInternalServerError)
		return
	}
	reportRetention, err := store.intSetting(reportRetentionSettingKey, defaultReportRetentionDays)
	if err != nil {
		log.Printf("WARNING: Failed to load report retention: %v", err)
		http.Error(w, "failed to load reports", http.StatusInternalServerError)
		return
	}
	reports, err := store.listReports(reportListLimit)
	if err != nil {
		log.Printf("WARNING: Failed to load reports: %v", err)
		http.Error(w, "failed to load reports", http.StatusInternalServerError)
		return
	}
	trends, err := store.listTrends(reportListLimit)
	if err != nil {
		log.Printf("WARNING: Failed to load trend analyses: %v", err)
		http.Error(w, "failed to load reports", http.StatusInternalServerError)
		return
	}
	jobs, err := store.listTrendJobs(reportListLimit)
	if err != nil {
		log.Printf("WARNING: Failed to load trend jobs: %v", err)
		http.Error(w, "failed to load reports", http.StatusInternalServerError)
		return
	}
	keySaved, err := store.openRouterKeySaved()
	if err != nil {
		log.Printf("WARNING: Failed to load OpenRouter settings: %v", err)
		http.Error(w, "failed to load reports", http.StatusInternalServerError)
		return
	}
	model, err := store.openRouterModel()
	if err != nil {
		log.Printf("WARNING: Failed to load OpenRouter settings: %v", err)
		http.Error(w, "failed to load reports", http.StatusInternalServerError)
		return
	}
	renderPage(w, "reports.html", reportsPage{
		Username:            acct.username,
		Options:             reportOptions(retention),
		RetentionDays:       retention,
		ReportRetentionDays: reportRetention,
		AccountEmail:        acct.email,
		Reports:             reports,
		AIConfigured:        keySaved && model != "",
		Trends:              trends,
		Jobs:                jobs,
		Notice:              notice,
		Error:               message,
	}, status)
}

func finishedTrendNotice(id int64) reportNotice {
	job, found, err := store.loadTrendJob(id)
	if err != nil {
		log.Printf("WARNING: Failed to load trend job %d: %v", id, err)
		return reportNotice{}
	}
	if !found {
		return reportNotice{}
	}
	if job.Status == "done" {
		return reportNotice{Text: "Trend analysis for " + job.Label + " is ready.", Link: fmt.Sprintf("/reports/trends/%d", job.ReportID)}
	}
	return reportNotice{Text: "Trend analysis failed. " + job.Message, Failed: true}
}

func handleReportsForm(w http.ResponseWriter, r *http.Request, acct account) {
	notice := reportNotice{Started: r.URL.Query().Get("started") == "trend"}
	if id, err := strconv.ParseInt(r.URL.Query().Get("finished"), 10, 64); err == nil {
		notice = finishedTrendNotice(id)
	}
	renderReportsPageWith(w, acct, "", http.StatusOK, notice)
}

func handleReportGenerate(w http.ResponseWriter, r *http.Request, acct account) {
	period, found := reportPeriodFor(r.FormValue("period"))
	if !found {
		renderReportsPage(w, acct, "Choose a report period.", http.StatusBadRequest)
		return
	}
	rep, err := generateReport(period, time.Now())
	if errors.Is(err, errPeriodExceedsRetention) {
		renderReportsPage(w, acct, "That period is longer than your data retention. Choose a shorter period, or raise Data retention under Settings.", http.StatusBadRequest)
		return
	}
	if err != nil {
		log.Printf("WARNING: Failed to generate report: %v", err)
		http.Error(w, "failed to generate report", http.StatusInternalServerError)
		return
	}
	rep.EmailStatus = emailReport(acct, rep)
	if err := store.setReportEmailStatus(rep.ID, rep.EmailStatus); err != nil {
		log.Printf("WARNING: Failed to save report email status: %v", err)
	}
	http.Redirect(w, r, fmt.Sprintf("/reports/%d", rep.ID), http.StatusSeeOther)
}

func handleReportView(w http.ResponseWriter, r *http.Request, acct account) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	rep, found, err := store.loadReport(id)
	if err != nil {
		log.Printf("WARNING: Failed to load report %d: %v", id, err)
		http.Error(w, "failed to load report", http.StatusInternalServerError)
		return
	}
	if !found {
		http.NotFound(w, r)
		return
	}
	renderPage(w, "report.html", reportPage{Username: acct.username, Report: rep}, http.StatusOK)
}
