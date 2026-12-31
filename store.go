package main

import (
	"database/sql"
	"errors"
	"fmt"
	"log"
	"os"
	"strconv"
	"time"

	_ "modernc.org/sqlite"
)

const schema = `
CREATE TABLE IF NOT EXISTS check_results (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	kind TEXT NOT NULL,
	label TEXT NOT NULL,
	healthy INTEGER NOT NULL,
	latency_ms INTEGER NOT NULL,
	cert_expiry INTEGER,
	checked_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS check_results_endpoint ON check_results (kind, label, id);
CREATE INDEX IF NOT EXISTS check_results_checked_at ON check_results (checked_at);
CREATE TABLE IF NOT EXISTS check_totals (
	kind TEXT PRIMARY KEY,
	total INTEGER NOT NULL,
	passed INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS users (
	username TEXT PRIMARY KEY,
	password_hash TEXT NOT NULL,
	must_change_password INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS sessions (
	token_hash TEXT PRIMARY KEY,
	username TEXT NOT NULL,
	expires_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS settings (
	key TEXT PRIMARY KEY,
	value TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS challenges (
	token_hash TEXT PRIMARY KEY,
	username TEXT NOT NULL,
	purpose TEXT NOT NULL,
	code_hash TEXT NOT NULL,
	attempts INTEGER NOT NULL DEFAULT 0,
	expires_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS reports (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	label TEXT NOT NULL,
	window_start INTEGER NOT NULL,
	window_end INTEGER NOT NULL,
	generated_at INTEGER NOT NULL,
	summary TEXT NOT NULL,
	email_status TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS trend_jobs (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	label TEXT NOT NULL,
	started_at INTEGER NOT NULL,
	finished_at INTEGER NOT NULL DEFAULT 0,
	status TEXT NOT NULL,
	report_id INTEGER NOT NULL DEFAULT 0,
	message TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS trend_reports (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	label TEXT NOT NULL,
	window_start INTEGER NOT NULL,
	window_end INTEGER NOT NULL,
	generated_at INTEGER NOT NULL,
	model TEXT NOT NULL,
	stats TEXT NOT NULL,
	analysis TEXT NOT NULL,
	email_status TEXT NOT NULL DEFAULT ''
);
`

var userColumns = []struct {
	name       string
	definition string
}{
	{"email", "TEXT NOT NULL DEFAULT ''"},
	{"two_factor", "INTEGER NOT NULL DEFAULT 0"},
}

type dataStore struct {
	db      *sql.DB
	secrets *secretBox
}

const (
	defaultRetentionDays   = 30
	minRetentionDays       = 1
	maxRetentionDays       = 3650
	retentionSettingKey    = "retention_days"
	totalsBackfilledKey    = "totals_backfilled"
	retentionCheckInterval = time.Hour
)

var store *dataStore

type account struct {
	username           string
	passwordHash       string
	email              string
	twoFactor          bool
	mustChangePassword bool
}

type checkTotal struct {
	total  int64
	passed int64
}

type checkRecord struct {
	kind       string
	label      string
	healthy    bool
	latencyMs  int64
	certExpiry sql.NullInt64
	checkedAt  int64
}

func openDataStore(path string) (*dataStore, error) {
	key, err := loadSecretKey()
	if err != nil {
		return nil, err
	}
	secrets, err := newSecretBox(key)
	if err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		return nil, fmt.Errorf("failed to open database %s: %w", path, err)
	}
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("failed to initialise database %s: %w", path, err)
	}
	if err := migrateUsers(db); err != nil {
		db.Close()
		return nil, fmt.Errorf("failed to migrate database %s: %w", path, err)
	}
	if err := backfillTotals(db); err != nil {
		db.Close()
		return nil, fmt.Errorf("failed to build check totals in %s: %w", path, err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		db.Close()
		return nil, fmt.Errorf("failed to restrict database file %s: %w", path, err)
	}
	ds := &dataStore{db: db, secrets: secrets}
	if err := ds.migrateSMTPSecret(); err != nil {
		db.Close()
		return nil, err
	}
	if _, err := ds.loadSMTP(); err != nil {
		db.Close()
		return nil, fmt.Errorf("stored SMTP password cannot be decrypted with %s: %w", secretKeyEnv, err)
	}
	if err := ds.ensureDefaultAdmin(); err != nil {
		db.Close()
		return nil, err
	}
	return ds, nil
}

