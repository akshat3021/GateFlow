package gateway

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/akshat3021/GateFlow/internal/config"
)

func metricRequest(g *Gateway, method, path string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r := httptest.NewRequest(method, path, nil)
	r.Host = "127.0.0.1:8080"
	g.ServeHTTP(w, r)
	return w
}

func TestObservabilityOptInAndSafeLabels(t *testing.T) {
	up := newStub(t, "users", nil)
	cfg := baseCfg(map[string]string{"users": up.URL}, rt("/api/users", "users", true))
	disabled := start(t, cfg)
	if w := metricRequest(disabled.gw, "GET", "/_gateflow/metrics"); w.Code != 404 {
		t.Fatalf("disabled metrics: %d", w.Code)
	}
	cfg.Observability = config.Observability{Metrics: true, AccessLog: true}
	e := start(t, cfg)
	for _, tc := range []struct {
		method, path string
		status       int
	}{
		{"GET", "/api/users/SECRET-MARKER?token=SECRET-MARKER", 200},
		{"GET", "/missing/SECRET-MARKER", 404},
		{"GET", "/healthz", 200},
		{"POST", "/_gateflow/metrics", 405},
		{"HEAD", "/_gateflow/metrics", 200},
	} {
		if w := metricRequest(e.gw, tc.method, tc.path); w.Code != tc.status {
			t.Fatalf("%s %s: got %d, want %d", tc.method, tc.path, w.Code, tc.status)
		}
	}
	w := metricRequest(e.gw, "GET", "/_gateflow/metrics")
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("metrics response: %d %v", w.Code, w.Header())
	}
	body := w.Body.String()
	for _, want := range []string{
		`gateflow_requests_total{route="/api/users",outcome="2xx"} 1`,
		`gateflow_requests_total{route="unmatched",outcome="4xx"} 1`,
		`gateflow_requests_total{route="/healthz",outcome="2xx"} 1`,
		`gateflow_request_duration_seconds_bucket{route="/api/users",le="+Inf"} 1`,
		`gateflow_request_duration_seconds_count{route="/api/users"} 1`,
		`gateflow_upstream_attempts_total{upstream="users",outcome="2xx"} 1`,
		`gateflow_upstream_in_flight{upstream="users"} 0`,
		"gateflow_requests_in_flight 0",
	} {
		if !strings.Contains(body, want+"\n") {
			t.Errorf("missing %q", want)
		}
	}
	logs := e.logs.String()
	if strings.Contains(body+logs, "SECRET-MARKER") {
		t.Fatal("client path/query leaked")
	}
	if strings.Count(logs, "request complete") != 3 {
		t.Fatalf("expected three completion logs: %s", logs)
	}
}

func TestMetricsConcurrentAccounting(t *testing.T) {
	cfg := baseCfg(map[string]string{"users": "http://127.0.0.1:9001"}, rt("/api/users", "users", true))
	m := newMetrics(cfg)
	var wg sync.WaitGroup
	for range 100 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			m.begin()
			m.selectUpstream("users")
			m.finish(&observation{route: "/api/users", upstream: "users"}, "2xx", 20*time.Millisecond)
		}()
	}
	wg.Wait()
	s := m.routes["/api/users"]
	if m.active != 0 || m.upstreams["users"].active != 0 || s.count != 100 || s.counts[0] != 100 ||
		s.buckets[0] != 0 || s.buckets[2] != 100 || s.buckets[7] != 100 {
		t.Fatalf("incorrect accounting: %+v", s)
	}
}

func TestObservedWriterFlushAndAbort(t *testing.T) {
	rec := httptest.NewRecorder()
	w := &observedWriter{ResponseWriter: rec}
	if err := http.NewResponseController(w).Flush(); err != nil || !rec.Flushed || w.status != 200 {
		t.Fatalf("flush: %v, status %d", err, w.status)
	}
	if got := statusClass(200, false); got != "aborted" {
		t.Fatalf("aborted response got %q", got)
	}
}

func TestMetricsHealthAndBreakerState(t *testing.T) {
	cfg := baseCfg(map[string]string{"users": "http://127.0.0.1:9001"})
	cfg.Upstreams[0].CircuitBreaker = &config.CircuitBreaker{FailureThreshold: 1, OpenTimeout: config.Duration{Duration: time.Second}}
	cfg.UpstreamPools = []config.UpstreamPool{{Name: "pool", Upstreams: []string{"users"}, Algorithm: config.RoundRobin}}
	cfg.Observability.Metrics = true
	e := start(t, cfg)
	e.gw.pools[0].setHealth(0, true)
	a, ok := e.gw.breakers["users"].acquire()
	if !ok {
		t.Fatal("initial circuit unavailable")
	}
	a.result = attemptFailure
	a.finish()
	body := metricRequest(e.gw, "GET", "/_gateflow/metrics").Body.String()
	for _, want := range []string{
		`gateflow_pool_member_healthy{pool="pool",upstream="users"} 1`,
		`gateflow_circuit_state{upstream="users",state="open"} 1`,
		`gateflow_circuit_state{upstream="users",state="closed"} 0`,
	} {
		if !strings.Contains(body, want+"\n") {
			t.Errorf("missing %q", want)
		}
	}
}
