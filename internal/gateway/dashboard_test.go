package gateway

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/akshat3021/GateFlow/internal/config"
)

func dashboardRequest(g *Gateway, method, path, host string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, nil)
	r.Host = host
	w := httptest.NewRecorder()
	g.ServeHTTP(w, r)
	return w
}

func TestDashboardAccessAndSnapshot(t *testing.T) {
	up := newStub(t, "users", nil)
	cfg := baseCfg(map[string]string{"users": up.URL}, rt("/api/users", "users", true))
	cfg.Observability.Metrics = true
	cfg.Observability.AccessLog = true
	disabled := start(t, cfg)
	if w := dashboardRequest(disabled.gw, "GET", "/_gateflow/dashboard", "127.0.0.1:8080"); w.Code != 404 {
		t.Fatalf("disabled dashboard: %d", w.Code)
	}
	cfg.Observability.Dashboard = true
	e := start(t, cfg)
	metricRequest(e.gw, "GET", "/api/users/SECRET-MARKER?secret=SECRET-MARKER")
	metricRequest(e.gw, "GET", "/healthz")
	for _, tc := range []struct {
		path, mime, contents string
	}{
		{"/_gateflow/dashboard", "text/html", "Traffic &amp; reliability"},
		{"/_gateflow/dashboard.css", "text/css", ".kpis"},
		{"/_gateflow/dashboard.js", "text/javascript", "fetch("},
		{"/_gateflow/snapshot", "application/json", "sampled_at"},
	} {
		w := dashboardRequest(e.gw, "GET", tc.path, "127.0.0.1:8080")
		if w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), tc.mime) ||
			!strings.Contains(w.Body.String(), tc.contents) || w.Header().Get("Cache-Control") != "no-store" ||
			!strings.Contains(w.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'") {
			t.Fatalf("%s: response %d %v", tc.path, w.Code, w.Header())
		}
		w = dashboardRequest(e.gw, "HEAD", tc.path, "[::1]:8080")
		if w.Code != 200 || w.Body.Len() != 0 {
			t.Fatalf("HEAD %s: %d body=%q", tc.path, w.Code, w.Body.String())
		}
		w = dashboardRequest(e.gw, "POST", tc.path, "127.0.0.1:8080")
		if w.Code != 405 || w.Header().Get("Allow") != "GET, HEAD" {
			t.Fatalf("POST %s: %d", tc.path, w.Code)
		}
		w = dashboardRequest(e.gw, "GET", tc.path, "rebound.example:8080")
		if w.Code != 403 {
			t.Fatalf("non-loopback Host %s: %d", tc.path, w.Code)
		}
	}
	w := dashboardRequest(e.gw, "GET", "/_gateflow/snapshot", "127.0.0.1:8080")
	var s dashboardSnapshot
	if err := json.Unmarshal(w.Body.Bytes(), &s); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(w.Body.String(), "SECRET-MARKER") || s.Active != 0 || len(s.Upstreams) != 1 ||
		s.Upstreams[0].Count != 1 || s.Upstreams[0].Outcomes["2xx"] != 1 || len(s.Routes) != 3 ||
		s.SampledAt.Before(s.StartedAt) {
		t.Fatalf("unexpected snapshot: %+v", s)
	}
	for _, r := range s.Routes {
		want := uint64(1)
		if r.Name == "unmatched" {
			want = 0
		}
		if r.Count != want {
			t.Fatalf("dashboard traffic contaminated route %s: %+v", r.Name, r)
		}
	}
	if strings.Count(e.logs.String(), "request complete") != 2 {
		t.Fatal("dashboard requests must not enter access logs")
	}
	for _, path := range []string{"/_gateflow/dashboard/extra", "/_gateflow/snapshot?x=1", "/_gateflow/%64ashboard"} {
		w := dashboardRequest(e.gw, "GET", path, "127.0.0.1:8080")
		if w.Code != 404 && w.Code != 400 {
			t.Fatalf("non-exact target %s: %d", path, w.Code)
		}
	}
}

func TestDashboardSnapshotConcurrent(t *testing.T) {
	cfg := baseCfg(map[string]string{"users": "http://127.0.0.1:9001"}, rt("/api/users", "users", true))
	cfg.Observability = config.Observability{Metrics: true, Dashboard: true}
	cfg.Upstreams[0].CircuitBreaker = &config.CircuitBreaker{FailureThreshold: 1, OpenTimeout: config.Duration{Duration: time.Second}}
	cfg.UpstreamPools = []config.UpstreamPool{{Name: "pool", Upstreams: []string{"users"}, Algorithm: config.RoundRobin}}
	e := start(t, cfg)
	e.gw.pools[0].setHealth(0, true)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for range 100 {
			e.gw.metrics.begin()
			e.gw.metrics.selectUpstream("users")
			e.gw.metrics.finish(&observation{route: "/api/users", upstream: "users"}, "2xx", time.Millisecond)
		}
	}()
	for range 100 {
		s := e.gw.dashboardSnapshot()
		if len(s.Members) != 1 || !s.Members[0].Healthy || s.Circuits["users"] != breakerClosed {
			t.Errorf("unexpected states: %+v", s)
		}
		for _, r := range s.Routes {
			if r.Buckets[0] != r.Count || r.Outcomes["2xx"] != r.Count {
				t.Errorf("inconsistent snapshot: %+v", r)
			}
		}
	}
	wg.Wait()
	s := e.gw.dashboardSnapshot()
	if s.Active != 0 || s.Upstreams[0].Count != 100 || s.Upstreams[0].Active != 0 {
		t.Fatalf("final snapshot: %+v", s)
	}
}
