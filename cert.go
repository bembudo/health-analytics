package main

import (
	"crypto/tls"
	"fmt"
	"math"
	"net"
	"strconv"
	"strings"
	"time"
)

const defaultCertificateGracePeriodDays = 1

type CertificateConfig struct {
	ThresholdDays   int  `yaml:"threshold days"`
	GracePeriodDays *int `yaml:"grace period days"`
}

func (cc CertificateConfig) gracePeriod() int {
	if cc.GracePeriodDays == nil {
		return defaultCertificateGracePeriodDays
	}
	return *cc.GracePeriodDays
}

func (cc CertificateConfig) validate(address string) error {
	if strings.Contains(address, "://") {
		return fmt.Errorf("certificate url must be a domain or host[:port] without a scheme, got %q", address)
	}
	host, port, err := net.SplitHostPort(dnsServerAddress(address, "443"))
	if err != nil || host == "" {
		return fmt.Errorf("certificate url must be a domain or host[:port], got %q", address)
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return fmt.Errorf("invalid certificate port %q", port)
	}
	if cc.ThresholdDays <= 0 {
		return fmt.Errorf("threshold days must be greater than zero, got %d", cc.ThresholdDays)
	}
	if cc.GracePeriodDays != nil && *cc.GracePeriodDays < 0 {
		return fmt.Errorf("grace period days must not be negative, got %d", *cc.GracePeriodDays)
	}
	return nil
}

func checkCertificate(ep EndpointConfig, timestamp string) (bool, time.Time) {
	start := time.Now()
	conn, err := tls.DialWithDialer(&net.Dialer{Timeout: attemptTimeout}, "tcp", dnsServerAddress(ep.URL, "443"), &tls.Config{InsecureSkipVerify: true})
	if err != nil {
		fmt.Printf("[%s] ERROR: Failed to read certificate from %s (%s): %v\n", timestamp, ep.label(), classifyNetError(err), err)
		return false, time.Time{}
	}
	defer conn.Close()

	leaf := conn.ConnectionState().PeerCertificates[0]
	remaining := time.Until(leaf.NotAfter)
	expiry := leaf.NotAfter.Format(time.DateOnly)
	status := fmt.Sprintf("%d days remaining (expires %s)", int(math.Floor(remaining.Hours()/24)), expiry)
	if remaining < 0 {
		status = fmt.Sprintf("expired %s", expiry)
	}
	cc := ep.Certificate
	limit := time.Duration(cc.ThresholdDays+cc.gracePeriod()) * 24 * time.Hour
	if remaining < limit {
		fmt.Printf("[%s] FAILURE: %s certificate has %s, below %d days threshold plus %d days grace period\n", timestamp, ep.label(), status, cc.ThresholdDays, cc.gracePeriod())
		return false, leaf.NotAfter
	}
	fmt.Printf("[%s] SUCCESS: %s certificate has %s (%dms)\n", timestamp, ep.label(), status, time.Since(start).Milliseconds())
	return true, leaf.NotAfter
}
