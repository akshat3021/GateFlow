package gateway

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/akshat3021/GateFlow/internal/config"
)

func TestRedisDecisionParser(t *testing.T) {
	for _, tc := range []struct {
		wire    string
		allowed bool
		retry   time.Duration
		valid   bool
	}{
		{"*2\r\n:1\r\n:0\r\n", true, 0, true},
		{"*2\r\n:0\r\n:125\r\n", false, 125 * time.Millisecond, true},
		{"-ERR SECRET-MARKER\r\n", false, 0, false},
		{"*2\r\n:0\r\n:0\r\n", false, 0, false},
		{"*2\r\n:1\r\n:1\r\n", false, 0, false},
		{"*2\r\n:0\r\n:10000001\r\n", false, 0, false},
		{"*2\r\n:2\r\n:0\r\n", false, 0, false},
		{"*2\r\n:0\r\n:" + strings.Repeat("9", 300), false, 0, false},
	} {
		allowed, retry, err := readRedisDecision(bufio.NewReaderSize(strings.NewReader(tc.wire), 128))
		if (err == nil) != tc.valid || (tc.valid && (allowed != tc.allowed || retry != tc.retry)) {
			t.Errorf("wire %q: %v %v %v", tc.wire, allowed, retry, err)
		}
	}
}

func TestRedisCommandFraming(t *testing.T) {
	if got := redisCommand("EVAL", "a\r\nb", "0"); got != "*3\r\n$4\r\nEVAL\r\n$4\r\na\r\nb\r\n$1\r\n0\r\n" {
		t.Fatalf("bad framing: %q", got)
	}
}

func TestRedisProxyFailsClosed(t *testing.T) {
	// Controlled loopback peer sends a store error; the upstream must not run.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
		reader := bufio.NewReader(conn)
		// Read the complete RESP command, then simulate a bounded Redis error.
		header, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		var n int
		if _, err := fmt.Sscanf(header, "*%d", &n); err != nil || n != 8 {
			return
		}
		for range n {
			line, err := reader.ReadString('\n')
			if err != nil {
				return
			}
			var size int
			if _, err := fmt.Sscanf(line, "$%d", &size); err != nil || size < 0 || size > 65536 {
				return
			}
			if _, err := io.CopyN(io.Discard, reader, int64(size+2)); err != nil {
				return
			}
		}
		_, _ = io.WriteString(conn, "-ERR SECRET-MARKER\r\n")
	}()
	t.Cleanup(func() { _ = ln.Close(); <-done })
	up := newStub(t, "users", nil)
	cfg := baseCfg(map[string]string{"users": up.URL}, rt("/api", "users", true))
	cfg.Redis = &config.RedisConfig{Address: ln.Addr().String(), Namespace: "test", Timeout: config.Duration{Duration: time.Second}}
	cfg.Routes[0].RateLimit = &config.RateLimit{RequestsPerSecond: 1, Burst: 2, MaxClients: 8, Backend: "redis"}
	e := start(t, cfg)
	w := metricRequest(e.gw, "GET", "/api/42")
	if w.Code != 503 || w.Header().Get("Retry-After") != "1" || strings.Contains(w.Body.String(), "SECRET-MARKER") || up.hits() != 0 {
		t.Fatalf("wrong store failure: status=%d body=%q hits=%d", w.Code, w.Body.String(), up.hits())
	}
}

// Opt-in fixture: a disposable local Redis 7+ with noeviction. No FLUSH or
// global mutations; the isolated namespace and bucket key expire naturally.
func TestRedisSharedQuotaIntegration(t *testing.T) {
	testRedisSharedQuota(t, false)
}

func TestRedisConcurrentSharedQuotaIntegration(t *testing.T) {
	testRedisSharedQuota(t, true)
}

func testRedisSharedQuota(t *testing.T, concurrent bool) {
	t.Helper()
	addr := os.Getenv("GATEFLOW_TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("set GATEFLOW_TEST_REDIS_ADDR to a disposable local Redis")
	}
	host, _, err := net.SplitHostPort(addr)
	ip, ipErr := netip.ParseAddr(host)
	if err != nil || ipErr != nil || !ip.IsLoopback() {
		t.Fatal("test Redis address must be numeric loopback")
	}
	up := newStub(t, "users", nil)
	cfg := baseCfg(map[string]string{"users": up.URL}, rt("/api", "users", true))
	cfg.Redis = &config.RedisConfig{
		Address: addr, Namespace: fmt.Sprintf("integration-%d-%d", os.Getpid(), time.Now().UnixNano()),
		Timeout: config.Duration{Duration: 2 * time.Second},
	}
	cfg.Routes[0].RateLimit = &config.RateLimit{RequestsPerSecond: 1, Burst: 2, MaxClients: 1, Backend: "redis"}
	a, b := start(t, cfg), start(t, cfg)
	started := time.Now()
	accepted, rejected := 0, 0
	results := make(chan int, 16)
	begin := make(chan struct{})
	for i := range 16 {
		g := a.gw
		if i%2 == 1 {
			g = b.gw
		}
		if concurrent {
			go func() {
				<-begin
				results <- metricRequest(g, "GET", "/api/42").Code
			}()
		} else {
			results <- metricRequest(g, "GET", "/api/42").Code
		}
	}
	close(begin)
	for range 16 {
		switch status := <-results; status {
		case 200:
			accepted++
		case 429:
			rejected++
		default:
			t.Errorf("unexpected Redis quota response %d", status)
		}
	}
	if accepted < 2 || accepted > 2+int(time.Since(started)/time.Second) || rejected == 0 || up.hits() != accepted {
		t.Fatalf("shared quota violated or test ran too slowly: allowed=%d denied=%d upstream=%d", accepted, rejected, up.hits())
	}
}

// A silent store must not pin admission capacity after request cancellation.
func TestRedisAdmissionCancellationAndCapacity(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	connected, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		var b [1]byte
		if _, err := io.ReadFull(conn, b[:]); err != nil {
			return
		}
		close(connected)
		_, _ = io.Copy(io.Discard, conn)
	}()
	t.Cleanup(func() { _ = ln.Close(); <-done })

	s := newRedisStore(config.RedisConfig{
		Address: ln.Addr().String(), Namespace: "test",
		Timeout: config.Duration{Duration: 5 * time.Second},
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		_, _, err := s.eval(ctx, "key", "id", "1000000", "2", "8")
		result <- err
	}()
	select {
	case <-connected:
	case <-time.After(3 * time.Second):
		t.Fatal("Redis peer did not receive a command")
	}
	for i := 1; i < cap(s.slots); i++ {
		s.slots <- struct{}{}
	}
	if _, _, err := s.eval(context.Background(), "key", "id", "1000000", "2", "8"); err == nil ||
		err.Error() != "Redis admission capacity exhausted" {
		t.Fatalf("saturated store did not reject immediately: %v", err)
	}
	cancel()
	select {
	case err := <-result:
		if err == nil {
			t.Fatal("canceled admission succeeded")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("canceled admission did not return")
	}
	for i := 1; i < cap(s.slots); i++ {
		<-s.slots
	}
	if len(s.slots) != 0 {
		t.Fatal("Redis admission slot leaked")
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Redis peer connection remained open")
	}
}
