package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"time"
)

const (
	trendLatencySampleLimit = 5000
	trendChangeThreshold    = 10.0
	trendNotComparable      = "n/a"
	trendColumns            = `id, label, window_start, window_end, generated_at, model, stats, analysis, email_status`
	trendSystemPrompt       = `You review latency history from an uptime monitor for a small self-hosted setup. Use only the figures provided and do not invent causes. Name endpoints whose latency is rising or falling, endpoints with failures, and endpoints where p95 is much higher than the median. Finish with concrete checks the owner can run next. Keep the answer under 400 words with the headings Summary, Concerns, and Next steps.`
)

var errNoTrendData = errors.New("no HTTP, DNS, or TCP checks in the period")

type latencyStats struct {
	Kind       string  `json:"kind"`
	Label      string  `json:"label"`
	Checks     int64   `json:"checks"`
	Failed     int64   `json:"failed"`
	Min        int64   `json:"min"`
	Median     int64   `json:"median"`
	P95        int64   `json:"p95"`
	Max        int64   `json:"max"`
	Mean       float64 `json:"mean"`
	FirstMean  float64 `json:"firstMean"`
	SecondMean float64 `json:"secondMean"`
	ChangePct  float64 `json:"changePct"`
	Direction  string  `json:"direction"`
}

func (stats latencyStats) HasHealthy() bool {
	return stats.Checks > stats.Failed
}

type latencyAccumulator struct {
	stats       latencyStats
	healthy     int64
	sum         float64
	firstSum    float64
	secondSum   float64
	firstCount  int64
	secondCount int64
	samples     []int64
}

func (acc *latencyAccumulator) add(healthy bool, latency int64, secondHalf bool) {
	acc.stats.Checks++
	if !healthy {
		acc.stats.Failed++
		return
	}
	acc.healthy++
	if acc.healthy == 1 || latency < acc.stats.Min {
		acc.stats.Min = latency
	}
	if acc.healthy == 1 || latency > acc.stats.Max {
		acc.stats.Max = latency
	}
	acc.sum += float64(latency)
	if secondHalf {
		acc.secondSum += float64(latency)
		acc.secondCount++
	} else {
		acc.firstSum += float64(latency)
		acc.firstCount++
	}
	if len(acc.samples) < trendLatencySampleLimit {
		acc.samples = append(acc.samples, latency)
	} else if slot := rand.Int64N(acc.healthy); slot < trendLatencySampleLimit {
		acc.samples[slot] = latency
	}
}

func (acc *latencyAccumulator) finish(kind, label string) latencyStats {
	stats := acc.stats
	stats.Kind = kind
	stats.Label = label
	stats.Direction = trendNotComparable
	if acc.healthy == 0 {
		return stats
	}
	slices.Sort(acc.samples)
	stats.Median = percentile(acc.samples, 0.5)
	stats.P95 = percentile(acc.samples, 0.95)
	stats.Mean = acc.sum / float64(acc.healthy)
	if acc.firstCount > 0 && acc.secondCount > 0 {
		stats.FirstMean = acc.firstSum / float64(acc.firstCount)
		stats.SecondMean = acc.secondSum / float64(acc.secondCount)
		if stats.FirstMean > 0 {
			stats.ChangePct = (stats.SecondMean - stats.FirstMean) / stats.FirstMean * 100
			stats.Direction = trendDirection(stats.ChangePct)
		}
	}
	return stats
}

func percentile(sorted []int64, fraction float64) int64 {
	rank := int(math.Ceil(fraction * float64(len(sorted))))
	return sorted[max(rank, 1)-1]
}

func trendDirection(changePct float64) string {
	switch {
	case changePct >= trendChangeThreshold:
		return "rising"
	case changePct <= -trendChangeThreshold:
		return "falling"
	default:
		return "stable"
	}
}

