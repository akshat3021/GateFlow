package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"runtime"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/akshat3021/GateFlow/internal/config"
)

const perfBody = "gateflow-benchmark-response"

type perfSample struct {
	elapsed time.Duration
	status  int
	node    string
}

type perfResult struct {
	Attempts    int            `json:"attempts"`
	Successes   int            `json:"successes"`
	Errors      int            `json:"transport_or_body_errors"`
	Statuses    map[int]int    `json:"statuses"`
	Nodes       map[string]int `json:"successful_upstream_hits"`
	Seconds     float64        `json:"seconds"`
	AttemptsRPS float64        `json:"attempts_rps"`
	SuccessRPS  float64        `json:"success_rps"`
	P50MS       float64        `json:"p50_ms"`
	P95MS       float64        `json:"p95_ms"`
	P99MS       float64        `json:"p99_ms"`
}

func perfClient() *http.Client {
	return &http.Client{
		Timeout: 3 * time.Second,
		Transport: &http.Transport{
			MaxIdleConns: 64, MaxIdleConnsPerHost: 32, MaxConnsPerHost: 32,
			IdleConnTimeout: 30 * time.Second,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func perfRequest(ctx context.Context, c *http.Client, url string) perfSample {
	start := time.Now()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return perfSample{elapsed: time.Since(start)}
	}
	res, err := c.Do(req)
	if err != nil {
		return perfSample{elapsed: time.Since(start)}
	}
	n, err := io.Copy(io.Discard, io.LimitReader(res.Body, 1024))
	closeErr := res.Body.Close()
	s := perfSample{elapsed: time.Since(start)}
	if err != nil || closeErr != nil || (res.StatusCode == 200 && n != int64(len(perfBody))) || n == 1024 {
		return s
	}
	s.status, s.node = res.StatusCode, res.Header.Get("X-Bench-Node")
	return s
}

// Each worker owns disjoint sample indexes; no shared lock on the hot path.
func perfLoad(ctx context.Context, c *http.Client, url string, count, concurrency int) ([]perfSample, time.Duration) {
	samples := make([]perfSample, count)
	begin := make(chan struct{})
	var wg sync.WaitGroup
	for worker := range concurrency {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-begin
			for i := worker; i < count; i += concurrency {
				samples[i] = perfRequest(ctx, c, url)
			}
		}()
	}
	start := time.Now()
	close(begin)
	wg.Wait()
	return samples, time.Since(start)
}

func summarizePerf(samples []perfSample, elapsed time.Duration) perfResult {
	r := perfResult{Attempts: len(samples), Statuses: make(map[int]int), Nodes: make(map[string]int), Seconds: elapsed.Seconds()}
	latencies := make([]time.Duration, 0, len(samples))
	for _, s := range samples {
		if s.status == 0 {
			r.Errors++
			continue
		}
		r.Statuses[s.status]++
		if s.status == http.StatusOK {
			r.Successes++
			r.Nodes[s.node]++
			latencies = append(latencies, s.elapsed)
		}
	}
	if elapsed > 0 {
		r.AttemptsRPS = float64(r.Attempts) / r.Seconds
		r.SuccessRPS = float64(r.Successes) / r.Seconds
	}
	if len(latencies) > 0 {
		slices.Sort(latencies)
		// Nearest rank: ceil(p*n/100), converted to a zero-based index.
		percentile := func(p int) float64 {
			return float64(latencies[(p*len(latencies)+99)/100-1]) / float64(time.Millisecond)
		}
		r.P50MS, r.P95MS, r.P99MS = percentile(50), percentile(95), percentile(99)
	}
	return r
}

func perfUpstream(t testing.TB, name string) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.Header().Set("X-Bench-Node", name)
		_, _ = io.WriteString(w, perfBody)
	}))
	t.Cleanup(s.Close)
	return s
}

