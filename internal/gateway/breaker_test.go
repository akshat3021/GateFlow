package gateway

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/akshat3021/GateFlow/internal/config"
)

func breakerConfig(threshold int) *config.CircuitBreaker {
	return &config.CircuitBreaker{
		FailureThreshold: threshold,
		OpenTimeout:      config.Duration{Duration: time.Minute},
	}
}

func breakerClock(b *breaker) func(time.Duration) {
	now := time.Unix(100, 0)
	b.mu.Lock()
	b.clock = func() time.Time { return now }
	b.mu.Unlock()
	return func(d time.Duration) {
		b.mu.Lock()
		now = now.Add(d)
		b.mu.Unlock()
	}
}

func takeAttempt(t *testing.T, b *breaker) *breakerAttempt {
	t.Helper()
	a, ok := b.acquire()
	if !ok || a == nil {
		t.Fatal("expected an admitted attempt")
	}
	return a
}

func finishAttempt(a *breakerAttempt, result attemptResult) {
	a.result = result
	a.finish()
}

func expectBlocked(t *testing.T, b *breaker) {
	t.Helper()
	if _, ok := b.acquire(); ok {
		t.Fatal("expected blocked attempt")
	}
}

func TestBreakerTransitionsAndStaleCompletions(t *testing.T) {
	b := newBreaker("a", *breakerConfig(2), nil)
	advance := breakerClock(b)
	finishAttempt(takeAttempt(t, b), attemptFailure)
	finishAttempt(takeAttempt(t, b), attemptSuccess)
	finishAttempt(takeAttempt(t, b), attemptFailure)
	finishAttempt(takeAttempt(t, b), attemptNeutral)
	stale := takeAttempt(t, b)
	finishAttempt(takeAttempt(t, b), attemptFailure)
	expectBlocked(t, b)
	advance(time.Minute - time.Nanosecond)
	expectBlocked(t, b)
	advance(time.Nanosecond)
	trial := takeAttempt(t, b)
	expectBlocked(t, b)
	finishAttempt(stale, attemptSuccess)
	expectBlocked(t, b)
	finishAttempt(trial, attemptFailure)
	expectBlocked(t, b)
	advance(time.Minute)
	finishAttempt(takeAttempt(t, b), attemptNeutral)
	expectBlocked(t, b)
	advance(time.Minute)
	finishAttempt(takeAttempt(t, b), attemptSuccess)
	finishAttempt(takeAttempt(t, b), attemptSuccess)
	if b.state != breakerClosed || b.failures != 0 {
		t.Fatal("breaker did not recover")
	}
}

func TestBreakerAdmitsExactlyOneConcurrentTrial(t *testing.T) {
	b := newBreaker("a", *breakerConfig(1), nil)
	advance := breakerClock(b)
	finishAttempt(takeAttempt(t, b), attemptFailure)
	advance(time.Minute)
	var wg sync.WaitGroup
	trials := make(chan *breakerAttempt, 64)
	for range 64 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if a, ok := b.acquire(); ok {
				trials <- a
			}
		}()
	}
	wg.Wait()
	close(trials)
	if len(trials) != 1 {
		t.Fatalf("admitted %d trials; want 1", len(trials))
	}
	finishAttempt(<-trials, attemptSuccess)
	finishAttempt(takeAttempt(t, b), attemptSuccess)
}

func TestBreakerHTTPFixedRouteSharedState(t *testing.T) {
	s := newStub(t, "a", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/fail" {
			w.WriteHeader(500)
			return
		}
		if r.URL.Path == "/missing" {
			w.WriteHeader(404)
			return
		}
		w.WriteHeader(200)
	})
	cfg := baseCfg(map[string]string{"a": s.URL}, rt("/api", "a", true), rt("/other", "a", true))
	cfg.Upstreams[0].CircuitBreaker = breakerConfig(2)
	e := start(t, cfg)
	b := e.gw.match([]string{"api"}).breaker
	advance := breakerClock(b)
	check := func(path string, want int) {
		t.Helper()
		code, _, _ := get(t, e.url(path))
		if code != want {
			t.Fatalf("%s = %d, want %d", path, code, want)
		}
	}
	check("/api/fail", 500)
	check("/other/missing", 404) // a non-5xx resets the consecutive failure count
	check("/api/fail", 500)
	check("/other/fail", 500)
	check("/api/42", 503)
	check("/other/42", 503)
	if s.hits() != 4 {
		t.Fatalf("blocked requests reached upstream: %d hits", s.hits())
	}
	advance(time.Minute)
	check("/other/fail", 500)
	check("/api/42", 503)
	advance(time.Minute)
	check("/api/42", 200)
	check("/other/42", 200)
}