func migrateUsers(db *sql.DB) error {
	for _, column := range userColumns {
		var count int
		if err := db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('users') WHERE name = ?`, column.name).Scan(&count); err != nil {
			return err
		}
		if count == 0 {
			if _, err := db.Exec(fmt.Sprintf(`ALTER TABLE users ADD COLUMN %s %s`, column.name, column.definition)); err != nil {
				return err
			}
		}
	}
	return nil
}

func backfillTotals(db *sql.DB) error {
	var done int
	if err := db.QueryRow(`SELECT COUNT(*) FROM settings WHERE key = ?`, totalsBackfilledKey).Scan(&done); err != nil {
		return err
	}
	if done > 0 {
		return nil
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM check_totals`); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO check_totals (kind, total, passed) SELECT kind, COUNT(*), COALESCE(SUM(healthy), 0) FROM check_results GROUP BY kind`); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO settings (key, value) VALUES (?, '1')`, totalsBackfilledKey); err != nil {
		return err
	}
	return tx.Commit()
}

func (ds *dataStore) ensureDefaultAdmin() error {
	var users int
	if err := ds.db.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&users); err != nil {
		return fmt.Errorf("failed to count users: %w", err)
	}
	if users > 0 {
		return nil
	}
	hash, err := hashPassword(defaultAdminPassword)
	if err != nil {
		return err
	}
	_, err = ds.db.Exec(`INSERT INTO users (username, password_hash, must_change_password) VALUES (?, ?, 1)`, defaultAdminUsername, hash)
	return err
}

func checkKind(ep EndpointConfig) string {
	switch {
	case ep.DNS != nil:
		return "DNS"
	case ep.TCP != nil:
		return "TCP"
	case ep.Certificate != nil:
		return "Certificate"
	default:
		return "HTTP"
	}
}