// All servers are ephemeral loopback HTTP servers in the same test process.
// A fresh gateway per cell prevents previous samples from changing quotas.
func perfEndpoint(t testing.TB, mode, redisAddr string) string {
	t.Helper()
	a := perfUpstream(t, "a")
	if mode == "direct" {
		return a.URL + "/42"
	}
	cfg := baseCfg(map[string]string{"a": a.URL}, rt("/api", "a", true))
	cfg.Proxy.MaxIdleConnsPerHost = 32
	if mode == "metrics" {
		cfg.Observability.Metrics = true
	}
	if mode == "memory" || mode == "redis" {
		cfg.Routes[0].RateLimit = &config.RateLimit{Backend: mode, RequestsPerSecond: 10000, Burst: 10000, MaxClients: 1}
	}
	if mode == "redis" {
		host, port, err := net.SplitHostPort(redisAddr)
		ip, ipErr := netip.ParseAddr(host)
		n, portErr := strconv.Atoi(port)
		if err != nil || ipErr != nil || !ip.IsLoopback() || portErr != nil || n < 1 || n > 65535 {
			t.Fatal("benchmark Redis address must be numeric loopback with a valid port")
		}
		cfg.Redis = &config.RedisConfig{
			Address: redisAddr, Namespace: fmt.Sprintf("perf-%d-%d", os.Getpid(), time.Now().UnixNano()),
			Timeout: config.Duration{Duration: 2 * time.Second},
		}
	}
	if mode == config.RoundRobin || mode == config.LeastConnections {
		b := perfUpstream(t, "b")
		cfg.Upstreams = append(cfg.Upstreams, config.Upstream{Name: "b", URL: b.URL})
		cfg.UpstreamPools = []config.UpstreamPool{{Name: "bench", Algorithm: mode, Upstreams: []string{"a", "b"}}}
		cfg.Routes[0].Upstream = ""
		cfg.Routes[0].UpstreamPool = "bench"
	}
	g, err := New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	s := httptest.NewServer(g)
	t.Cleanup(func() { s.Close(); g.Close() })
	if len(g.pools) > 0 {
		g.StartHealthChecks(context.Background())
		deadline := time.NewTimer(5 * time.Second)
		defer deadline.Stop()
		tick := time.NewTicker(10 * time.Millisecond)
		defer tick.Stop()
		for {
			p := g.pools[0]
			p.mu.Lock()
			healthy := p.members[0].healthy && p.members[1].healthy
			p.mu.Unlock()
			if healthy {
				break
			}
			select {
			case <-deadline.C:
				t.Fatal("benchmark pool did not become healthy")
			case <-tick.C:
			}
		}
	}
	return s.URL + "/api/42"
}

func warmPerf(t testing.TB, c *http.Client, url string, concurrency int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	samples, elapsed := perfLoad(ctx, c, url, 2*concurrency, concurrency)
	r := summarizePerf(samples, elapsed)
	if r.Successes != r.Attempts {
		t.Fatalf("warm-up failed: %+v", r)
	}
}

func TestPerformanceHarness(t *testing.T) {
	r := summarizePerf([]perfSample{
		{elapsed: 5 * time.Millisecond, status: 200, node: "a"},
		{elapsed: time.Millisecond, status: 200, node: "b"},
		{elapsed: 2 * time.Millisecond, status: 429},
		{elapsed: 3 * time.Millisecond},
	}, time.Second)
	if r.Attempts != 4 || r.Successes != 2 || r.Errors != 1 || r.Statuses[429] != 1 ||
		r.P50MS != 1 || r.P95MS != 5 || r.P99MS != 5 || r.SuccessRPS != 2 ||
		r.AttemptsRPS != 4 || r.Nodes["a"] != 1 || r.Nodes["b"] != 1 {
		t.Fatalf("wrong accounting: %+v", r)
	}
	c := perfClient()
	defer c.CloseIdleConnections()
	url := perfEndpoint(t, "proxy", "")
	warmPerf(t, c, url, 4)
	samples, elapsed := perfLoad(context.Background(), c, url, 20, 4)
	r = summarizePerf(samples, elapsed)
	if r.Successes != 20 || r.Nodes["a"] != 20 {
		t.Fatalf("unexpected traffic result: %+v", r)
	}
}