func TestBreakerPoolSkipsOpenMemberWithoutReplay(t *testing.T) {
	a := newStub(t, "a", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/fail" {
			w.WriteHeader(500)
			return
		}
		w.WriteHeader(200)
	})
	b := newStub(t, "b", nil)
	for _, algorithm := range []string{config.RoundRobin, config.LeastConnections} {
		t.Run(algorithm, func(t *testing.T) {
			cfg := poolCfg(a.URL, b.URL, algorithm)
			cfg.Routes = append(cfg.Routes, rt("/fixed", "a", true))
			for i := range cfg.Upstreams {
				if cfg.Upstreams[i].Name == "a" {
					cfg.Upstreams[i].CircuitBreaker = breakerConfig(1)
				}
			}
			e := start(t, cfg)
			p := e.gw.pools[0]
			p.setHealth(0, true)
			p.setHealth(1, true)
			br := p.members[0].breaker
			advance := breakerClock(br)
			aBefore, bBefore := a.hits(), b.hits()
			code, _, _ := get(t, e.url("/api/fail"))
			if code != 500 || a.hits() != aBefore+1 || b.hits() != bBefore {
				t.Fatal("failed request was not returned unchanged or was replayed")
			}
			for range 3 {
				code, _, _ := get(t, e.url("/other/42"))
				if code != 200 {
					t.Fatalf("healthy alternative returned %d", code)
				}
			}
			if a.hits() != aBefore+1 || b.hits() != bBefore+3 {
				t.Fatal("open member was not skipped")
			}
			code, _, _ = get(t, e.url("/fixed/42"))
			if code != 503 {
				t.Fatal("fixed route did not share breaker")
			}
			p.setHealth(1, false)
			code, _, _ = get(t, e.url("/api/42"))
			if code != 503 {
				t.Fatal("pool admitted an ineligible member")
			}
			advance(time.Minute)
			code, _, _ = get(t, e.url("/api/42"))
			if code != 200 || a.hits() != aBefore+2 {
				t.Fatal("eligible recovery request was not routed")
			}
			code, _, _ = get(t, e.url("/fixed/42"))
			if code != 200 {
				t.Fatal("shared breaker did not close")
			}
		})
	}
}

func TestBreakerTransportFailureAndClientCancellation(t *testing.T) {
	entered := make(chan struct{})
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-r.Context().Done()
	}))
	t.Cleanup(s.Close)
	cfg := baseCfg(map[string]string{"a": s.URL}, rt("/api", "a", true))
	cfg.Upstreams[0].CircuitBreaker = breakerConfig(1)
	e := start(t, cfg)
	b := e.gw.match([]string{"api"}).breaker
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
		t.Fatal("upstream not entered")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(wait):
		t.Fatal("canceled handler did not stop")
	}
	if b.state != breakerClosed || b.failures != 0 {
		t.Fatal("client cancellation counted as upstream failure")
	}
	s.Close()
	code, _, _ := get(t, e.url("/api/42"))
	if code != 502 {
		t.Fatalf("transport failure returned %d", code)
	}
	code, _, _ = get(t, e.url("/api/42"))
	if code != 503 {
		t.Fatal("transport failure did not open breaker")
	}
}

func TestBreakerDeadlineFailure(t *testing.T) {
	s := newStub(t, "a", func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	})
	cfg := baseCfg(map[string]string{"a": s.URL}, rt("/api", "a", true))
	cfg.Upstreams[0].CircuitBreaker = breakerConfig(1)
	cfg.Proxy.RequestTimeout.Duration = 250 * time.Millisecond
	e := start(t, cfg)
	code, _, _ := get(t, e.url("/api/42"))
	if code != 504 {
		t.Fatalf("request deadline returned %d", code)
	}
	code, _, _ = get(t, e.url("/api/42"))
	if code != 503 || s.hits() != 1 {
		t.Fatal("deadline did not open breaker")
	}
}