func recordCheck(ep EndpointConfig, healthy bool, latency time.Duration, certExpiry time.Time) error {
	var expiry sql.NullInt64
	if !certExpiry.IsZero() {
		expiry = sql.NullInt64{Int64: certExpiry.Unix(), Valid: true}
	}
	kind := checkKind(ep)
	passed := 0
	if healthy {
		passed = 1
	}
	tx, err := store.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(
		`INSERT INTO check_results (kind, label, healthy, latency_ms, cert_expiry, checked_at) VALUES (?, ?, ?, ?, ?, ?)`,
		kind, ep.label(), healthy, latency.Milliseconds(), expiry, time.Now().Unix(),
	); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO check_totals (kind, total, passed) VALUES (?, 1, ?) ON CONFLICT(kind) DO UPDATE SET total = total + 1, passed = passed + excluded.passed`, kind, passed); err != nil {
		return err
	}
	return tx.Commit()
}

func (ds *dataStore) checkTotals() (map[string]checkTotal, error) {
	rows, err := ds.db.Query(`SELECT kind, total, passed FROM check_totals`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	totals := map[string]checkTotal{}
	for rows.Next() {
		var kind string
		var total checkTotal
		if err := rows.Scan(&kind, &total.total, &total.passed); err != nil {
			return nil, err
		}
		totals[kind] = total
	}
	return totals, rows.Err()
}

func (ds *dataStore) latestChecks() ([]checkRecord, error) {
	rows, err := ds.db.Query(`SELECT kind, label, healthy, latency_ms, cert_expiry, checked_at FROM check_results WHERE id IN (SELECT MAX(id) FROM check_results GROUP BY kind, label) ORDER BY kind, label`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var records []checkRecord
	for rows.Next() {
		var record checkRecord
		if err := rows.Scan(&record.kind, &record.label, &record.healthy, &record.latencyMs, &record.certExpiry, &record.checkedAt); err != nil {
			return nil, err
		}
		records = append(records, record)
	}
	return records, rows.Err()
}

func (ds *dataStore) intSetting(key string, fallback int) (int, error) {
	value, found, err := ds.setting(key)
	if err != nil {
		return 0, err
	}
	if !found {
		return fallback, nil
	}
	number, err := strconv.Atoi(value)
	if err != nil {
		return 0, fmt.Errorf("stored %s %q is not a number: %w", key, value, err)
	}
	return number, nil
}

func (ds *dataStore) retentionDays() (int, error) {
	return ds.intSetting(retentionSettingKey, defaultRetentionDays)
}

func (ds *dataStore) pruneHistory(now time.Time) (int64, error) {
	days, err := ds.retentionDays()
	if err != nil {
		return 0, err
	}
	cutoff := now.AddDate(0, 0, -days).Unix()
	result, err := ds.db.Exec(`DELETE FROM check_results WHERE checked_at < ?`, cutoff)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

func runRetention() {
	ticker := time.NewTicker(retentionCheckInterval)
	defer ticker.Stop()
	for {
		deleted, err := store.pruneHistory(time.Now())
		if err != nil {
			log.Printf("WARNING: Failed to delete old check results: %v", err)
		} else if deleted > 0 {
			log.Printf("Deleted %d check results older than the retention period", deleted)
		}
		deletedReports, err := store.pruneReports(time.Now())
		if err != nil {
			log.Printf("WARNING: Failed to delete old reports: %v", err)
		} else if deletedReports > 0 {
			log.Printf("Deleted %d reports older than the report retention period", deletedReports)
		}
		<-ticker.C
	}
}

type endpointCheck struct {
	healthy   bool
	latencyMs int64
	checkedAt int64
}

type endpointSummary struct {
	Checks int64
	Failed int64
	AvgMs  sql.NullFloat64
	MaxMs  sql.NullInt64
}

func (ds *dataStore) endpointSummary(kind, label string, since time.Time) (endpointSummary, error) {
	var summary endpointSummary
	err := ds.db.QueryRow(
		`SELECT COUNT(*), COALESCE(SUM(CASE WHEN healthy = 0 THEN 1 ELSE 0 END), 0), AVG(CASE WHEN healthy = 1 THEN latency_ms END), MAX(CASE WHEN healthy = 1 THEN latency_ms END) FROM check_results WHERE kind = ? AND label = ? AND checked_at >= ?`,
		kind, label, since.Unix(),
	).Scan(&summary.Checks, &summary.Failed, &summary.AvgMs, &summary.MaxMs)
	return summary, err
}

type chartBucket struct {
	Start int64
	MinMs int64
	AvgMs float64
	MaxMs int64
}

func (ds *dataStore) endpointBuckets(kind, label string, since time.Time, bucketSeconds int64) ([]chartBucket, error) {
	rows, err := ds.db.Query(
		`SELECT (checked_at / ?) * ? AS bucket, MIN(latency_ms), AVG(latency_ms), MAX(latency_ms) FROM check_results WHERE kind = ? AND label = ? AND healthy = 1 AND checked_at >= ? GROUP BY bucket ORDER BY bucket`,
		bucketSeconds, bucketSeconds, kind, label, since.Unix(),
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var buckets []chartBucket
	for rows.Next() {
		var bucket chartBucket
		if err := rows.Scan(&bucket.Start, &bucket.MinMs, &bucket.AvgMs, &bucket.MaxMs); err != nil {
			return nil, err
		}
		buckets = append(buckets, bucket)
	}
	return buckets, rows.Err()
}

func (ds *dataStore) endpointChecks(kind, label string, since time.Time, limit, offset int) ([]endpointCheck, error) {
	rows, err := ds.db.Query(`SELECT healthy, latency_ms, checked_at FROM check_results WHERE kind = ? AND label = ? AND checked_at >= ? ORDER BY checked_at DESC, id DESC LIMIT ? OFFSET ?`, kind, label, since.Unix(), limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var checks []endpointCheck
	for rows.Next() {
		var check endpointCheck
		if err := rows.Scan(&check.healthy, &check.latencyMs, &check.checkedAt); err != nil {
			return nil, err
		}
		checks = append(checks, check)
	}
	return checks, rows.Err()
}

func (ds *dataStore) recentLatencies(kind, label string, limit int) ([]int64, error) {
	rows, err := ds.db.Query(`SELECT latency_ms FROM (SELECT id, latency_ms FROM check_results WHERE kind = ? AND label = ? ORDER BY id DESC LIMIT ?) ORDER BY id`, kind, label, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var latencies []int64
	for rows.Next() {
		var latency int64
		if err := rows.Scan(&latency); err != nil {
			return nil, err
		}
		latencies = append(latencies, latency)
	}
	return latencies, rows.Err()
}

const accountColumns = `username, password_hash, email, two_factor, must_change_password`

func scanAccount(row *sql.Row) (account, bool, error) {
	var acct account
	err := row.Scan(&acct.username, &acct.passwordHash, &acct.email, &acct.twoFactor, &acct.mustChangePassword)
	if errors.Is(err, sql.ErrNoRows) {
		return account{}, false, nil
	}
	if err != nil {
		return account{}, false, err
	}
	return acct, true, nil
}

func (ds *dataStore) account(username string) (account, bool, error) {
	return scanAccount(ds.db.QueryRow(`SELECT `+accountColumns+` FROM users WHERE username = ?`, username))
}

func (ds *dataStore) setPassword(username, passwordHash string) error {
	_, err := ds.db.Exec(`UPDATE users SET password_hash = ?, must_change_password = 0 WHERE username = ?`, passwordHash, username)
	return err
}

func (ds *dataStore) setEmail(username, email string) error {
	_, err := ds.db.Exec(`UPDATE users SET email = ? WHERE username = ?`, email, username)
	return err
}

func (ds *dataStore) setTwoFactor(username string, enabled bool) error {
	_, err := ds.db.Exec(`UPDATE users SET two_factor = ? WHERE username = ?`, enabled, username)
	return err
}

func (ds *dataStore) setting(key string) (string, bool, error) {
	var value string
	err := ds.db.QueryRow(`SELECT value FROM settings WHERE key = ?`, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return value, true, nil
}

func (ds *dataStore) saveSetting(key, value string) error {
	_, err := ds.db.Exec(`INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}

