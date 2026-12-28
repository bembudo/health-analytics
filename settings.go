package main

import (
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const settingsRepositoryURL = "https://github.com/bembudo/health-analytics"

type settingsPage struct {
	Username            string
	Email               string
	TwoFactor           bool
	SMTP                smtpSettings
	Section             string
	Notice              string
	Error               string
	RepositoryURL       string
	Steps               []smtpStep
	RetentionDays       int
	ReportRetentionDays int
	OpenRouterKeySaved  bool
	OpenRouterModel     string
	OpenRouterSaved     bool
}

func smtpFromForm(r *http.Request, existing smtpSettings) (smtpSettings, error) {
	port, err := strconv.Atoi(strings.TrimSpace(r.FormValue("port")))
	if err != nil {
		return smtpSettings{}, fmt.Errorf("port must be a number")
	}
	settings := smtpSettings{
		Host:     strings.TrimSpace(r.FormValue("host")),
		Port:     port,
		Username: strings.TrimSpace(r.FormValue("username")),
		Password: r.FormValue("password"),
		From:     strings.TrimSpace(r.FormValue("from")),
		TLSMode:  r.FormValue("tls_mode"),
	}
	if settings.Password == "" {
		settings.Password = existing.Password
	}
	if err := settings.validate(); err != nil {
		return smtpSettings{}, err
	}
	return settings, nil
}

func buildSettingsPage(acct account, section string) (settingsPage, error) {
	smtp, err := loadSMTPSettings()
	if err != nil {
		return settingsPage{}, err
	}
	retention, err := store.retentionDays()
	if err != nil {
		return settingsPage{}, err
	}
	reportRetention, err := store.intSetting(reportRetentionSettingKey, defaultReportRetentionDays)
	if err != nil {
		return settingsPage{}, err
	}
	keySaved, err := store.openRouterKeySaved()
	if err != nil {
		return settingsPage{}, err
	}
	model, err := store.openRouterModel()
	if err != nil {
		return settingsPage{}, err
	}
	return settingsPage{
		Username:            acct.username,
		Email:               acct.email,
		TwoFactor:           acct.twoFactor,
		SMTP:                smtp,
		Section:             section,
		RepositoryURL:       settingsRepositoryURL,
		RetentionDays:       retention,
		ReportRetentionDays: reportRetention,
		OpenRouterKeySaved:  keySaved,
		OpenRouterModel:     model,
	}, nil
}

func renderSettingsError(w http.ResponseWriter, acct account, section, message string, status int) {
	page, err := buildSettingsPage(acct, section)
	if err != nil {
		http.Error(w, message, status)
		return
	}
	page.Error = message
	renderPage(w, "settings.html", page, status)
}

func handleSettingsForm(w http.ResponseWriter, r *http.Request, acct account) {
	page, err := buildSettingsPage(acct, "account")
	if err != nil {
		log.Printf("WARNING: Failed to load settings: %v", err)
		http.Error(w, "failed to load settings", http.StatusInternalServerError)
		return
	}
	switch r.URL.Query().Get("saved") {
	case "password":
		page.Notice = "Password updated."
	case "email":
		page.Notice = "Saved."
	case "2fa":
		page.Notice = "Two-factor sign-in updated."
	case "retention":
		page.Notice = "Data retention updated."
	case "report-retention":
		page.Notice = "Report retention updated."
	case "openrouter":
		page.Notice = "AI analysis settings saved."
	}
	if section := r.URL.Query().Get("section"); section != "" {
		page.Section = section
	}
	renderPage(w, "settings.html", page, http.StatusOK)
}

func handleSettingsEmail(w http.ResponseWriter, r *http.Request, acct account) {
	existing, err := loadSMTPSettings()
	if err != nil {
		log.Printf("WARNING: Failed to load SMTP settings: %v", err)
		http.Error(w, "failed to load settings", http.StatusInternalServerError)
		return
	}
	settings, err := smtpFromForm(r, existing)
	if err != nil {
		renderSettingsError(w, acct, "email", err.Error(), http.StatusBadRequest)
		return
	}
	if err := saveSMTPSettings(settings); err != nil {
		log.Printf("WARNING: Failed to save SMTP settings: %v", err)
		http.Error(w, "failed to save settings", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/settings?section=email&saved=email", http.StatusSeeOther)
}

func handleSettingsTestConnection(w http.ResponseWriter, r *http.Request, acct account) {
	settings, err := loadSMTPSettings()
	if err != nil || !settings.configured() {
		renderSettingsError(w, acct, "email", "Save the email settings before testing the connection.", http.StatusBadRequest)
		return
	}
	steps, err := testSMTPConnection(settings)
	renderSMTPResult(w, acct, steps, err, "Connection test passed. The server accepted the login and sender.", "Connection test failed.")
}

func handleSettingsTestEmail(w http.ResponseWriter, r *http.Request, acct account) {
	settings, err := loadSMTPSettings()
	if err != nil || !settings.configured() {
		renderSettingsError(w, acct, "email", "Save the email settings before sending a test email.", http.StatusBadRequest)
		return
	}
	if acct.email == "" {
		renderSettingsError(w, acct, "email", "Set your account email address before sending a test email.", http.StatusBadRequest)
		return
	}
	steps, err := runSMTP(settings, acct.email, "Health Analytics test email", "Email settings are working.\n", true)
	renderSMTPResult(w, acct, steps, err, "Test email sent to "+acct.email+".", "Test email failed.")
}

func renderSMTPResult(w http.ResponseWriter, acct account, steps []smtpStep, err error, success, failure string) {
	page, pageErr := buildSettingsPage(acct, "email")
	if pageErr != nil {
		log.Printf("WARNING: Failed to load settings: %v", pageErr)
		http.Error(w, "failed to load settings", http.StatusInternalServerError)
		return
	}
	page.Steps = steps
	if err != nil {
		log.Printf("WARNING: %s %v", failure, err)
		page.Error = failure + " " + err.Error()
		renderPage(w, "settings.html", page, http.StatusBadGateway)
		return
	}
	page.Notice = success
	renderPage(w, "settings.html", page, http.StatusOK)
}

func handleSettingsAccountEmail(w http.ResponseWriter, r *http.Request, acct account) {
	address := strings.TrimSpace(r.FormValue("email"))
	if address != "" && (!strings.Contains(address, "@") || strings.ContainsAny(address, " \t\r\n")) {
		renderSettingsError(w, acct, "account", "Enter a valid email address.", http.StatusBadRequest)
		return
	}
	if err := store.setEmail(acct.username, address); err != nil {
		log.Printf("WARNING: Failed to save email: %v", err)
		http.Error(w, "failed to save email", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/settings?section=2fa&saved=email", http.StatusSeeOther)
}

func handleSettingsRetention(w http.ResponseWriter, r *http.Request, acct account) {
	days, err := strconv.Atoi(strings.TrimSpace(r.FormValue("days")))
	if err != nil || days < minRetentionDays || days > maxRetentionDays {
		renderSettingsError(w, acct, "retention", fmt.Sprintf("Enter a whole number of days from %d to %d.", minRetentionDays, maxRetentionDays), http.StatusBadRequest)
		return
	}
	if err := store.saveSetting(retentionSettingKey, strconv.Itoa(days)); err != nil {
		log.Printf("WARNING: Failed to save retention: %v", err)
		http.Error(w, "failed to save retention", http.StatusInternalServerError)
		return
	}
	if _, err := store.pruneHistory(time.Now()); err != nil {
		log.Printf("WARNING: Failed to delete old check results: %v", err)
	}
	http.Redirect(w, r, "/settings?section=retention&saved=retention", http.StatusSeeOther)
}

func handleSettingsReportRetention(w http.ResponseWriter, r *http.Request, acct account) {
	days, err := strconv.Atoi(strings.TrimSpace(r.FormValue("days")))
	if err != nil || days < minRetentionDays || days > maxRetentionDays {
		renderSettingsError(w, acct, "retention", fmt.Sprintf("Enter a whole number of days from %d to %d for report retention.", minRetentionDays, maxRetentionDays), http.StatusBadRequest)
		return
	}
	if err := store.saveSetting(reportRetentionSettingKey, strconv.Itoa(days)); err != nil {
		log.Printf("WARNING: Failed to save report retention: %v", err)
		http.Error(w, "failed to save report retention", http.StatusInternalServerError)
		return
	}
	if _, err := store.pruneReports(time.Now()); err != nil {
		log.Printf("WARNING: Failed to delete old reports: %v", err)
	}
	http.Redirect(w, r, "/settings?section=retention&saved=report-retention", http.StatusSeeOther)
}

func handleSettingsTwoFactor(w http.ResponseWriter, r *http.Request, acct account) {
	if r.FormValue("enabled") != "1" {
		if err := store.setTwoFactor(acct.username, false); err != nil {
			log.Printf("WARNING: Failed to disable two-factor: %v", err)
			http.Error(w, "failed to update two-factor sign-in", http.StatusInternalServerError)
			return
		}
		http.Redirect(w, r, "/settings?section=2fa&saved=2fa", http.StatusSeeOther)
		return
	}
	smtp, err := loadSMTPSettings()
	if err != nil || !smtp.configured() {
		renderSettingsError(w, acct, "2fa", "Configure email settings before turning on two-factor sign-in.", http.StatusBadRequest)
		return
	}
	if acct.email == "" {
		renderSettingsError(w, acct, "2fa", "Add an account email address before turning on two-factor sign-in.", http.StatusBadRequest)
		return
	}
	if issueChallenge(w, r, acct, purposeEnable2FA, smtp) {
		http.Redirect(w, r, "/settings/2fa/confirm", http.StatusSeeOther)
	}
}

func handleTwoFactorConfirmForm(w http.ResponseWriter, r *http.Request, acct account) {
	_, _, found, err := challengeFor(r, purposeEnable2FA)
	if err != nil {
		log.Printf("WARNING: Failed to load confirmation code: %v", err)
		http.Error(w, "failed to load code", http.StatusInternalServerError)
		return
	}
	if !found {
		http.Redirect(w, r, "/settings?section=2fa", http.StatusSeeOther)
		return
	}
	renderPage(w, "twofactor-confirm.html", twoFactorPage{Username: acct.username, Email: acct.email}, http.StatusOK)
}

func handleTwoFactorConfirm(w http.ResponseWriter, r *http.Request, acct account) {
	pending, hashed, found, err := challengeFor(r, purposeEnable2FA)
	if err != nil {
		log.Printf("WARNING: Failed to load confirmation code: %v", err)
		http.Error(w, "failed to load code", http.StatusInternalServerError)
		return
	}
	if !found {
		http.Redirect(w, r, "/settings?section=2fa", http.StatusSeeOther)
		return
	}
	code := strings.TrimSpace(r.FormValue("code"))
	if code != "" && hashCode(pending.username, code) == pending.codeHash {
		if err := store.deleteChallenge(hashed); err != nil {
			log.Printf("WARNING: Failed to clear code: %v", err)
		}
		clearChallengeCookie(w)
		if err := store.setTwoFactor(acct.username, true); err != nil {
			log.Printf("WARNING: Failed to enable two-factor: %v", err)
			http.Error(w, "failed to update two-factor sign-in", http.StatusInternalServerError)
			return
		}
		http.Redirect(w, r, "/settings?section=2fa&saved=2fa", http.StatusSeeOther)
		return
	}
	remaining, err := store.recordFailedAttempt(hashed, challengeMaxAttempts)
	if err != nil {
		log.Printf("WARNING: Failed to record confirmation attempt: %v", err)
		http.Error(w, "failed to verify code", http.StatusInternalServerError)
		return
	}
	if remaining == 0 {
		clearChallengeCookie(w)
		http.Redirect(w, r, "/settings?section=2fa", http.StatusSeeOther)
		return
	}
	renderPage(w, "twofactor-confirm.html", twoFactorPage{Username: acct.username, Email: acct.email, Error: "Incorrect code. Try again."}, http.StatusUnauthorized)
}

func handleSettingsOpenRouter(w http.ResponseWriter, r *http.Request, acct account) {
	model := strings.TrimSpace(r.FormValue("model"))
	if model == "" {
		renderSettingsError(w, acct, "ai", "Enter the OpenRouter model ID, for example vendor/model-name from openrouter.ai/models.", http.StatusBadRequest)
		return
	}
	if key := strings.TrimSpace(r.FormValue("api_key")); key != "" {
		if err := store.saveOpenRouterKey(key); err != nil {
			log.Printf("WARNING: Failed to save OpenRouter key: %v", err)
			http.Error(w, "failed to save OpenRouter key", http.StatusInternalServerError)
			return
		}
	}
	if err := store.saveSetting(settingOpenRouterModel, model); err != nil {
		log.Printf("WARNING: Failed to save OpenRouter model: %v", err)
		http.Error(w, "failed to save OpenRouter model", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/settings?section=ai&saved=openrouter", http.StatusSeeOther)
}

func handleSettingsOpenRouterTest(w http.ResponseWriter, r *http.Request, acct account) {
	key, model, err := loadOpenRouterConfig()
	if err != nil {
		renderSettingsError(w, acct, "ai", "Save an OpenRouter API key and model before testing.", http.StatusBadRequest)
		return
	}
	if err := testOpenRouterConnection(key, model); err != nil {
		log.Printf("WARNING: OpenRouter connection test failed: %v", err)
		renderSettingsError(w, acct, "ai", "OpenRouter connection test failed. "+err.Error(), http.StatusBadGateway)
		return
	}
	page, pageErr := buildSettingsPage(acct, "ai")
	if pageErr != nil {
		log.Printf("WARNING: Failed to load settings: %v", pageErr)
		http.Error(w, "failed to load settings", http.StatusInternalServerError)
		return
	}
	page.Notice = "OpenRouter connection test passed. Model " + model + " replied."
	renderPage(w, "settings.html", page, http.StatusOK)
}
