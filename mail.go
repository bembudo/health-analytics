package main

import (
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/smtp"
	"strconv"
	"strings"
	"time"
)

const (
	settingSMTP         = "smtp"
	smtpPasswordContext = "smtp.password"
	smtpTimeout         = 15 * time.Second
)

type smtpSettings struct {
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Username string `json:"username"`
	Password string `json:"password"`
	From     string `json:"from"`
	TLSMode  string `json:"tlsMode"`
}

type smtpStep struct {
	Name string
	Ms   int64
	Err  string
}

func (ss smtpSettings) configured() bool {
	return ss.Host != "" && ss.Port > 0 && ss.From != ""
}

func (ss smtpSettings) validate() error {
	if ss.Host == "" {
		return errors.New("SMTP host is required")
	}
	if ss.Port < 1 || ss.Port > 65535 {
		return fmt.Errorf("SMTP port must be between 1 and 65535, got %d", ss.Port)
	}
	if ss.From == "" || !strings.Contains(ss.From, "@") {
		return errors.New("from address must be an email address")
	}
	switch ss.TLSMode {
	case "starttls", "tls", "none":
	default:
		return fmt.Errorf("TLS mode must be starttls, tls, or none, got %q", ss.TLSMode)
	}
	return nil
}

func (ds *dataStore) smtpRecord() (smtpSettings, bool, error) {
	raw, found, err := ds.setting(settingSMTP)
	if err != nil || !found {
		return smtpSettings{}, found, err
	}
	var settings smtpSettings
	if err := json.Unmarshal([]byte(raw), &settings); err != nil {
		return smtpSettings{}, false, fmt.Errorf("failed to read SMTP settings: %w", err)
	}
	return settings, true, nil
}

func (ds *dataStore) loadSMTP() (smtpSettings, error) {
	settings, _, err := ds.smtpRecord()
	if err != nil {
		return smtpSettings{}, err
	}
	if isEncrypted(settings.Password) {
		plain, err := ds.secrets.open(settings.Password, smtpPasswordContext)
		if err != nil {
			return smtpSettings{}, fmt.Errorf("failed to decrypt SMTP password: %w", err)
		}
		settings.Password = plain
	}
	return settings, nil
}

func (ds *dataStore) saveSMTP(settings smtpSettings) error {
	stored := settings
	if settings.Password != "" {
		sealed, err := ds.secrets.seal(settings.Password, smtpPasswordContext)
		if err != nil {
			return err
		}
		stored.Password = sealed
	}
	raw, err := json.Marshal(stored)
	if err != nil {
		return fmt.Errorf("failed to encode SMTP settings: %w", err)
	}
	return ds.saveSetting(settingSMTP, string(raw))
}

func (ds *dataStore) migrateSMTPSecret() error {
	stored, found, err := ds.smtpRecord()
	if err != nil || !found || stored.Password == "" || isEncrypted(stored.Password) {
		return err
	}
	log.Printf("Encrypting stored SMTP password")
	return ds.saveSMTP(stored)
}

func loadSMTPSettings() (smtpSettings, error) {
	return store.loadSMTP()
}

func saveSMTPSettings(settings smtpSettings) error {
	return store.saveSMTP(settings)
}

type smtpRun struct {
	steps []smtpStep
}

func (run *smtpRun) step(name string, action func() error) error {
	start := time.Now()
	err := action()
	entry := smtpStep{Name: name, Ms: time.Since(start).Milliseconds()}
	if err != nil {
		entry.Err = err.Error()
	}
	run.steps = append(run.steps, entry)
	return err
}

func runSMTP(settings smtpSettings, to, subject, body string, deliver bool) ([]smtpStep, error) {
	run := &smtpRun{}
	address := net.JoinHostPort(settings.Host, strconv.Itoa(settings.Port))
	dialer := &net.Dialer{Timeout: smtpTimeout}
	tlsConfig := &tls.Config{ServerName: settings.Host, MinVersion: tls.VersionTLS12}

	var client *smtp.Client
	err := run.step("Connect to "+address, func() error {
		var conn net.Conn
		var err error
		if settings.TLSMode == "tls" {
			conn, err = tls.DialWithDialer(dialer, "tcp", address, tlsConfig)
		} else {
			conn, err = dialer.Dial("tcp", address)
		}
		if err != nil {
			return err
		}
		client, err = smtp.NewClient(conn, settings.Host)
		if err != nil {
			conn.Close()
		}
		return err
	})
	if err != nil {
		return run.steps, err
	}
	defer client.Close()

	if settings.TLSMode == "starttls" {
		if err := run.step("Upgrade to TLS (STARTTLS)", func() error { return client.StartTLS(tlsConfig) }); err != nil {
			return run.steps, err
		}
	}
	if settings.Username != "" {
		auth := smtp.PlainAuth("", settings.Username, settings.Password, settings.Host)
		if err := run.step("Log in as "+settings.Username, func() error { return client.Auth(auth) }); err != nil {
			return run.steps, err
		}
	}
	if err := run.step("Accept sender "+settings.From, func() error { return client.Mail(settings.From) }); err != nil {
		return run.steps, err
	}
	if deliver {
		if err := run.step("Accept recipient "+to, func() error { return client.Rcpt(to) }); err != nil {
			return run.steps, err
		}
		if err := run.step("Send message", func() error {
			return writeMessage(client, settings.From, to, subject, body)
		}); err != nil {
			return run.steps, err
		}
	}
	err = run.step("Close session", client.Quit)
	return run.steps, err
}

func writeMessage(client *smtp.Client, from, to, subject, body string) error {
	writer, err := client.Data()
	if err != nil {
		return err
	}
	message := strings.Join([]string{
		"From: " + from,
		"To: " + to,
		"Subject: " + subject,
		"Date: " + time.Now().Format(time.RFC1123Z),
		"Content-Type: text/plain; charset=utf-8",
		"",
		body,
	}, "\r\n")
	if _, err := writer.Write([]byte(message)); err != nil {
		writer.Close()
		return err
	}
	return writer.Close()
}

func sendMail(settings smtpSettings, to, subject, body string) error {
	_, err := runSMTP(settings, to, subject, body, true)
	return err
}

func testSMTPConnection(settings smtpSettings) ([]smtpStep, error) {
	return runSMTP(settings, "", "", "", false)
}

func sendLoginCode(settings smtpSettings, to, code string) error {
	body := fmt.Sprintf("Your Health Analytics sign-in code is %s.\n\nIt expires in %d minutes. If you did not try to sign in, you can ignore this email.\n", code, int(challengeLifetime/time.Minute))
	return sendMail(settings, to, "Health Analytics sign-in code", body)
}