// Opt-in, bounded, closed-loop workload. No timing thresholds in normal CI.
func TestPerformanceMatrix(t *testing.T) {
	if os.Getenv("GATEFLOW_PERF") != "1" {
		t.Skip("set GATEFLOW_PERF=1 to run the performance matrix")
	}
	count := 800
	if raw := os.Getenv("GATEFLOW_PERF_REQUESTS"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 128 || n > 8000 {
			t.Fatal("GATEFLOW_PERF_REQUESTS must be 128..8000")
		}
		count = n
	}
	modes := []string{"direct", "proxy", "metrics", "memory", config.RoundRobin, config.LeastConnections}
	redisAddr := os.Getenv("GATEFLOW_TEST_REDIS_ADDR")
	if redisAddr != "" {
		modes = append(modes, "redis")
	}
	if mode := os.Getenv("GATEFLOW_PERF_MODE"); mode != "" {
		if !slices.Contains(modes, mode) {
			t.Fatal("unknown performance mode or Redis address missing")
		}
		modes = []string{mode}
	}
	t.Logf("PERF_ENV go=%s os=%s arch=%s cpu=%d gomaxprocs=%d requests=%d", runtime.Version(), runtime.GOOS, runtime.GOARCH, runtime.NumCPU(), runtime.GOMAXPROCS(0), count)
	for _, mode := range modes {
		for _, concurrency := range []int{1, 4, 16, 32} {
			t.Run(fmt.Sprintf("%s/c%d", mode, concurrency), func(t *testing.T) {
				url := perfEndpoint(t, mode, redisAddr)
				c := perfClient()
				defer c.CloseIdleConnections()
				warmPerf(t, c, url, concurrency)
				ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
				defer cancel()
				samples, elapsed := perfLoad(ctx, c, url, count, concurrency)
				r := summarizePerf(samples, elapsed)
				wire, err := json.Marshal(r)
				if err != nil {
					t.Fatal(err)
				}
				t.Logf("PERF %s c=%d %s", mode, concurrency, wire)
				if r.Successes != count || r.Nodes["a"]+r.Nodes["b"] != count {
					t.Fatal("unsuccessful or unaccounted requests; do not treat this cell as successful capacity")
				}
				if mode != config.RoundRobin && mode != config.LeastConnections && r.Nodes["a"] != count {
					t.Fatal("fixed route did not reach the configured upstream")
				}
				if mode == config.RoundRobin && absPerf(r.Nodes["a"]-r.Nodes["b"]) > 1 {
					t.Fatal("unexpected round-robin imbalance")
				}
				if mode == config.LeastConnections && (r.Nodes["a"] == 0 || r.Nodes["b"] == 0) {
					t.Fatal("least-connections did not exercise both healthy upstreams")
				}
			})
		}
	}
}

func absPerf(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// Includes client, gateway (where present) and upstream allocation costs.
func BenchmarkPerformanceHTTP(b *testing.B) {
	for _, mode := range []string{"direct", "proxy", "metrics"} {
		b.Run(mode, func(b *testing.B) {
			url := perfEndpoint(b, mode, "")
			c := perfClient()
			defer c.CloseIdleConnections()
			warmPerf(b, c, url, 1)
			b.ReportAllocs()
			for b.Loop() {
				s := perfRequest(context.Background(), c, url)
				if s.status != 200 || s.node != "a" {
					b.Fatalf("unexpected benchmark response: %+v", s)
				}
			}
		})
	}
}

// This is an additional fixed-target closed-loop run, capped by both time
// and total samples. The report contains the actual duration and any cap hit.
func TestPerformanceSustained(t *testing.T) {
	if os.Getenv("GATEFLOW_PERF_SUSTAINED") != "1" {
		t.Skip("set GATEFLOW_PERF_SUSTAINED=1 to run sustained local traffic")
	}
	const (
		concurrency = 16
		batch       = 512
		maxSamples  = 65536
	)
	url := perfEndpoint(t, "proxy", "")
	c := perfClient()
	defer c.CloseIdleConnections()
	warmPerf(t, c, url, concurrency)
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	samples := make([]perfSample, 0, maxSamples)
	start := time.Now()
	for len(samples) < maxSamples && time.Since(start) < 15*time.Second && ctx.Err() == nil {
		part, _ := perfLoad(ctx, c, url, batch, concurrency)
		samples = append(samples, part...)
	}
	r := summarizePerf(samples, time.Since(start))
	wire, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("PERF sustained c=%d sample_cap_reached=%t %s", concurrency, len(samples) == maxSamples, wire)
	if r.Successes != len(samples) || r.Successes == 0 || ctx.Err() != nil {
		t.Fatal("sustained run failed or exceeded its deadline")
	}
}
