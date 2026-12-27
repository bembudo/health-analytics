package main

import (
	"log"
	"net/http"
	"strings"
	"time"
)

type twoFactorPage struct {
	Username string
	Email    string
	Error    string
}

func startTwoFactorLogin(w http.ResponseWriter, r *http.Request, acct account) {
	smtp, err := loadSMTPSettings()
	if err != nil || !smtp.configured() {
		log.Printf("WARNING: Two-factor sign-in for %s needs email settings", acct.username)
		renderPage(w, "login.html", loginPage{Error: "Two-factor sign-in is enabled but email is not configured. Ask an administrator to fix the email settings."}, http.StatusServiceUnavailable)
		return
	}
	if acct.email == "" {
		log.Printf("WARNING: Two-factor sign-in for %s has no email address", acct.username)
		renderPage(w, "login.html", loginPage{Error: "Two-factor sign-in is enabled but no email address is set for this account. Ask an administrator to add one."}, http.StatusServiceUnavailable)
		return
	}
	if issueChallenge(w, r, acct, purposeLogin, smtp) {
		http.Redirect(w, r, "/verify", http.StatusSeeOther)
	}
}

func issueChallenge(w http.ResponseWriter, r *http.Request, acct account, purpose string, smtp smtpSettings) bool {
	code, err := newLoginCode()
	if err != nil {
		log.Printf("WARNING: %v", err)
		http.Error(w, "failed to create sign-in code", http.StatusInternalServerError)
		return false
	}
	token, err := newRandomToken()
	if err != nil {
		log.Printf("WARNING: %v", err)
		http.Error(w, "failed to create sign-in code", http.StatusInternalServerError)
		return false
	}
	if err := sendLoginCode(smtp, acct.email, code); err != nil {
		log.Printf("WARNING: Failed to send sign-in code to %s: %v", acct.username, err)
		http.Error(w, "failed to send sign-in code, check email settings", http.StatusBadGateway)
		return false
	}
	expires := time.Now().Add(challengeLifetime)
	if err := store.createChallenge(hashSessionToken(token), acct.username, purpose, hashCode(acct.username, code), expires); err != nil {
		log.Printf("WARNING: Failed to store sign-in code: %v", err)
		http.Error(w, "failed to create sign-in code", http.StatusInternalServerError)
		return false
	}
	http.SetCookie(w, &http.Cookie{Name: challengeCookieName, Value: token, Path: "/", Expires: expires, HttpOnly: true, SameSite: http.SameSiteLaxMode})
	return true
}

func challengeFor(r *http.Request, purpose string) (pendingChallenge, string, bool, error) {
	cookie, err := r.Cookie(challengeCookieName)
	if err != nil {
		return pendingChallenge{}, "", false, nil
	}
	hashed := hashSessionToken(cookie.Value)
	pending, found, err := store.challenge(hashed, purpose, time.Now())
	return pending, hashed, found, err
}

func clearChallengeCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{Name: challengeCookieName, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteLaxMode})
}

func handleVerifyForm(w http.ResponseWriter, r *http.Request) {
	pending, _, found, err := challengeFor(r, purposeLogin)
	if err != nil {
		log.Printf("WARNING: Failed to load sign-in code: %v", err)
		http.Error(w, "failed to load sign-in code", http.StatusInternalServerError)
		return
	}
	if !found {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	renderPage(w, "verify.html", twoFactorPage{Username: pending.username}, http.StatusOK)
}

func handleVerify(w http.ResponseWriter, r *http.Request) {
	pending, hashed, found, err := challengeFor(r, purposeLogin)
	if err != nil {
		log.Printf("WARNING: Failed to load sign-in code: %v", err)
		http.Error(w, "failed to load sign-in code", http.StatusInternalServerError)
		return
	}
	if !found {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	code := strings.TrimSpace(r.FormValue("code"))
	if code != "" && hashCode(pending.username, code) == pending.codeHash {
		if err := store.deleteChallenge(hashed); err != nil {
			log.Printf("WARNING: Failed to clear sign-in code: %v", err)
		}
		clearChallengeCookie(w)
		acct, found, err := store.account(pending.username)
		if err != nil || !found {
			log.Printf("WARNING: Failed to load user after verification: %v", err)
			http.Error(w, "failed to load user", http.StatusInternalServerError)
			return
		}
		createSessionAndRedirect(w, r, acct, "/")
		return
	}
	remaining, err := store.recordFailedAttempt(hashed, challengeMaxAttempts)
	if err != nil {
		log.Printf("WARNING: Failed to record sign-in attempt: %v", err)
		http.Error(w, "failed to verify code", http.StatusInternalServerError)
		return
	}
	if remaining == 0 {
		clearChallengeCookie(w)
		renderPage(w, "login.html", loginPage{Error: "Too many incorrect codes. Sign in again to get a new code."}, http.StatusUnauthorized)
		return
	}
	renderPage(w, "verify.html", twoFactorPage{Username: pending.username, Error: "Incorrect code. Try again."}, http.StatusUnauthorized)
}
