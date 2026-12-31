package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"
)

const (
	reportRetentionSettingKey  = "report_retention_days"
	defaultReportRetentionDays = 365
	reportListLimit            = 100
	reportTimeLayout           = "2006-01-02 15:04"
)

var errPeriodExceedsRetention = errors.New("report period is longer than the data retention period")

type reportPeriod struct {
	Key   string
	Label string
	Days  int
}

var reportPeriods = []reportPeriod{
	{Key: "week", Label: "Week (last 7 days)", Days: 7},
	{Key: "month", Label: "Month (last 30 days)", Days: 30},
	{Key: "quarter", Label: "Quarter (last 90 days)", Days: 90},
	{Key: "year", Label: "Year (last 365 days)", Days: 365},
}

func reportPeriodFor(key string) (reportPeriod, bool) {
	for _, period := range reportPeriods {
		if period.Key == key {
			return period, true
		}
	}
	return reportPeriod{}, false
}

type reportKindRow struct {
	Kind   string `json:"kind"`
	Total  int64  `json:"total"`
	Failed int64  `json:"failed"`
}

func (row reportKindRow) Passed() int64 {
	return row.Total - row.Failed
}

func (row reportKindRow) FailureRate() string {
	return failureRate(row.Failed, row.Total)
}

type report struct {
	ID          int64
	Label       string
	Start       time.Time
	End         time.Time
	Generated   time.Time
	Rows        []reportKindRow
	EmailStatus string
}

func (rep report) Covers() string {
	return rep.Start.Format(reportTimeLayout) + " to " + rep.End.Format(reportTimeLayout)
}

func (rep report) GeneratedText() string {
	return rep.Generated.Format(reportTimeLayout)
}

func (rep report) Total() int64 {
	var total int64
	for _, row := range rep.Rows {
		total += row.Total
	}
	return total
}

func (rep report) Failed() int64 {
	var failed int64
	for _, row := range rep.Rows {
		failed += row.Failed
	}
	return failed
}

func (rep report) Passed() int64 {
	return rep.Total() - rep.Failed()
}

func (rep report) FailureRate() string {
	return failureRate(rep.Failed(), rep.Total())
}

func failureRate(failed, total int64) string {
	if total == 0 {
		return "n/a"
	}
	return fmt.Sprintf("%.1f%%", float64(failed)*100/float64(total))
}

func generateReport(period reportPeriod, now time.Time) (report, error) {
	retention, err := store.retentionDays()
	if err != nil {
		return report{}, err
	}
	if period.Days > retention {
		return report{}, errPeriodExceedsRetention
	}
	start := now.AddDate(0, 0, -period.Days)
	rows, err := store.reportCounts(start, now)
	if err != nil {
		return report{}, fmt.Errorf("failed to count checks: %w", err)
	}
	summary, err := json.Marshal(rows)
	if err != nil {
		return report{}, fmt.Errorf("failed to encode report: %w", err)
	}
	result, err := store.db.Exec(
		`INSERT INTO reports (label, window_start, window_end, generated_at, summary) VALUES (?, ?, ?, ?, ?)`,
		period.Label, start.Unix(), now.Unix(), now.Unix(), string(summary),
	)
	if err != nil {
		return report{}, fmt.Errorf("failed to save report: %w", err)
	}
	id, err := result.LastInsertId()
	if err != nil {
		return report{}, fmt.Errorf("failed to read report id: %w", err)
	}
	return report{ID: id, Label: period.Label, Start: start, End: now, Generated: now, Rows: rows}, nil
}

