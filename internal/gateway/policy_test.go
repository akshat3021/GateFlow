package gateway

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/akshat3021/GateFlow/internal/config"
)

func TestLimiterRefillAndCapacity(t *testing.T) {
	l := newLimiter(config.RateLimit{RequestsPerSecond: 2, Burst: 2, MaxClients: 1})
	now := time.Unix(100, 0)
	l.clock = func() time.Time { return now }
	check := func(id string, want bool, retry time.Duration) {
		t.Helper()
		ok, got := l.allow(id)
		if ok != want || got != retry {
			t.Fatalf("allow(%s) = %v, %s; want %v, %s", id, ok, got, want, retry)
		}
	}
	check("a", true, 0)
	check("a", true, 0)
	check("a", false, 500*time.Millisecond)
	check("b", false, time.Second)
	now = now.Add(500 * time.Millisecond)
	check("a", true, 0)
	check("b", false, time.Second)
	now = now.Add(time.Second)
	check("b", true, 0)
	if len(l.buckets) != 1 || l.buckets["a"] != nil {
		t.Fatal("fully refilled bucket was not evicted")
	}
	now = now.Add(100 * 365 * 24 * time.Hour)
	check("b", true, 0)
	check("b", true, 0)
	check("b", false, 500*time.Millisecond)
}

func TestLimiterConcurrentBurst(t *testing.T) {
	l := newLimiter(config.RateLimit{RequestsPerSecond: 1, Burst: 7, MaxClients: 1})
	l.clock = func() time.Time { return time.Unix(100, 0) }
	var wg sync.WaitGroup
	var admitted atomic.Int32
	for range 100 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if ok, _ := l.allow("same"); ok {
				admitted.Add(1)
			}
		}()
	}
	wg.Wait()
	if admitted.Load() != 7 {
		t.Fatalf("admitted %d, want 7", admitted.Load())
	}
}

func policyRequest(t *testing.T, e *env, path string, values ...string) (int, http.Header) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, e.url(path), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range values {
		req.Header.Add("X-API-Key", value)
	}
	resp, err := client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if _, err := io.Copy(io.Discard, resp.Body); err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, resp.Header
}

func TestRouteAuthAndQuota(t *testing.T) {
	const a = "test-key-A-123456789"
	const b = "test-key-B-123456789"
	t.Setenv("TEST_GATEFLOW_A", a)
	t.Setenv("TEST_GATEFLOW_B", b)
	s := newStub(t, "a", nil)
	r := rt("/secure", "a", true)
	r.APIKeyEnvs = []string{"TEST_GATEFLOW_A", "TEST_GATEFLOW_B"}
	r.RateLimit = &config.RateLimit{RequestsPerSecond: 1, Burst: 1, MaxClients: 2}
	e := start(t, baseCfg(map[string]string{"a": s.URL}, r, rt("/plain", "a", true)))
	p := e.gw.match([]string{"secure"}).policy
	// Install the test clock before any policy requests.
	p.limiter.mu.Lock()
	p.limiter.clock = func() time.Time { return time.Unix(100, 0) }
	p.limiter.mu.Unlock()
	for _, values := range [][]string{nil, {"incorrect-key-123456"}, {a, a}, {a + "," + b}} {
		code, h := policyRequest(t, e, "/secure/42", values...)
		if code != 401 || h.Get("WWW-Authenticate") != "ApiKey" || s.hits() != 0 {
			t.Fatalf("rejected request: %d, %v; hits %d", code, h, s.hits())
		}
	}
	code, _ := policyRequest(t, e, "/secure/42", a)
	if code != 200 || s.last().Header.Get("X-API-Key") != "" {
		t.Fatal("key not consumed or authenticated request not forwarded")
	}
	code, h := policyRequest(t, e, "/secure/42", a)
	if code != 429 || h.Get("Retry-After") != "1" || s.hits() != 1 {
		t.Fatal("rate limit did not reject before proxying")
	}
	code, _ = policyRequest(t, e, "/secure/42", b)
	if code != 200 || s.hits() != 2 {
		t.Fatal("second identity did not have its own quota")
	}
	code, _ = policyRequest(t, e, "/plain/42")
	if code != 200 {
		t.Fatal("unconfigured route should remain public")
	}
	code, _, _ = get(t, e.url("/healthz"))
	if code != 200 || strings.Contains(e.logs.String(), a) || strings.Contains(e.logs.String(), b) {
		t.Fatal("health or log confidentiality failure")
	}
}

func TestAuthHeaderAliasAndMissingEnv(t *testing.T) {
	t.Setenv("TEST_GATEFLOW_KEY", "")
	r := rt("/secure", "a", true)
	r.APIKeyEnvs = []string{"TEST_GATEFLOW_KEY"}
	if _, err := newRoutePolicy(r); err == nil {
		t.Fatal("missing key accepted")
	}
	t.Setenv("TEST_GATEFLOW_KEY", "test-key-1234567890")
	p, err := newRoutePolicy(r)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/secure", nil)
	req.Header.Set("X-API-Key", "test-key-1234567890")
	req.Header.Set("X_API_Key", "test-key-1234567890")
	if _, ok := p.authenticate(req); ok || len(req.Header) != 0 {
		t.Fatal("ambiguous credential header was accepted or retained")
	}
}

func TestIPQuotaIgnoresForwardedHeader(t *testing.T) {
	p := &routePolicy{limiter: newLimiter(config.RateLimit{RequestsPerSecond: 1, Burst: 1, MaxClients: 8})}
	p.limiter.clock = func() time.Time { return time.Unix(100, 0) }
	for i, addr := range []string{"192.0.2.1:1000", "[::ffff:192.0.2.1]:2000", "192.0.2.2:3000"} {
		r := httptest.NewRequest(http.MethodGet, "/api", nil)
		r.RemoteAddr = addr
		r.Header.Set("X-Forwarded-For", "198.51.100."+string(rune('1'+i)))
		w := httptest.NewRecorder()
		if ok := p.admit(w, r); ok != (i != 1) {
			t.Fatalf("request %d admission = %v", i, ok)
		}
	}
}

func TestPoolPoliciesBeforeSelection(t *testing.T) {
	const key = "test-pool-key-123456"
	t.Setenv("TEST_GATEFLOW_POOL_KEY", key)
	cfg := poolCfg("http://localhost:9001", "http://localhost:9002", config.RoundRobin)
	cfg.Routes[0].APIKeyEnvs = []string{"TEST_GATEFLOW_POOL_KEY"}
	cfg.Routes[0].RateLimit = &config.RateLimit{RequestsPerSecond: 1, Burst: 1, MaxClients: 1}
	e := start(t, cfg)
	p := e.gw.match([]string{"api"}).policy
	p.limiter.mu.Lock()
	p.limiter.clock = func() time.Time { return time.Unix(100, 0) }
	p.limiter.mu.Unlock()
	for _, tc := range []struct {
		values []string
		status int
	}{
		{nil, 401},
		{[]string{key}, 503},
		{[]string{key}, 429},
	} {
		code, _ := policyRequest(t, e, "/api/42", tc.values...)
		if code != tc.status {
			t.Fatalf("status = %d; want %d", code, tc.status)
		}
	}
}
