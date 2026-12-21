package gateway

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/akshat3021/GateFlow/internal/config"
)

func testPool(algorithm string) *pool {
	return &pool{algorithm: algorithm, members: []member{{healthy: true}, {healthy: true}}}
}

func TestPoolSelection(t *testing.T) {
	p := testPool(config.RoundRobin)
	for _, want := range []int{0, 1, 0, 1} {
		i, release, _, ok := p.acquire()
		if !ok || i != want {
			t.Fatalf("selection = %d, %v; want %d", i, ok, want)
		}
		release()
		release() // idempotent
	}
	p.setHealth(0, false)
	i, release, _, ok := p.acquire()
	if !ok || i != 1 {
		t.Fatalf("unhealthy member selected: %d, %v", i, ok)
	}
	release()
	p.setHealth(1, false)
	if _, _, _, ok := p.acquire(); ok {
		t.Fatal("all members unhealthy")
	}
	p.setHealth(0, true)
	i, release, _, ok = p.acquire()
	if !ok || i != 0 {
		t.Fatal("recovered member not selected")
	}
	release()
	if p.members[0].active != 0 || p.members[1].active != 0 {
		t.Fatal("reservation leaked")
	}

	p = testPool(config.LeastConnections)
	_, a, _, _ := p.acquire()
	_, b, _, _ := p.acquire()
	a()
	i, c, _, ok := p.acquire()
	if !ok || i != 0 {
		t.Fatal("least connections ignored active requests")
	}
	c()
	b()
}

func TestConcurrentLeastConnections(t *testing.T) {
	p := testPool(config.LeastConnections)
	const n = 100
	var wg sync.WaitGroup
	acquired := make(chan func(), n)
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, release, _, ok := p.acquire()
			if !ok {
				t.Error("healthy pool returned no member")
				return
			}
			acquired <- release
		}()
	}
	wg.Wait()
	close(acquired)
	if p.members[0].active != n/2 || p.members[1].active != n/2 {
		t.Fatalf("unbalanced reservations: %+v", p.members)
	}
	for release := range acquired {
		wg.Add(1)
		go func() {
			defer wg.Done()
			release()
			release()
		}()
	}
	wg.Wait()
	if p.members[0].active != 0 || p.members[1].active != 0 {
		t.Fatal("reservation leaked")
	}
}

func waitHealth(t *testing.T, p *pool, a, b bool) {
	t.Helper()
	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		p.mu.Lock()
		matches := p.members[0].healthy == a && p.members[1].healthy == b
		p.mu.Unlock()
		if matches {
			return
		}
		select {
		case <-deadline.C:
			t.Fatalf("health did not become %v, %v", a, b)
		case <-tick.C:
		}
	}
}

func poolCfg(a, b, algorithm string) config.Config {
	cfg := baseCfg(map[string]string{"a": a, "b": b},
		config.Route{PathPrefix: "/api", UpstreamPool: "p", StripPrefix: true},
		config.Route{PathPrefix: "/other", UpstreamPool: "p", StripPrefix: true})
	cfg.UpstreamPools = []config.UpstreamPool{{Name: "p", Algorithm: algorithm, Upstreams: []string{"a", "b"}}}
	cfg.HealthCheck.Interval.Duration = 500 * time.Millisecond
	cfg.HealthCheck.Timeout.Duration = 500 * time.Millisecond
	return cfg
}

func TestPoolHTTPHealthAndRecovery(t *testing.T) {
	var aStatus, bStatus atomic.Int32
	aStatus.Store(200)
	bStatus.Store(200)
	var hits atomic.Int32
	backend := func(name string, status *atomic.Int32) *httptest.Server {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/healthz" {
				w.WriteHeader(int(status.Load()))
				return
			}
			hits.Add(1)
			fmt.Fprint(w, name+" "+r.URL.RequestURI())
		}))
		t.Cleanup(s.Close)
		return s
	}
	a, b := backend("a", &aStatus), backend("b", &bStatus)
	e := start(t, poolCfg(a.URL, b.URL, config.RoundRobin))
	code, _, _ := get(t, e.url("/api/42"))
	if code != 503 || hits.Load() != 0 {
		t.Fatal("unprobed pool must fail closed without contacting a backend")
	}
	e.gw.StartHealthChecks(context.Background())
	p := e.gw.pools[0]
	waitHealth(t, p, true, true)
	for _, tc := range []struct{ path, want string }{
		{"/api/42?q=1", "a /42?q=1"}, {"/other/7", "b /7"},
		{"/api/42", "a /42"}, {"/api/42", "b /42"},
	} {
		code, body, _ := get(t, e.url(tc.path))
		if code != 200 || body != tc.want {
			t.Fatalf("got %d %q, want 200 %q", code, body, tc.want)
		}
	}
	aStatus.Store(503)
	waitHealth(t, p, false, true)
	for range 3 {
		code, body, _ := get(t, e.url("/api/42"))
		if code != 200 || body != "b /42" {
			t.Fatalf("unhealthy backend selected: %d %q", code, body)
		}
	}
	bStatus.Store(302)
	waitHealth(t, p, false, false)
	before := hits.Load()
	code, _, _ = get(t, e.url("/api/42"))
	if code != 503 || hits.Load() != before {
		t.Fatal("all-unhealthy request was forwarded")
	}
	code, _, _ = get(t, e.url("/healthz"))
	if code != 200 {
		t.Fatal("liveness depends on upstream health")
	}
	aStatus.Store(204)
	waitHealth(t, p, true, false)
	code, body, _ := get(t, e.url("/api/42"))
	if code != 200 || body != "a /42" {
		t.Fatalf("recovery failed: %d %q", code, body)
	}
}