func (ds *dataStore) reportCounts(start, end time.Time) ([]reportKindRow, error) {
	rows, err := ds.db.Query(
		`SELECT kind, COUNT(*), COALESCE(SUM(CASE WHEN healthy = 0 THEN 1 ELSE 0 END), 0) FROM check_results WHERE checked_at >= ? AND checked_at <= ? GROUP BY kind`,
		start.Unix(), end.Unix(),
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	byKind := map[string]reportKindRow{}
	for rows.Next() {
		var row reportKindRow
		if err := rows.Scan(&row.Kind, &row.Total, &row.Failed); err != nil {
			return nil, err
		}
		byKind[row.Kind] = row
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	result := make([]reportKindRow, 0, len(checkKinds))
	for _, kind := range checkKinds {
		row := byKind[kind]
		row.Kind = kind
		result = append(result, row)
	}
	return result, nil
}

const reportColumns = `id, label, window_start, window_end, generated_at, summary, email_status`

func scanReport(scan func(dest ...any) error) (report, error) {
	var rep report
	var start, end, generated int64
	var summary string
	if err := scan(&rep.ID, &rep.Label, &start, &end, &generated, &summary, &rep.EmailStatus); err != nil {
		return report{}, err
	}
	if err := json.Unmarshal([]byte(summary), &rep.Rows); err != nil {
		return report{}, fmt.Errorf("failed to read report %d: %w", rep.ID, err)
	}
	rep.Start = time.Unix(start, 0)
	rep.End = time.Unix(end, 0)
	rep.Generated = time.Unix(generated, 0)
	return rep, nil
}

func (ds *dataStore) loadReport(id int64) (report, bool, error) {
	rep, err := scanReport(ds.db.QueryRow(`SELECT `+reportColumns+` FROM reports WHERE id = ?`, id).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return report{}, false, nil
	}
	if err != nil {
		return report{}, false, err
	}
	return rep, true, nil
}

func (ds *dataStore) listReports(limit int) ([]report, error) {
	rows, err := ds.db.Query(`SELECT `+reportColumns+` FROM reports ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var reports []report
	for rows.Next() {
		rep, err := scanReport(rows.Scan)
		if err != nil {
			return nil, err
		}
		reports = append(reports, rep)
	}
	return reports, rows.Err()
}

func (ds *dataStore) setReportEmailStatus(id int64, status string) error {
	_, err := ds.db.Exec(`UPDATE reports SET email_status = ? WHERE id = ?`, status, id)
	return err
}

func (ds *dataStore) pruneReports(now time.Time) (int64, error) {
	days, err := ds.intSetting(reportRetentionSettingKey, defaultReportRetentionDays)
	if err != nil {
		return 0, err
	}
	cutoff := now.AddDate(0, 0, -days).Unix()
	var deleted int64
	statements := []string{
		`DELETE FROM trend_jobs WHERE report_id IN (SELECT id FROM trend_reports WHERE generated_at < ?)`,
		`DELETE FROM trend_jobs WHERE status = 'failed' AND finished_at < ?`,
		`DELETE FROM reports WHERE generated_at < ?`,
		`DELETE FROM trend_reports WHERE generated_at < ?`,
	}
	for _, statement := range statements {
		result, err := ds.db.Exec(statement, cutoff)
		if err != nil {
			return deleted, err
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return deleted, err
		}
		deleted += affected
	}
	return deleted, nil
}

func emailReport(acct account, rep report) string {
	return deliverEmail(acct, "Health Analytics report: "+rep.Label, reportEmailBody(rep))
}

func deliverEmail(acct account, subject, body string) string {
	settings, err := loadSMTPSettings()
	if err != nil {
		log.Printf("WARNING: Failed to load email settings: %v", err)
		return "Not emailed: failed to load email settings."
	}
	if !settings.configured() {
		return "Not emailed: set up email under Settings, Email setup."
	}
	if acct.email == "" {
		return "Not emailed: add your email address under Settings, Two-factor sign-in."
	}
	if err := sendMail(settings, acct.email, subject, body); err != nil {
		log.Printf("WARNING: Failed to email %q: %v", subject, err)
		return "Email failed: " + err.Error()
	}
	return "Emailed to " + acct.email
}

func reportEmailBody(rep report) string {
	var body strings.Builder
	fmt.Fprintf(&body, "%s\nCovers %s\nGenerated %s\n\n", rep.Label, rep.Covers(), rep.GeneratedText())
	fmt.Fprintf(&body, "%-12s %8s %8s %8s\n", "Check type", "Total", "Passed", "Failed")
	for _, row := range rep.Rows {
		fmt.Fprintf(&body, "%-12s %8d %8d %8d\n", row.Kind, row.Total, row.Passed(), row.Failed)
	}
	fmt.Fprintf(&body, "%-12s %8d %8d %8d\n", "All", rep.Total(), rep.Passed(), rep.Failed())
	body.WriteString("\nOpen the Reports page in Health Analytics for details.\n")
	return body.String()
}
