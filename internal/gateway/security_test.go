package gateway

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/akshat3021/GateFlow/internal/config"
)

func TestMetricsHostBoundary(t *testing.T) {
	up := newStub(t, "users", nil)
	cfg := baseCfg(map[string]string{"users": up.URL}, rt("/api", "users", true))
	cfg.Observability.Metrics = true
	e := start(t, cfg)
	c := client()
	for _, tc := range []struct {
		host string
		code int
	}{
		{e.addr, 200},
		{"[::1]:8080", 200},
		{"rebound.invalid:8080", 403},
		{"localhost:8080", 403},
		{"192.0.2.1:8080", 403},
	} {
		req, err := http.NewRequest("GET", e.url("/_gateflow/metrics"), nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = tc.host
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != tc.code || resp.Header.Get("Cache-Control") != "no-store" ||
			resp.Header.Get("X-Content-Type-Options") != "nosniff" ||
			resp.Header.Get("Access-Control-Allow-Origin") != "" ||
			strings.Contains(string(body), "gateflow_requests_total") != (tc.code == 200) {
			t.Fatalf("Host %q: status=%d headers=%v body=%q", tc.host, resp.StatusCode, resp.Header, body)
		}
	}
	if up.hits() != 0 || e.gw.dashboardSnapshot().Active != 0 {
		t.Fatal("metrics request reached an upstream or remained active")
	}
	for _, row := range e.gw.dashboardSnapshot().Routes {
		if row.Count != 0 {
			t.Fatal("metrics requests entered traffic accounting")
		}
	}
}

func TestPublicRouteStripsGatewayCredentials(t *testing.T) {
	up := newStub(t, "users", nil)
	e := start(t, baseCfg(map[string]string{"users": up.URL}, rt("/public", "users", true)))
	req, err := http.NewRequest("GET", e.url("/public/42"), nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-API-Key", "test-secret-marker")
	req.Header.Set("X_API_Key", "test-alias-marker")
	req.Header.Set("Authorization", "Bearer upstream-owned-test-token")
	resp, err := client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if _, err := io.Copy(io.Discard, resp.Body); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 || up.hits() != 1 {
		t.Fatalf("public request status=%d hits=%d", resp.StatusCode, up.hits())
	}
	h := up.last().Header
	if h.Get("X-API-Key") != "" || h.Get("X_API_Key") != "" ||
		h.Get("Authorization") != "Bearer upstream-owned-test-token" {
		t.Fatal("gateway key leaked or unrelated authorization header was lost")
	}
}

func TestConcurrentPolicyAccounting(t *testing.T) {
	const key = "test-concurrent-key-123456"
	t.Setenv("TEST_GATEFLOW_CONCURRENT_KEY", key)
	up := newStub(t, "users", nil)
	r := rt("/secure", "users", true)
	r.APIKeyEnvs = []string{"TEST_GATEFLOW_CONCURRENT_KEY"}
	r.RateLimit = &config.RateLimit{RequestsPerSecond: 1, Burst: 8, MaxClients: 1}
	cfg := baseCfg(map[string]string{"users": up.URL}, r)
	cfg.Observability = config.Observability{Metrics: true, AccessLog: true}
	e := start(t, cfg)
	l := e.gw.match([]string{"secure"}).policy.limiter
	l.mu.Lock()
	l.clock = func() time.Time { return time.Unix(100, 0) }
	l.mu.Unlock()

	const requests = 32
	begin := make(chan struct{})
	results := make(chan int, requests)
	for i := range requests {
		go func() {
			<-begin
			r := httptest.NewRequest("GET", "/secure/42", nil)
			if i%2 == 0 {
				r.Header.Set("X-API-Key", key)
			}
			w := httptest.NewRecorder()
			e.gw.ServeHTTP(w, r)
			results <- w.Code
		}()
	}
	close(begin)
	counts := make(map[int]int)
	for range requests {
		counts[<-results]++
	}
	if counts[200] != 8 || counts[401] != 16 || counts[429] != 8 || up.hits() != 8 {
		t.Fatalf("unexpected outcomes: %v hits=%d", counts, up.hits())
	}
	s := e.gw.dashboardSnapshot()
	if s.Active != 0 || len(s.Upstreams) != 1 || s.Upstreams[0].Count != 8 ||
		s.Upstreams[0].Active != 0 || s.Upstreams[0].Outcomes["2xx"] != 8 {
		t.Fatalf("unexpected upstream accounting: %+v", s)
	}
	found := false
	for _, row := range s.Routes {
		if row.Name == "/secure" {
			found = true
			if row.Count != requests || row.Outcomes["2xx"] != 8 || row.Outcomes["4xx"] != 24 {
				t.Fatalf("unexpected route accounting: %+v", row)
			}
		}
	}
	if !found {
		t.Fatal("secure route missing from snapshot")
	}
	if strings.Contains(e.logs.String(), key) {
		t.Fatal("API key leaked into access logs")
	}
}