func (ds *dataStore) latencyStatsFor(start, end time.Time) ([]latencyStats, error) {
	var first, last sql.NullInt64
	if err := ds.db.QueryRow(
		`SELECT MIN(checked_at), MAX(checked_at) FROM check_results WHERE kind IN ('HTTP', 'DNS', 'TCP') AND checked_at >= ? AND checked_at <= ?`,
		start.Unix(), end.Unix(),
	).Scan(&first, &last); err != nil {
		return nil, err
	}
	if !first.Valid {
		return nil, nil
	}
	midpoint := first.Int64 + (last.Int64-first.Int64)/2
	rows, err := ds.db.Query(
		`SELECT kind, label, healthy, latency_ms, checked_at FROM check_results WHERE kind IN ('HTTP', 'DNS', 'TCP') AND checked_at >= ? AND checked_at <= ? ORDER BY CASE kind WHEN 'HTTP' THEN 1 WHEN 'DNS' THEN 2 ELSE 3 END, label, id`,
		start.Unix(), end.Unix(),
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var result []latencyStats
	var current *latencyAccumulator
	var kind, label string
	for rows.Next() {
		var rowKind, rowLabel string
		var healthy bool
		var latency, checkedAt int64
		if err := rows.Scan(&rowKind, &rowLabel, &healthy, &latency, &checkedAt); err != nil {
			return nil, err
		}
		if current == nil || rowKind != kind || rowLabel != label {
			if current != nil {
				result = append(result, current.finish(kind, label))
			}
			current = &latencyAccumulator{}
			kind, label = rowKind, rowLabel
		}
		current.add(healthy, latency, checkedAt >= midpoint)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if current != nil {
		result = append(result, current.finish(kind, label))
	}
	return result, nil
}

type trendReport struct {
	ID          int64
	Label       string
	Start       time.Time
	End         time.Time
	Generated   time.Time
	Model       string
	Stats       []latencyStats
	Analysis    string
	EmailStatus string
}

func (rep trendReport) Covers() string {
	return rep.Start.Format(reportTimeLayout) + " to " + rep.End.Format(reportTimeLayout)
}

func (rep trendReport) GeneratedText() string {
	return rep.Generated.Format(reportTimeLayout)
}

func trendMessages(period reportPeriod, start, end time.Time, stats []latencyStats) []openRouterMessage {
	var user strings.Builder
	fmt.Fprintf(&user, "Period: %s, from %s to %s.\n", period.Label, start.Format(reportTimeLayout), end.Format(reportTimeLayout))
	user.WriteString("Latency figures are in milliseconds and use healthy checks only. Failed checks are counted separately. First and second half means split the time span of the recorded checks at its midpoint. A change of 10% or more counts as rising or falling.\n\n")
	for _, stat := range stats {
		if !stat.HasHealthy() {
			fmt.Fprintf(&user, "%s %s: checks=%d failed=%d latency=none (no healthy checks)\n", stat.Kind, stat.Label, stat.Checks, stat.Failed)
			continue
		}
		fmt.Fprintf(&user, "%s %s: checks=%d failed=%d min=%d median=%d p95=%d max=%d mean=%.1f first_half_mean=%.1f second_half_mean=%.1f change=%+.1f%% trend=%s\n",
			stat.Kind, stat.Label, stat.Checks, stat.Failed, stat.Min, stat.Median, stat.P95, stat.Max, stat.Mean, stat.FirstMean, stat.SecondMean, stat.ChangePct, stat.Direction)
	}
	return []openRouterMessage{
		{Role: "system", Content: trendSystemPrompt},
		{Role: "user", Content: user.String()},
	}
}

func checkTrendPeriod(period reportPeriod) (string, string, error) {
	retention, err := store.retentionDays()
	if err != nil {
		return "", "", err
	}
	if period.Days > retention {
		return "", "", errPeriodExceedsRetention
	}
	return loadOpenRouterConfig()
}

func generateTrend(period reportPeriod, now time.Time) (trendReport, error) {
	key, model, err := checkTrendPeriod(period)
	if err != nil {
		return trendReport{}, err
	}
	start := now.AddDate(0, 0, -period.Days)
	stats, err := store.latencyStatsFor(start, now)
	if err != nil {
		return trendReport{}, fmt.Errorf("failed to read latency history: %w", err)
	}
	if len(stats) == 0 {
		return trendReport{}, errNoTrendData
	}
	analysis, err := openRouterChat(key, model, trendMessages(period, start, now, stats), 0, openRouterAnalysisTimeout)
	if err != nil {
		return trendReport{}, err
	}
	if strings.TrimSpace(analysis) == "" {
		return trendReport{}, errors.New("OpenRouter returned an empty analysis")
	}
	statsJSON, err := json.Marshal(stats)
	if err != nil {
		return trendReport{}, fmt.Errorf("failed to encode trend analysis: %w", err)
	}
	result, err := store.db.Exec(
		`INSERT INTO trend_reports (label, window_start, window_end, generated_at, model, stats, analysis) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		period.Label, start.Unix(), now.Unix(), now.Unix(), model, string(statsJSON), analysis,
	)
	if err != nil {
		return trendReport{}, fmt.Errorf("failed to save trend analysis: %w", err)
	}
	id, err := result.LastInsertId()
	if err != nil {
		return trendReport{}, fmt.Errorf("failed to read trend analysis id: %w", err)
	}
	return trendReport{ID: id, Label: period.Label, Start: start, End: now, Generated: now, Model: model, Stats: stats, Analysis: analysis}, nil
}

func scanTrend(scan func(dest ...any) error) (trendReport, error) {
	var rep trendReport
	var start, end, generated int64
	var stats string
	if err := scan(&rep.ID, &rep.Label, &start, &end, &generated, &rep.Model, &stats, &rep.Analysis, &rep.EmailStatus); err != nil {
		return trendReport{}, err
	}
	if err := json.Unmarshal([]byte(stats), &rep.Stats); err != nil {
		return trendReport{}, fmt.Errorf("failed to read trend analysis %d: %w", rep.ID, err)
	}
	rep.Start = time.Unix(start, 0)
	rep.End = time.Unix(end, 0)
	rep.Generated = time.Unix(generated, 0)
	return rep, nil
}

func (ds *dataStore) loadTrend(id int64) (trendReport, bool, error) {
	rep, err := scanTrend(ds.db.QueryRow(`SELECT `+trendColumns+` FROM trend_reports WHERE id = ?`, id).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return trendReport{}, false, nil
	}
	if err != nil {
		return trendReport{}, false, err
	}
	return rep, true, nil
}

func (ds *dataStore) listTrends(limit int) ([]trendReport, error) {
	rows, err := ds.db.Query(`SELECT `+trendColumns+` FROM trend_reports ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var trends []trendReport
	for rows.Next() {
		rep, err := scanTrend(rows.Scan)
		if err != nil {
			return nil, err
		}
		trends = append(trends, rep)
	}
	return trends, rows.Err()
}

func (ds *dataStore) setTrendEmailStatus(id int64, status string) error {
	_, err := ds.db.Exec(`UPDATE trend_reports SET email_status = ? WHERE id = ?`, status, id)
	return err
}

func emailTrend(acct account, rep trendReport) string {
	return deliverEmail(acct, "Health Analytics trend analysis: "+rep.Label, trendEmailBody(rep))
}

func trendEmailBody(rep trendReport) string {
	var body strings.Builder
	fmt.Fprintf(&body, "%s\nCovers %s\nGenerated %s\nModel %s\n\n", rep.Label, rep.Covers(), rep.GeneratedText(), rep.Model)
	body.WriteString(rep.Analysis)
	body.WriteString("\n\nOpen the Trend analysis in Health Analytics for the latency figures behind it.\n")
	return body.String()
}

type trendJob struct {
	ID       int64     `json:"id"`
	Label    string    `json:"label"`
	Started  time.Time `json:"started"`
	Finished time.Time `json:"finished"`
	Status   string    `json:"status"`
	ReportID int64     `json:"reportId"`
	Message  string    `json:"message"`
}

func (job trendJob) Running() bool {
	return job.Status == "running"
}

func (job trendJob) StartedText() string {
	return job.Started.Format(reportTimeLayout)
}

func (job trendJob) FinishedText() string {
	if job.Finished.IsZero() {
		return ""
	}
	return job.Finished.Format(reportTimeLayout)
}

func (ds *dataStore) createTrendJob(label string, now time.Time) (int64, error) {
	result, err := ds.db.Exec(`INSERT INTO trend_jobs (label, started_at, status) VALUES (?, ?, 'running')`, label, now.Unix())
	if err != nil {
		return 0, err
	}
	return result.LastInsertId()
}

func (ds *dataStore) finishTrendJob(id int64, reportID int64, message string, now time.Time) error {
	status := "done"
	if message != "" {
		status = "failed"
	}
	_, err := ds.db.Exec(`UPDATE trend_jobs SET status = ?, finished_at = ?, report_id = ?, message = ? WHERE id = ?`, status, now.Unix(), reportID, message, id)
	return err
}

func (ds *dataStore) failInterruptedTrendJobs(now time.Time) error {
	_, err := ds.db.Exec(`UPDATE trend_jobs SET status = 'failed', finished_at = ?, message = 'Interrupted by a daemon restart. Run the analysis again.' WHERE status = 'running'`, now.Unix())
	return err
}

func (ds *dataStore) listTrendJobs(limit int) ([]trendJob, error) {
	rows, err := ds.db.Query(`SELECT id, label, started_at, finished_at, status, report_id, message FROM trend_jobs WHERE status IN ('running', 'failed') ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	jobs := []trendJob{}
	for rows.Next() {
		job, err := scanTrendJob(rows.Scan)
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, job)
	}
	return jobs, rows.Err()
}

func scanTrendJob(scan func(dest ...any) error) (trendJob, error) {
	var job trendJob
	var started, finished int64
	if err := scan(&job.ID, &job.Label, &started, &finished, &job.Status, &job.ReportID, &job.Message); err != nil {
		return trendJob{}, err
	}
	job.Started = time.Unix(started, 0)
	if finished > 0 {
		job.Finished = time.Unix(finished, 0)
	}
	return job, nil
}

func (ds *dataStore) loadTrendJob(id int64) (trendJob, bool, error) {
	job, err := scanTrendJob(ds.db.QueryRow(`SELECT id, label, started_at, finished_at, status, report_id, message FROM trend_jobs WHERE id = ?`, id).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return trendJob{}, false, nil
	}
	if err != nil {
		return trendJob{}, false, err
	}
	return job, true, nil
}
