package main

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"log"
	"math/big"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	defaultAdminUsername = "admin"
	defaultAdminPassword = "admin"
	sessionCookieName    = "health_analytics_session"
	challengeCookieName  = "health_analytics_challenge"
	sessionLifetime      = 24 * time.Hour
	challengeLifetime    = 10 * time.Minute
	challengeMaxAttempts = 5
	minPasswordLength    = 8
	passwordScheme       = "pbkdf2-sha256"
	passwordIterations   = 600000
	passwordSaltBytes    = 16
	passwordKeyBytes     = 32
	purposeLogin         = "login"
	purposeEnable2FA     = "enable-2fa"
)

type loginPage struct {
	Error string
}

type passwordPage struct {
	Username   string
	MustChange bool
	Error      string
}

type pendingChallenge struct {
	username string
	codeHash string
}

type sessionHandler func(w http.ResponseWriter, r *http.Request, acct account)

func hashPassword(password string) (string, error) {
	salt := make([]byte, passwordSaltBytes)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("failed to generate password salt: %w", err)
	}
	key, err := pbkdf2.Key(sha256.New, password, salt, passwordIterations, passwordKeyBytes)
	if err != nil {
		return "", fmt.Errorf("failed to hash password: %w", err)
	}
	return fmt.Sprintf("%s$%d$%s$%s", passwordScheme, passwordIterations,
		base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(key)), nil
}

func verifyPassword(encoded, password string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 4 || parts[0] != passwordScheme {
		return false
	}
	iterations, err := strconv.Atoi(parts[1])
	if err != nil {
		return false
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[2])
	if err != nil {
		return false
	}
	expected, err := base64.RawStdEncoding.DecodeString(parts[3])
	if err != nil {
		return false
	}
	key, err := pbkdf2.Key(sha256.New, password, salt, iterations, len(expected))
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(key, expected) == 1
}

func newRandomToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("failed to generate token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func newSessionToken() (string, error) {
	return newRandomToken()
}

func newLoginCode() (string, error) {
	limit := big.NewInt(1000000)
	n, err := rand.Int(rand.Reader, limit)
	if err != nil {
		return "", fmt.Errorf("failed to generate login code: %w", err)
	}
	return fmt.Sprintf("%06d", n.Int64()), nil
}

func hashSessionToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func hashCode(username, code string) string {
	sum := sha256.Sum256([]byte(username + ":" + code))
	return hex.EncodeToString(sum[:])
}

func setSessionCookie(w http.ResponseWriter, token string, expires time.Time) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    token,
		Path:     "/",
		Expires:  expires,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
}

func requireSession(next sessionHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		acct, found, err := sessionFor(r)
		if err != nil {
			log.Printf("WARNING: Failed to load session: %v", err)
			http.Error(w, "failed to load session", http.StatusInternalServerError)
			return
		}
		if !found {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		if acct.mustChangePassword && r.URL.Path != "/password" {
			http.Redirect(w, r, "/password", http.StatusSeeOther)
			return
		}
		next(w, r, acct)
	}
}

func handleLoginForm(w http.ResponseWriter, _ *http.Request) {
	renderPage(w, "login.html", loginPage{}, http.StatusOK)
}

func handleLogin(w http.ResponseWriter, r *http.Request) {
	username := strings.TrimSpace(r.FormValue("username"))
	acct, found, err := store.account(username)
	if err != nil {
		log.Printf("WARNING: Failed to load user: %v", err)
		http.Error(w, "failed to load user", http.StatusInternalServerError)
		return
	}
	if !found || !verifyPassword(acct.passwordHash, r.FormValue("password")) {
		renderPage(w, "login.html", loginPage{Error: "Invalid username or password."}, http.StatusUnauthorized)
		return
	}
	if acct.twoFactor {
		startTwoFactorLogin(w, r, acct)
		return
	}
	createSessionAndRedirect(w, r, acct, "/")
}

func createSessionAndRedirect(w http.ResponseWriter, r *http.Request, acct account, target string) {
	token, err := newSessionToken()
	if err != nil {
		log.Printf("WARNING: %v", err)
		http.Error(w, "failed to create session", http.StatusInternalServerError)
		return
	}
	expires := time.Now().Add(sessionLifetime)
	if err := store.createSession(hashSessionToken(token), acct.username, expires); err != nil {
		log.Printf("WARNING: Failed to store session: %v", err)
		http.Error(w, "failed to create session", http.StatusInternalServerError)
		return
	}
	setSessionCookie(w, token, expires)
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func handleLogout(w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie(sessionCookieName); err == nil {
		if err := store.deleteSession(hashSessionToken(cookie.Value)); err != nil {
			log.Printf("WARNING: Failed to delete session: %v", err)
		}
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookieName, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteLaxMode})
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

func handlePasswordForm(w http.ResponseWriter, _ *http.Request, acct account) {
	renderPage(w, "password.html", passwordPage{Username: acct.username, MustChange: acct.mustChangePassword}, http.StatusOK)
}

func handlePasswordChange(w http.ResponseWriter, r *http.Request, acct account) {
	page := passwordPage{Username: acct.username, MustChange: acct.mustChangePassword}
	current := r.FormValue("current_password")
	newPassword := r.FormValue("new_password")
	confirm := r.FormValue("confirm_password")

	stored, _, err := store.account(acct.username)
	if err != nil {
		log.Printf("WARNING: Failed to load user: %v", err)
		http.Error(w, "failed to load user", http.StatusInternalServerError)
		return
	}
	switch {
	case !verifyPassword(stored.passwordHash, current):
		page.Error = "Current password is incorrect."
	case newPassword != confirm:
		page.Error = "New passwords do not match."
	case len(newPassword) < minPasswordLength:
		page.Error = fmt.Sprintf("New password must be at least %d characters.", minPasswordLength)
	case newPassword == current:
		page.Error = "New password must be different from the current password."
	}
	if page.Error != "" {
		if acct.mustChangePassword {
			renderPage(w, "password.html", page, http.StatusBadRequest)
			return
		}
		renderSettingsError(w, acct, "account", page.Error, http.StatusBadRequest)
		return
	}

	hash, err := hashPassword(newPassword)
	if err != nil {
		log.Printf("WARNING: %v", err)
		http.Error(w, "failed to change password", http.StatusInternalServerError)
		return
	}
	if err := store.setPassword(acct.username, hash); err != nil {
		log.Printf("WARNING: Failed to save password: %v", err)
		http.Error(w, "failed to change password", http.StatusInternalServerError)
		return
	}
	if acct.mustChangePassword {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/settings?saved=password", http.StatusSeeOther)
}
