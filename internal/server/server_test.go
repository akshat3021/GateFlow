package server

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/akshat3021/GateFlow/internal/config"
)

const testWait = 5 * time.Second

// ok is a stand-in handler; routing and health are tested in package gateway.
var ok = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") })

func discardLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func testConfig(shutdown time.Duration) config.Server {
	c := config.Default().Server
	c.ShutdownTimeout = config.Duration{Duration: shutdown}
	return c
}

func noKeepAliveClient() *http.Client {
	return &http.Client{Timeout: testWait, Transport: &http.Transport{DisableKeepAlives: true}}
}

// running is a Server serving on an ephemeral loopback port.
type running struct {
	addr   string
	cancel context.CancelFunc
	done   chan struct{}
	err    error // valid after done is closed
}

func start(t *testing.T, s *Server) *running {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	r := &running{addr: ln.Addr().String(), cancel: cancel, done: make(chan struct{})}
	go func() {
		r.err = s.Serve(ctx, ln)
		close(r.done)
	}()
	t.Cleanup(func() { cancel(); r.wait(t) })
	return r
}

func (r *running) wait(t *testing.T) error {
	t.Helper()
	select {
	case <-r.done:
		return r.err
	case <-time.After(testWait):
		t.Fatal("Serve did not return in time")
		return nil
	}
}

func (r *running) url(path string) string { return "http://" + r.addr + path }

// waitRefused polls until the listener stops accepting, which proves shutdown began.
func waitRefused(t *testing.T, addr string) {
	t.Helper()
	deadline := time.Now().Add(testWait)
	for time.Now().Before(deadline) {
		c, err := net.DialTimeout("tcp", addr, time.Second)
		if err != nil {
			return
		}
		_ = c.Close()
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("listener still accepting connections after shutdown began")
}

func TestServerTimeoutsComeFromConfig(t *testing.T) {
	cfg := config.Server{
		ListenAddr:        "127.0.0.1:1",
		ReadHeaderTimeout: config.Duration{Duration: 1 * time.Second},
		ReadTimeout:       config.Duration{Duration: 2 * time.Second},
		WriteTimeout:      config.Duration{Duration: 3 * time.Second},
		IdleTimeout:       config.Duration{Duration: 4 * time.Second},
		ShutdownTimeout:   config.Duration{Duration: 5 * time.Second},
		MaxHeaderBytes:    4096,
	}
	s := New(cfg, ok, discardLogger())
	if s.srv.MaxHeaderBytes != cfg.MaxHeaderBytes {
		t.Errorf("MaxHeaderBytes = %d, want %d", s.srv.MaxHeaderBytes, cfg.MaxHeaderBytes)
	}
	got := [5]time.Duration{s.srv.ReadHeaderTimeout, s.srv.ReadTimeout, s.srv.WriteTimeout, s.srv.IdleTimeout, s.shutdownTimeout}
	want := [5]time.Duration{1 * time.Second, 2 * time.Second, 3 * time.Second, 4 * time.Second, 5 * time.Second}
	if got != want {
		t.Errorf("timeouts = %v, want %v", got, want)
	}
}

// An oversized header block is refused by net/http itself with 431, before any
// handler (and therefore before any upstream) runs.
func TestMaxHeaderBytesEnforced(t *testing.T) {
	cfg := testConfig(testWait)
	cfg.MaxHeaderBytes = 1024
	reached := make(chan struct{}, 1)
	s := New(cfg, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached <- struct{}{} }), discardLogger())
	r := start(t, s)

	req, _ := http.NewRequest(http.MethodGet, r.url("/"), nil)
	req.Header.Set("X-Big", strings.Repeat("a", 16<<10))
	resp, err := noKeepAliveClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusRequestHeaderFieldsTooLarge {
		t.Errorf("status = %d, want 431", resp.StatusCode)
	}
	select {
	case <-reached:
		t.Error("handler ran for an oversized header block")
	default:
	}
}

func TestServeAndGracefulShutdown(t *testing.T) {
	var logs bytes.Buffer
	s := New(testConfig(testWait), ok, slog.New(slog.NewJSONHandler(&logs, nil)))
	r := start(t, s)

	resp, err := noKeepAliveClient().Get(r.url("/"))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}

	r.cancel()
	if err := r.wait(t); err != nil {
		t.Fatalf("Serve = %v, want nil after graceful shutdown", err)
	}
	if c, err := net.DialTimeout("tcp", r.addr, time.Second); err == nil {
		_ = c.Close()
		t.Error("listener still accepting after Serve returned")
	}
	// Serve has returned, so reading the buffer is race-free.
	for _, msg := range []string{`"msg":"server listening"`, `"msg":"shutdown started"`, `"msg":"shutdown complete"`} {
		if !strings.Contains(logs.String(), msg) {
			t.Errorf("logs missing %s:\n%s", msg, logs.String())
		}
	}
}

// blockingHandler signals when a request arrives and holds it until release is closed.
func blockingHandler(entered chan<- struct{}, release <-chan struct{}) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release
		_, _ = io.WriteString(w, "done")
	})
}

type result struct {
	status int
	body   string
	err    error
}

