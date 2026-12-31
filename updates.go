package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

var version = "dev"

const (
	latestReleaseURL    = "https://api.github.com/repos/bembudo/health-analytics/releases/latest"
	updateCheckInterval = 6 * time.Hour
	updateCheckTimeout  = 10 * time.Second
)

type githubRelease struct {
	TagName string `json:"tag_name"`
	HTMLURL string `json:"html_url"`
}

type releaseStatus struct {
	mu  sync.RWMutex
	tag string
	url string
}

var latestRelease releaseStatus

func runUpdateChecks() {
	checkForUpdate()
	ticker := time.NewTicker(updateCheckInterval)
	defer ticker.Stop()
	for range ticker.C {
		checkForUpdate()
	}
}

func checkForUpdate() {
	release, err := fetchLatestRelease()
	if err != nil {
		log.Printf("WARNING: Failed to check for updates: %v", err)
		return
	}
	latestRelease.mu.Lock()
	latestRelease.tag = release.TagName
	latestRelease.url = release.HTMLURL
	latestRelease.mu.Unlock()
	if isNewerVersion(release.TagName, version) {
		log.Printf("Update available: %s (running %s)", release.TagName, version)
	}
}

func fetchLatestRelease() (githubRelease, error) {
	ctx, cancel := context.WithTimeout(context.Background(), updateCheckTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, latestReleaseURL, nil)
	if err != nil {
		return githubRelease{}, err
	}
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("User-Agent", "health-analytics")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return githubRelease{}, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return githubRelease{}, fmt.Errorf("GitHub returned %s", response.Status)
	}
	var release githubRelease
	if err := json.NewDecoder(response.Body).Decode(&release); err != nil {
		return githubRelease{}, err
	}
	return release, nil
}

func latestReleaseStatus() (string, string, bool) {
	latestRelease.mu.RLock()
	defer latestRelease.mu.RUnlock()
	return latestRelease.tag, latestRelease.url, isNewerVersion(latestRelease.tag, version)
}

func isNewerVersion(latest, current string) bool {
	latestParts, latestOK := parseVersion(latest)
	currentParts, currentOK := parseVersion(current)
	if !latestOK || !currentOK {
		return false
	}
	for i := range latestParts {
		if latestParts[i] != currentParts[i] {
			return latestParts[i] > currentParts[i]
		}
	}
	return false
}

func parseVersion(tag string) ([3]int, bool) {
	var numbers [3]int
	parts := strings.Split(strings.TrimPrefix(tag, "v"), ".")
	if len(parts) != len(numbers) {
		return numbers, false
	}
	for i, part := range parts {
		number, err := strconv.Atoi(part)
		if err != nil || number < 0 {
			return numbers, false
		}
		numbers[i] = number
	}
	return numbers, true
}
