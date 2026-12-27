package main

import (
	"log"
	"net/http"
	"time"
)

func sessionFor(r *http.Request) (account, bool, error) {
	cookie, err := r.Cookie(sessionCookieName)
	if err != nil {
		return account{}, false, nil
	}
	return store.sessionAccount(hashSessionToken(cookie.Value), time.Now())
}

func requireAPISession(next sessionHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		acct, found, err := sessionFor(r)
		if err != nil {
			log.Printf("WARNING: Failed to load session: %v", err)
			http.Error(w, "failed to load session", http.StatusInternalServerError)
			return
		}
		if !found {
			http.Error(w, "not signed in", http.StatusUnauthorized)
			return
		}
		if acct.mustChangePassword {
			http.Error(w, "password change required", http.StatusForbidden)
			return
		}
		next(w, r, acct)
	}
}