func (ds *dataStore) createSession(tokenHash, username string, expires time.Time) error {
	if _, err := ds.db.Exec(`DELETE FROM sessions WHERE expires_at <= ?`, time.Now().Unix()); err != nil {
		return err
	}
	_, err := ds.db.Exec(`INSERT INTO sessions (token_hash, username, expires_at) VALUES (?, ?, ?)`, tokenHash, username, expires.Unix())
	return err
}

func (ds *dataStore) sessionAccount(tokenHash string, now time.Time) (account, bool, error) {
	return scanAccount(ds.db.QueryRow(`SELECT u.username, u.password_hash, u.email, u.two_factor, u.must_change_password FROM sessions s JOIN users u ON u.username = s.username WHERE s.token_hash = ? AND s.expires_at > ?`, tokenHash, now.Unix()))
}

func (ds *dataStore) deleteSession(tokenHash string) error {
	_, err := ds.db.Exec(`DELETE FROM sessions WHERE token_hash = ?`, tokenHash)
	return err
}

func (ds *dataStore) createChallenge(tokenHash, username, purpose, codeHash string, expires time.Time) error {
	if _, err := ds.db.Exec(`DELETE FROM challenges WHERE expires_at <= ?`, time.Now().Unix()); err != nil {
		return err
	}
	_, err := ds.db.Exec(`INSERT INTO challenges (token_hash, username, purpose, code_hash, attempts, expires_at) VALUES (?, ?, ?, ?, 0, ?)`,
		tokenHash, username, purpose, codeHash, expires.Unix())
	return err
}

func (ds *dataStore) challenge(tokenHash, purpose string, now time.Time) (pendingChallenge, bool, error) {
	var pending pendingChallenge
	err := ds.db.QueryRow(`SELECT username, code_hash FROM challenges WHERE token_hash = ? AND purpose = ? AND expires_at > ?`,
		tokenHash, purpose, now.Unix()).Scan(&pending.username, &pending.codeHash)
	if errors.Is(err, sql.ErrNoRows) {
		return pendingChallenge{}, false, nil
	}
	if err != nil {
		return pendingChallenge{}, false, err
	}
	return pending, true, nil
}

func (ds *dataStore) recordFailedAttempt(tokenHash string, maxAttempts int) (int, error) {
	var attempts int
	err := ds.db.QueryRow(`UPDATE challenges SET attempts = attempts + 1 WHERE token_hash = ? RETURNING attempts`, tokenHash).Scan(&attempts)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if attempts >= maxAttempts {
		if err := ds.deleteChallenge(tokenHash); err != nil {
			return 0, err
		}
		return 0, nil
	}
	return maxAttempts - attempts, nil
}

func (ds *dataStore) deleteChallenge(tokenHash string) error {
	_, err := ds.db.Exec(`DELETE FROM challenges WHERE token_hash = ?`, tokenHash)
	return err
}
