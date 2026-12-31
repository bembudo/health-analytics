package main

import (
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const endpointPageSize = 50

var endpointRanges = []struct {
	Key   string
	Label string
	Span  time.Duration
}{
	{"1h", "Last hour", time.Hour},
	{"6h", "Last 6 hours", 6 * time.Hour},
	{"24h", "Last 24 hours", 24 * time.Hour},
	{"7d", "Last 7 days", 7 * 24 * time.Hour},
}

type endpointRange struct {
	Key      string
	Label    string
	Href     string
	Selected bool
}

type endpointSample struct {
	Time     string
	Interval string
	Ping     string
	Healthy  bool
	Ms       int64
}

type endpointDetailPage struct {
	Username  string
	Kind      string
	Endpoint  string
	Ranges    []endpointRange
	Samples   []endpointSample
	Chart     latencyChart
	Summary   string
	Empty     bool
	Retention int
	Page      int
	PageCount int
	PrevHref  string
	NextHref  string
	FirstRow  int
	LastRow   int
	TotalRows int64
}

func endpointRangeFor(key string) (time.Duration, string) {
	for _, span := range endpointRanges {
		if span.Key == key {
			return span.Span, span.Key
		}
	}
	return time.Hour, "1h"
}

func formatInterval(d time.Duration) string {
	switch {
	case d <= 0:
		return "—"
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm %ds", int(d.Minutes()), int(d.Seconds())%60)
	default:
		return fmt.Sprintf("%dh %dm", int(d.Hours()), int(d.Minutes())%60)
	}
}

func handleEndpointDetail(w http.ResponseWriter, r *http.Request, acct account) {
	kind := r.URL.Query().Get("kind")
	label := r.URL.Query().Get("label")
	if kind != "HTTP" && kind != "DNS" && kind != "TCP" || label == "" {
		http.NotFound(w, r)
		return
	}
	span, rangeKey := endpointRangeFor(r.URL.Query().Get("range"))
	now := time.Now()
	start := now.Add(-span)

	page := endpointDetailPage{
		Username: acct.username,
		Kind:     kind,
		Endpoint: label,
	}
	pageNumber, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if pageNumber < 1 {
		pageNumber = 1
	}
	offset := (pageNumber - 1) * endpointPageSize

	checks, err := store.endpointChecks(kind, label, start, endpointPageSize+1, offset)
	if err != nil {
		log.Printf("WARNING: Failed to load endpoint history: %v", err)
		http.Error(w, "failed to load endpoint", http.StatusInternalServerError)
		return
	}
	summary, err := store.endpointSummary(kind, label, start)
	if err != nil {
		log.Printf("WARNING: Failed to summarise endpoint history: %v", err)
		http.Error(w, "failed to load endpoint", http.StatusInternalServerError)
		return
	}
	buckets, err := store.endpointBuckets(kind, label, start, bucketSecondsFor(span))
	if err != nil {
		log.Printf("WARNING: Failed to chart endpoint history: %v", err)
		http.Error(w, "failed to load endpoint", http.StatusInternalServerError)
		return
	}
	retention, err := store.retentionDays()
	if err != nil {
		log.Printf("WARNING: Failed to load retention: %v", err)
		http.Error(w, "failed to load endpoint", http.StatusInternalServerError)
		return
	}

	page.Retention = retention
	for _, rng := range endpointRanges {
		query := url.Values{"kind": {kind}, "label": {label}, "range": {rng.Key}}
		page.Ranges = append(page.Ranges, endpointRange{
			Key:      rng.Key,
			Label:    rng.Label,
			Href:     "/endpoints?" + query.Encode(),
			Selected: rng.Key == rangeKey,
		})
	}
	page.Empty = summary.Checks == 0
	page.TotalRows = summary.Checks
	page.Page = pageNumber
	page.PageCount = int((summary.Checks + endpointPageSize - 1) / endpointPageSize)
	hasNext := len(checks) > endpointPageSize
	if hasNext {
		query := url.Values{"kind": {kind}, "label": {label}, "range": {rangeKey}, "page": {strconv.Itoa(pageNumber + 1)}}
		page.NextHref = "/endpoints?" + query.Encode()
	}
	if pageNumber > 1 {
		query := url.Values{"kind": {kind}, "label": {label}, "range": {rangeKey}, "page": {strconv.Itoa(pageNumber - 1)}}
		page.PrevHref = "/endpoints?" + query.Encode()
	}
	visible := len(checks)
	if hasNext {
		visible = endpointPageSize
	}
	if visible > 0 {
		page.FirstRow = offset + 1
		page.LastRow = offset + visible
	}

	for i := 0; i < visible; i++ {
		check := checks[i]
		sample := endpointSample{
			Time:    time.Unix(check.checkedAt, 0).Format(time.DateTime),
			Ping:    "—",
			Healthy: check.healthy,
			Ms:      check.latencyMs,
		}
		if i+1 < len(checks) {
			sample.Interval = formatInterval(time.Duration(check.checkedAt-checks[i+1].checkedAt) * time.Second)
		} else {
			sample.Interval = "—"
		}
		if check.healthy {
			sample.Ping = fmt.Sprintf("%d ms", check.latencyMs)
		}
		page.Samples = append(page.Samples, sample)
	}
	page.Chart = buildLatencyChart(buckets, start, now)
	if summary.Checks > 0 && summary.AvgMs.Valid {
		page.Summary = fmt.Sprintf("%d checks · %d failed · average %.0f ms · max %d ms", summary.Checks, summary.Failed, summary.AvgMs.Float64, summary.MaxMs.Int64)
	} else if summary.Checks > 0 {
		page.Summary = fmt.Sprintf("%d checks · all failed", summary.Checks)
	}
	renderPage(w, "endpoint.html", page, http.StatusOK)
}

type chartPoint struct {
	X     float64
	Y     float64
	Label string
}

type chartTick struct {
	X     float64
	Y     float64
	Label string
}

type latencyChart struct {
	Width    float64
	Height   float64
	Left     float64
	Top      float64
	Bottom   float64
	Right    float64
	Polyline string
	Points   []chartPoint
	YTicks   []chartTick
	XTicks   []chartTick
	Empty    bool
}

func bucketSecondsFor(span time.Duration) int64 {
	switch {
	case span <= 6*time.Hour:
		return 60
	case span <= 24*time.Hour:
		return 300
	default:
		return 3600
	}
}

func buildLatencyChart(buckets []chartBucket, start, end time.Time) latencyChart {
	const (
		width  = 960.0
		height = 260.0
		left   = 64.0
		right  = 24.0
		top    = 16.0
		bottom = 36.0
	)
	chart := latencyChart{Width: width, Height: height, Left: left, Top: top, Bottom: bottom, Right: right}
	plotWidth := width - left - right
	plotHeight := height - top - bottom

	if len(buckets) == 0 {
		chart.Empty = true
		return chart
	}
	var maxMs int64
	for _, bucket := range buckets {
		if bucket.MaxMs > maxMs {
			maxMs = bucket.MaxMs
		}
	}
	if maxMs < 1 {
		maxMs = 1
	}
	span := end.Sub(start).Seconds()
	if span <= 0 {
		span = 1
	}
	xFor := func(at int64) float64 {
		return left + float64(at-start.Unix())/span*plotWidth
	}
	yFor := func(ms float64) float64 {
		return top + plotHeight - ms/float64(maxMs)*plotHeight
	}

	for step := 0; step <= 4; step++ {
		ms := maxMs * int64(step) / 4
		chart.YTicks = append(chart.YTicks, chartTick{X: left, Y: yFor(float64(ms)), Label: fmt.Sprintf("%d ms", ms)})
	}
	timeLayout := time.TimeOnly
	if span > 24*3600 {
		timeLayout = "Jan 2 15:04"
	}
	for step := 0; step <= 4; step++ {
		at := start.Add(time.Duration(float64(step)/4*span) * time.Second)
		chart.XTicks = append(chart.XTicks, chartTick{X: xFor(at.Unix()), Y: top + plotHeight, Label: at.Format(timeLayout)})
	}

	var polyline []string
	for _, bucket := range buckets {
		center := bucket.Start + bucketSecondsFor(end.Sub(start))/2
		x := xFor(center)
		y := yFor(bucket.AvgMs)
		polyline = append(polyline, fmt.Sprintf("%.1f,%.1f", x, y))
		chart.Points = append(chart.Points, chartPoint{
			X:     x,
			Y:     y,
			Label: fmt.Sprintf("%s · avg %.0f ms · min %d · max %d ms", time.Unix(bucket.Start, 0).Format(time.DateTime), bucket.AvgMs, bucket.MinMs, bucket.MaxMs),
		})
	}
	chart.Polyline = strings.Join(polyline, " ")
	return chart
}