func asyncGet(url string) <-chan result {
	ch := make(chan result, 1)
	go func() {
		resp, err := noKeepAliveClient().Get(url)
		if err != nil {
			ch <- result{err: err}
			return
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		ch <- result{status: resp.StatusCode, body: string(b), err: err}
	}()
	return ch
}

func TestShutdownLetsInFlightRequestFinish(t *testing.T) {
	entered, release := make(chan struct{}, 1), make(chan struct{})
	s := New(testConfig(testWait), ok, discardLogger())
	s.srv.Handler = blockingHandler(entered, release)
	r := start(t, s)

	res := asyncGet(r.url("/"))
	select {
	case <-entered:
	case <-time.After(testWait):
		t.Fatal("request never reached the handler")
	}

	r.cancel()
	waitRefused(t, r.addr) // shutdown has begun while the request is still blocked
	close(release)

	select {
	case got := <-res:
		if got.err != nil || got.status != http.StatusOK || got.body != "done" {
			t.Errorf("in-flight request = %+v, want 200 \"done\"", got)
		}
	case <-time.After(testWait):
		t.Fatal("in-flight request never completed")
	}
	if err := r.wait(t); err != nil {
		t.Errorf("Serve = %v, want nil", err)
	}
}

func TestShutdownTimeoutForcesClose(t *testing.T) {
	entered, release, exited := make(chan struct{}, 1), make(chan struct{}), make(chan struct{})
	stop := sync.OnceFunc(func() { close(release) })
	defer stop()
	blocked := blockingHandler(entered, release) // ignores its request context on purpose
	s := New(testConfig(100*time.Millisecond), ok, discardLogger())
	s.srv.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(exited)
		blocked.ServeHTTP(w, r)
	})
	r := start(t, s)

	res := asyncGet(r.url("/"))
	select {
	case <-entered:
	case <-time.After(testWait):
		t.Fatal("request never reached the handler")
	}

	r.cancel()
	err := r.wait(t)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Serve = %v, want context.DeadlineExceeded", err)
	}
	select {
	case got := <-res:
		if got.err == nil {
			t.Errorf("stuck request completed normally (%+v); connection should have been closed", got)
		}
	case <-time.After(testWait):
		t.Fatal("stuck request was not terminated by the forced close")
	}

	// Forced closure ends the connection, not the handler goroutine: net/http does
	// not join handlers, and this one never looks at its context. It is still
	// running although Serve has returned.
	select {
	case <-exited:
		t.Error("handler exited on its own; expected it to outlive Serve")
	default:
	}
	stop()
	select {
	case <-exited:
	case <-time.After(testWait):
		t.Fatal("handler did not exit after release")
	}
}

// Forced closure cancels the request context, so a handler that honours it stops.
func TestForcedCloseCancelsRequestContext(t *testing.T) {
	entered, cancelled := make(chan struct{}, 1), make(chan struct{})
	s := New(testConfig(100*time.Millisecond), ok, discardLogger())
	s.srv.Handler = http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		entered <- struct{}{}
		<-r.Context().Done()
		close(cancelled)
	})
	r := start(t, s)

	_ = asyncGet(r.url("/"))
	select {
	case <-entered:
	case <-time.After(testWait):
		t.Fatal("request never reached the handler")
	}

	r.cancel()
	if err := r.wait(t); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Serve = %v, want context.DeadlineExceeded", err)
	}
	select {
	case <-cancelled:
	case <-time.After(testWait):
		t.Fatal("request context was not cancelled by the forced close")
	}
}

// A genuine listener failure that is already pending when shutdown runs (the
// race between cancellation and failure) must not be reported as a clean stop.
func TestShutdownReportsPendingListenerFailure(t *testing.T) {
	boom := errors.New("listener broke")
	serveErr := make(chan error, 1)
	serveErr <- boom

	err := New(testConfig(time.Second), ok, discardLogger()).shutdown(context.Background(), serveErr)
	if !errors.Is(err, boom) {
		t.Errorf("shutdown = %v, want it to wrap %v", err, boom)
	}
}

func TestShutdownTreatsErrServerClosedAsClean(t *testing.T) {
	serveErr := make(chan error, 1)
	serveErr <- http.ErrServerClosed

	if err := New(testConfig(time.Second), ok, discardLogger()).shutdown(context.Background(), serveErr); err != nil {
		t.Errorf("shutdown = %v, want nil", err)
	}
}

type failingListener struct{ err error }

func (l failingListener) Accept() (net.Conn, error) { return nil, l.err }
func (failingListener) Close() error                { return nil }
func (failingListener) Addr() net.Addr              { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)} }

func TestServePropagatesListenerFailure(t *testing.T) {
	boom := errors.New("accept exploded")
	s := New(testConfig(time.Second), ok, discardLogger())

	errc := make(chan error, 1)
	go func() { errc <- s.Serve(context.Background(), failingListener{boom}) }()

	select {
	case err := <-errc:
		if !errors.Is(err, boom) {
			t.Errorf("Serve = %v, want it to wrap %v", err, boom)
		}
	case <-time.After(testWait):
		t.Fatal("Serve did not return after the listener failed")
	}
}

func TestServeWithClosedListener(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_ = ln.Close()

	s := New(testConfig(time.Second), ok, discardLogger())
	errc := make(chan error, 1)
	go func() { errc <- s.Serve(context.Background(), ln) }()
	select {
	case err := <-errc:
		if err == nil {
			t.Error("Serve on a closed listener returned nil")
		}
	case <-time.After(testWait):
		t.Fatal("Serve did not return")
	}
}
