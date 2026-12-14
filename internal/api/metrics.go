package api

import (
	"fmt"
	"strings"
	"sync/atomic"
	"time"
)

var latencyBucketsNanos = [11]uint64{
	5_000_000,
	10_000_000,
	25_000_000,
	50_000_000,
	100_000_000,
	250_000_000,
	500_000_000,
	1_000_000_000,
	2_500_000_000,
	5_000_000_000,
	10_000_000_000,
}

type httpMetrics struct {
	requestsTotal   atomic.Uint64
	errorsTotal     atomic.Uint64
	latencyCount    atomic.Uint64
	latencySumNanos atomic.Uint64
	buckets         [11]atomic.Uint64
}

func (m *httpMetrics) observe(isErr bool, d time.Duration) {
	ns := uint64(max(d.Nanoseconds(), 0))
	m.requestsTotal.Add(1)
	if isErr {
		m.errorsTotal.Add(1)
	}
	m.latencyCount.Add(1)
	m.latencySumNanos.Add(ns)
	for i, bound := range latencyBucketsNanos {
		if ns <= bound {
			m.buckets[i].Add(1)
		}
	}
}

func (m *httpMetrics) render() string {
	var b strings.Builder
	req := m.requestsTotal.Load()
	errs := m.errorsTotal.Load()
	cnt := m.latencyCount.Load()
	sum := m.latencySumNanos.Load()

	b.WriteString("# HELP dok3_http_requests_total Total HTTP requests.\n")
	b.WriteString("# TYPE dok3_http_requests_total counter\n")
	fmt.Fprintf(&b, "dok3_http_requests_total %d\n", req)
	b.WriteString("# HELP dok3_http_errors_total Total HTTP errors.\n")
	b.WriteString("# TYPE dok3_http_errors_total counter\n")
	fmt.Fprintf(&b, "dok3_http_errors_total %d\n", errs)
	b.WriteString("# HELP dok3_http_request_duration_seconds HTTP request latency.\n")
	b.WriteString("# TYPE dok3_http_request_duration_seconds histogram\n")
	fmt.Fprintf(&b, "dok3_http_request_duration_seconds_count %d\n", cnt)
	fmt.Fprintf(&b, "dok3_http_request_duration_seconds_sum %g\n", float64(sum)/1e9)
	for i, bound := range latencyBucketsNanos {
		fmt.Fprintf(&b, "dok3_http_request_duration_seconds_bucket{le=\"%g\"} %d\n", float64(bound)/1e9, m.buckets[i].Load())
	}
	fmt.Fprintf(&b, "dok3_http_request_duration_seconds_bucket{le=\"+Inf\"} %d\n", cnt)
	return b.String()
}