func TestHealthWorkersCancelAndJoin(t *testing.T) {
	entered := make(chan struct{}, 2)
	canceled := make(chan struct{}, 2)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case entered <- struct{}{}:
		case <-r.Context().Done():
			return
		}
		<-r.Context().Done()
		select {
		case canceled <- struct{}{}:
		default:
		}
	}))
	t.Cleanup(s.Close)
	cfg := poolCfg(s.URL, s.URL, config.RoundRobin)
	cfg.HealthCheck.Interval.Duration = 10 * time.Second
	cfg.HealthCheck.Timeout.Duration = 10 * time.Second
	g, err := New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(g.Close)
	g.StartHealthChecks(context.Background())
	g.StartHealthChecks(context.Background())
	for range 2 {
		select {
		case <-entered:
		case <-time.After(wait):
			t.Fatal("probe did not start")
		}
	}
	done := make(chan struct{})
	go func() {
		g.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(wait):
		t.Fatal("Close did not join canceled probes")
	}
	for range 2 {
		select {
		case <-canceled:
		case <-time.After(wait):
			t.Fatal("probe context was not canceled")
		}
	}
	g.StartHealthChecks(context.Background())
}

func TestLeastConnectionsHTTPReleaseAndNoFailover(t *testing.T) {
	entered := make(chan struct{})
	a := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/hold" {
			close(entered)
			<-r.Context().Done()
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(a.Close)
	var bHits atomic.Int32
	b := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bHits.Add(1)
		fmt.Fprint(w, "b")
	}))
	t.Cleanup(b.Close)
	e := start(t, poolCfg(a.URL, b.URL, config.LeastConnections))
	p := e.gw.pools[0]
	// Control health directly so this test exercises only the request path.
	p.setHealth(0, true)
	p.setHealth(1, true)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)

		defer func() {
			if v := recover(); v != nil && v != http.ErrAbortHandler {
				panic(v)
			}
		}()

		e.gw.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/hold", nil).WithContext(ctx))
	}()
	select {
	case <-entered:
	case <-time.After(wait):
		t.Fatal("first request did not reach a")
	}
	for range 3 {
		code, body, _ := get(t, e.url("/other/42"))
		if code != 200 || body != "b" {
			t.Fatalf("least connections selected busy member: %d %q", code, body)
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(wait):
		t.Fatal("canceled request did not release")
	}
	p.mu.Lock()
	active := p.members[0].active + p.members[1].active
	p.mu.Unlock()
	if active != 0 {
		t.Fatal("reservation leaked after client cancellation")
	}
	before := bHits.Load()
	code, _, _ := get(t, e.url("/api/fail"))
	if code != 500 || bHits.Load() != before {
		t.Fatal("gateway did not return the selected upstream's failure unchanged")
	}
}

func TestPoolProbeDoesNotFollowRedirect(t *testing.T) {
	var hits atomic.Int32
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(200)
	}))
	t.Cleanup(sink.Close)
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, sink.URL, http.StatusFound)
	}))
	t.Cleanup(redirect.Close)
	g, err := New(poolCfg(redirect.URL, sink.URL, config.RoundRobin), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(g.Close)
	if g.probe(context.Background(), redirect.URL) || hits.Load() != 0 {
		t.Fatal("redirect was accepted or followed")
	}
}

type panicTransport struct{}

func (panicTransport) RoundTrip(*http.Request) (*http.Response, error) {
	panic("test proxy panic")
}

func TestPoolReleasesAfterPanic(t *testing.T) {
	g, err := New(poolCfg("http://localhost:9001", "http://localhost:9002", config.RoundRobin), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(g.Close)
	p := g.pools[0]
	p.setHealth(0, true)
	rt := g.match([]string{"api"})
	rt.members[0].proxy.Transport = panicTransport{}
	func() {
		defer func() {
			if recover() != "test proxy panic" {
				t.Error("expected injected transport panic")
			}
		}()
		g.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/42", nil))
	}()
	if p.members[0].active != 0 {
		t.Fatal("reservation leaked after panic")
	}
}
