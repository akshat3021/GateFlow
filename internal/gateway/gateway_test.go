package gateway

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/akshat3021/GateFlow/internal/config"
	"github.com/akshat3021/GateFlow/internal/server"
)

const wait = 5 * time.Second

// ---- helpers ----

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

// seen is what an upstream stub observed.
type seen struct {
	Method, URI, Host, Body string
	Header                  http.Header
	ContentLength           int64
	TE                      []string
}

// stub is an upstream that records every request before answering it.
type stub struct {
	*httptest.Server
	mu   sync.Mutex
	reqs []seen
}

func newStub(t *testing.T, name string, h http.HandlerFunc) *stub {
	t.Helper()
	s := &stub{}
	s.Server = httptest.NewServer(s.handler(name, h))
	t.Cleanup(s.Close)
	return s
}

func (s *stub) handler(name string, h http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		s.reqs = append(s.reqs, seen{r.Method, r.RequestURI, r.Host, string(body), r.Header.Clone(), r.ContentLength, r.TransferEncoding})
		s.mu.Unlock()
		if h != nil {
			h(w, r)
			return
		}
		fmt.Fprintf(w, "%s %s %s", name, r.Method, r.RequestURI)
	})
}

func (s *stub) hits() int { s.mu.Lock(); defer s.mu.Unlock(); return len(s.reqs) }
func (s *stub) last() seen {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reqs[len(s.reqs)-1]
}
func (s *stub) host() string { return strings.TrimPrefix(s.URL, "http://") }

func rt(prefix, upstream string, strip bool) config.Route {
	return config.Route{PathPrefix: prefix, Upstream: upstream, StripPrefix: strip}
}

func baseCfg(ups map[string]string, routes ...config.Route) config.Config {
	cfg := config.Default()
	for name, u := range ups {
		cfg.Upstreams = append(cfg.Upstreams, config.Upstream{Name: name, URL: u})
	}
	cfg.Routes = routes
	return cfg
}

type env struct {
	gw   *Gateway
	addr string
	logs *syncBuf
}

func start(t *testing.T, cfg config.Config) *env {
	t.Helper()
	logs := &syncBuf{}
	gw, err := New(cfg, slog.New(slog.NewJSONHandler(logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(gw)
	t.Cleanup(func() { ts.Close(); gw.Close() })
	return &env{gw: gw, addr: strings.TrimPrefix(ts.URL, "http://"), logs: logs}
}

func (e *env) url(path string) string { return "http://" + e.addr + path }

func client() *http.Client {
	return &http.Client{
		Timeout:       10 * time.Second,
		Transport:     &http.Transport{DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func get(t *testing.T, url string) (int, string, http.Header) {
	t.Helper()
	resp, err := client().Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), resp.Header
}

// raw sends the request bytes exactly as given, which Go's own client would
// refuse or normalize, and reads one response.
func raw(t *testing.T, addr, request string) (*http.Response, string) {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(wait))
	if _, err := io.WriteString(c, request); err != nil {
		t.Fatal(err)
	}
	return readResp(t, c)
}

func readResp(t *testing.T, c net.Conn) (*http.Response, string) {
	t.Helper()
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatalf("reading response: %v", err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func req(method, target string, headers ...string) string {
	return method + " " + target + " HTTP/1.1\r\nHost: client.example\r\nConnection: close\r\n" + strings.Join(append(headers, "", ""), "\r\n")
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(wait)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// connTracker counts connections an upstream has accepted and closed.
type connTracker struct{ opened, closed atomic.Int64 }

func (c *connTracker) hook(_ net.Conn, s http.ConnState) {
	switch s {
	case http.StateNew:
		c.opened.Add(1)
	case http.StateClosed, http.StateHijacked:
		c.closed.Add(1)
	}
}
func (c *connTracker) live() int64 { return c.opened.Load() - c.closed.Load() }

func trackedStub(t *testing.T, h http.HandlerFunc) (*stub, *connTracker) {
	t.Helper()
	s, tr := &stub{}, &connTracker{}
	s.Server = httptest.NewUnstartedServer(s.handler("tracked", h))
	s.Config.ConnState = tr.hook
	s.Start()
	t.Cleanup(s.Close)
	return s, tr
}

// ---- Phase 0 behaviour, now served by the gateway ----

func TestHealthz(t *testing.T) {
	gw, _ := New(config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	rec := httptest.NewRecorder()
	gw.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))

	if rec.Code != http.StatusOK {
		t.Errorf("status = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q", ct)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("Cache-Control = %q", cc)
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("body %q is not JSON: %v", rec.Body, err)
	}
	if len(body) != 1 || body["status"] != "ok" {
		t.Errorf("body = %v, want only status=ok", body)
	}
}

func TestHealthzMethods(t *testing.T) {
	gw, _ := New(config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodOptions} {
		rec := httptest.NewRecorder()
		gw.ServeHTTP(rec, httptest.NewRequest(m, "/healthz", nil))
		if rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s /healthz = %d, want 405", m, rec.Code)
		}
		if allow := rec.Header().Get("Allow"); !strings.Contains(allow, "GET") {
			t.Errorf("%s /healthz Allow = %q, want it to list GET", m, allow)
		}
	}
	rec := httptest.NewRecorder()
	gw.ServeHTTP(rec, httptest.NewRequest(http.MethodHead, "/healthz", nil))
	if rec.Code != http.StatusOK {
		t.Errorf("HEAD /healthz = %d, want 200", rec.Code)
	}
}

func TestHealthzConcurrent(t *testing.T) {
	e := start(t, config.Default())
	var wg sync.WaitGroup
	for range 32 {
		wg.Go(func() {
			for range 25 {
				resp, err := http.Get(e.url("/healthz"))
				if err != nil {
					t.Error(err)
					return
				}
				b, _ := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				if resp.StatusCode != http.StatusOK || string(b) != healthBody {
					t.Errorf("status=%d body=%q", resp.StatusCode, b)
					return
				}
			}
		})
	}
	wg.Wait()
}

// With no routes the gateway behaves exactly as in Phase 0: health and 404.
func TestHealthOnlyConfigurationServes404ForEverythingElse(t *testing.T) {
	e := start(t, config.Default())
	for _, path := range []string{"/", "/nope", "/healthz/", "/healthz/x", "/HEALTHZ", "/healthz.json", "/_gateflow", "/_gateflow/x"} {
		if code, _, _ := get(t, e.url(path)); code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", path, code)
		}
	}
	if code, _, _ := get(t, e.url("/healthz")); code != http.StatusOK {
		t.Errorf("GET /healthz = %d, want 200", code)
	}
}

// ---- routing and forwarding ----

func twoUpstreams(t *testing.T) (users, products *stub, e *env) {
	t.Helper()
	users, products = newStub(t, "users", nil), newStub(t, "products", nil)
	e = start(t, baseCfg(
		map[string]string{"users": users.URL, "products": products.URL},
		rt("/api/users", "users", true),
		rt("/api/products", "products", true),
		rt("/legacy/users", "users", false),
	))
	return
}

func TestRoutesToTheRightUpstream(t *testing.T) {
	users, products, e := twoUpstreams(t)

	code, body, _ := get(t, e.url("/api/users/42"))
	if code != 200 || body != "users GET /42" {
		t.Errorf("users: %d %q", code, body)
	}
	code, body, _ = get(t, e.url("/api/products/7"))
	if code != 200 || body != "products GET /7" {
		t.Errorf("products: %d %q", code, body)
	}
	if users.hits() != 1 || products.hits() != 1 {
		t.Errorf("hits users=%d products=%d, want 1 and 1", users.hits(), products.hits())
	}
}

func TestPrefixStrippingAndPathForwarding(t *testing.T) {
	users, _, e := twoUpstreams(t)
	tests := []struct{ path, wantURI string }{
		{"/api/users", "/"},
		{"/api/users/", "/"},
		{"/api/users/42", "/42"},
		{"/api/users/a/b/", "/a/b/"},
		{"/legacy/users", "/legacy/users"}, // strip_prefix defaults to false
		{"/legacy/users/9", "/legacy/users/9"},
		{"/api/%75sers/1", "/1"},
	}
	for _, tc := range tests {
		if code, _, _ := get(t, e.url(tc.path)); code != 200 {
			t.Fatalf("GET %s = %d", tc.path, code)
		}
		if got := users.last().URI; got != tc.wantURI {
			t.Errorf("GET %s: upstream saw %q, want %q", tc.path, got, tc.wantURI)
		}
	}
}

func TestQueryForwardedVerbatim(t *testing.T) {
	users, _, e := twoUpstreams(t)
	queries := []string{
		"?active=true",
		"?b=2&a=1&a=3&a=2",                // order and repeated keys
		"?q=%E2%82%AC+x&s=a%20b&p=100%25", // percent-encoding stays as sent
		"?e=&flag&=v",
		"?x=a/b?c:d@e",
		"?", // an empty query is still a query
		"?%7e=1&%7E=2",
	}
	for _, q := range queries {
		resp, body := raw(t, e.addr, req("GET", "/api/users/42"+q))
		if resp.StatusCode != 200 {
			t.Fatalf("query %q: status %d %s", q, resp.StatusCode, body)
		}
		if got, want := users.last().URI, "/42"+q; got != want {
			t.Errorf("upstream saw %q, want %q", got, want)
		}
	}
}

func TestEscapedPathsReachUpstreamByteForByte(t *testing.T) {
	users, _, e := twoUpstreams(t)
	for _, p := range []string{"john%20doe", "%C3%A9", "100%25", "a,b=c(d)", "%7Euser", "a%2Bb", "x%3Fy",
		"%E2%82%AC", "%F0%9F%98%80", "%E4%B8%AD%E6%96%87", "50%25off", "%25", "a%3Fb%23c", "%25%41"} {
		if code, _, _ := get(t, e.url("/api/users/"+p)); code != 200 {
			t.Fatalf("GET %s = %d", p, code)
		}
		if got, want := users.last().URI, "/"+p; got != want {
			t.Errorf("upstream saw %q, want %q", got, want)
		}
	}
}

func TestUpstreamResponsesAreForwardedNotReplaced(t *testing.T) {
	up := newStub(t, "up", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/notfound":
			w.Header().Set("X-Upstream", "yes")
			http.Error(w, "upstream says no", http.StatusNotFound)
		case "/boom":
			w.Header().Set("X-Upstream", "yes")
			w.WriteHeader(http.StatusInternalServerError)
			io.WriteString(w, `{"error":"app failure"}`)
		case "/redirect":
			http.Redirect(w, r, "/elsewhere", http.StatusFound)
		case "/teapot":
			w.WriteHeader(http.StatusTeapot)
		case "/empty":
			w.WriteHeader(http.StatusNoContent)
		case "/unavailable":
			w.Header().Set("Retry-After", "30")
			http.Error(w, "busy", http.StatusServiceUnavailable)
		}
	})
	e := start(t, baseCfg(map[string]string{"up": up.URL}, rt("/svc", "up", true)))

	tests := []struct {
		path       string
		wantCode   int
		wantBody   string
		wantHeader [2]string
	}{
		{"/svc/notfound", 404, "upstream says no\n", [2]string{"X-Upstream", "yes"}},
		{"/svc/boom", 500, `{"error":"app failure"}`, [2]string{"X-Upstream", "yes"}},
		{"/svc/redirect", 302, "", [2]string{"Location", "/elsewhere"}},
		{"/svc/teapot", 418, "", [2]string{}},
		{"/svc/empty", 204, "", [2]string{}},
		{"/svc/unavailable", 503, "busy\n", [2]string{"Retry-After", "30"}},
	}
	for _, tc := range tests {
		resp, err := client().Get(e.url(tc.path))
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != tc.wantCode {
			t.Errorf("%s: status %d, want %d", tc.path, resp.StatusCode, tc.wantCode)
		}
		if tc.wantCode != 302 && string(b) != tc.wantBody {
			t.Errorf("%s: body %q, want %q", tc.path, b, tc.wantBody)
		}
		if h := tc.wantHeader; h[0] != "" && resp.Header.Get(h[0]) != h[1] {
			t.Errorf("%s: header %s = %q, want %q", tc.path, h[0], resp.Header.Get(h[0]), h[1])
		}
	}
	// The 302 was handed to the client, not followed by the gateway.
	if got := up.hits(); got != len(tests) {
		t.Errorf("upstream hits = %d, want %d (redirects must not be followed)", got, len(tests))
	}
}

func TestMethodsAndBodiesAreForwarded(t *testing.T) {
	up := newStub(t, "up", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Seen-Method", r.Method)
		io.WriteString(w, "ok")
	})
	e := start(t, baseCfg(map[string]string{"up": up.URL}, rt("/svc", "up", true)))

	for _, m := range []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"} {
		r, _ := http.NewRequest(m, e.url("/svc/x"), strings.NewReader(map[bool]string{true: "payload"}[m == "POST" || m == "PUT" || m == "PATCH"]))
		resp, err := client().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if got := resp.Header.Get("X-Seen-Method"); got != m {
			t.Errorf("method %s arrived as %q", m, got)
		}
	}
}

func TestBodyIntegrityBothDirections(t *testing.T) {
	payload := make([]byte, 700<<10) // under the 1 MiB default limit
	for i := range payload {
		payload[i] = byte(rand.IntN(256))
	}
	want := sha256.Sum256(payload)

	up := newStub(t, "up", nil)
	up.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("X-Request-SHA", fmt.Sprintf("%x", sha256.Sum256(body)))
		w.Header().Set("X-Request-Len", fmt.Sprint(len(body)))
		w.Write(payload)
	})
	e := start(t, baseCfg(map[string]string{"up": up.URL}, rt("/svc", "up", true)))

	resp, err := client().Post(e.url("/svc/upload"), "application/octet-stream", bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	got, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if h := resp.Header.Get("X-Request-SHA"); h != fmt.Sprintf("%x", want) || resp.Header.Get("X-Request-Len") != fmt.Sprint(len(payload)) {
		t.Errorf("request body corrupted in transit: len=%s sha=%s", resp.Header.Get("X-Request-Len"), h)
	}
	if sha256.Sum256(got) != want {
		t.Errorf("response body corrupted: got %d bytes, want %d", len(got), len(payload))
	}
}

func TestUnknownAndReservedPathsNeverReachAnUpstream(t *testing.T) {
	users, products, e := twoUpstreams(t)
	for _, path := range []string{"/", "/api", "/api/", "/api/usersabc", "/api/user", "/apix/users", "/legacy", "/API/users", "/other", "/_gateflow", "/_gateflow/", "/_gateflow/anything/at/all", "/healthz/x", "/healthz/"} {
		if code, _, _ := get(t, e.url(path)); code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", path, code)
		}
	}
	if users.hits()+products.hits() != 0 {
		t.Errorf("upstreams were contacted %d times for unmatched paths", users.hits()+products.hits())
	}
}

func TestLongestPrefixWinsAcrossUpstreams(t *testing.T) {
	a, b, c := newStub(t, "a", nil), newStub(t, "b", nil), newStub(t, "c", nil)
	e := start(t, baseCfg(map[string]string{"a": a.URL, "b": b.URL, "c": c.URL},
		rt("/api/users/admin", "c", false), rt("/api", "a", false), rt("/api/users", "b", false)))
	for path, want := range map[string]string{
		"/api/orders": "a", "/api/usersabc": "a", "/api/users": "b", "/api/users/7": "b", "/api/users/admin/x": "c",
	} {
		_, body, _ := get(t, e.url(path))
		if !strings.HasPrefix(body, want+" ") { // stubs answer "<name> METHOD URI"
			t.Errorf("GET %s answered %q, want upstream %s", path, body, want)
		}
	}
}

// ---- request validation ----

func TestUnsafeRequestTargetsAreRejectedNotCleaned(t *testing.T) {
	users, _, e := twoUpstreams(t)
	targets := []string{
		"/api/users/../products/1",
		"/api/users/./1",
		"/api/users/%2e%2e/products",
		"/api/users/%2E%2e/x",
		"/api/users/..%2f..%2fetc",
		"/api/users/%2f",
		"/api/users/a%2Fb",
		"/api/users/%5c",
		"/api/users/a%5Cb",
		"/api/users/%00",
		"/api/users/a%0d%0aX-Injected:1",
		"//api/users/1",
		"/api//users/1",
		"/api/users//1",
		`/api/users/a\b`,
		"/api/users/a;b=c",
		"/api/users/..;/x",
		"/api/users/caf\u00e9",
		"/api/users/%zz",
		"/api/users/1?x=1;y=2",
		"/api/users/1?x=%zz",
		"/api/users/a%3Bb", // ";" after decoding
		"/api/users/..%3B/x",
		"/api/users/%FF", // invalid UTF-8 after decoding
		"/api/users/%C0%AF",
		"/api/users/caf%E9",
		"/api/users/%252f", // nested encodings
		"/api/users/%252e%252e/products",
		"/api/users/%25252f",
		"/api/users/%2541",
		"/api/%2575sers/1",        // would match /api/users after a second decode
		"/api/users/%C2%85",       // C1 control
		"/healthz/../api/users/1", // would be 301-redirected by http.ServeMux
		"/healthz/./",
		"/_gateflow/../api/users/1",
	}
	for _, target := range targets {
		resp, body := raw(t, e.addr, req("GET", target))
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("GET %q = %d %q, want 400 (no redirect, no cleaning)", target, resp.StatusCode, strings.TrimSpace(body))
		}
		if loc := resp.Header.Get("Location"); loc != "" {
			t.Errorf("GET %q redirected to %q", target, loc)
		}
	}
	if users.hits() != 0 {
		t.Errorf("upstream contacted %d times for rejected targets", users.hits())
	}
}

func TestProxyRequestFormsAreRejected(t *testing.T) {
	trap := newStub(t, "trap", nil)
	users, _, e := twoUpstreams(t)

	forms := map[string]string{
		"connect":             "CONNECT " + trap.host() + " HTTP/1.1\r\nHost: " + trap.host() + "\r\n\r\n",
		"absolute-form":       "GET " + trap.URL + "/api/users/1 HTTP/1.1\r\nHost: " + trap.host() + "\r\nConnection: close\r\n\r\n",
		"absolute-form-route": "GET http://client.example/api/users/1 HTTP/1.1\r\nHost: client.example\r\nConnection: close\r\n\r\n",
		"asterisk":            "GET * HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n",
	}
	for name, r := range forms {
		resp, body := raw(t, e.addr, r)
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: status %d %q, want 400", name, resp.StatusCode, strings.TrimSpace(body))
		}
	}
	// "OPTIONS *" never reaches the gateway: net/http answers it itself with an
	// empty 200 before calling any handler. The guarantee that matters holds: it is
	// not forwarded anywhere.
	if resp, _ := raw(t, e.addr, "OPTIONS * HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n"); resp.StatusCode != 200 {
		t.Errorf("OPTIONS *: status %d, want net/http's own 200", resp.StatusCode)
	}
	if trap.hits() != 0 || users.hits() != 0 {
		t.Errorf("trap=%d users=%d: a proxy request form reached an upstream", trap.hits(), users.hits())
	}
}

// Nothing a client sends can change where a request goes: the destination is
// the route's configured upstream, and the upstream sees its own Host.
func TestClientCannotChooseTheDestination(t *testing.T) {
	trap := newStub(t, "trap", nil)
	users, _, e := twoUpstreams(t)

	resp, _ := raw(t, e.addr, "GET /api/users/1 HTTP/1.1\r\nHost: "+trap.host()+"\r\nConnection: close\r\n"+
		"X-Forwarded-Host: "+trap.host()+"\r\nX-Original-URL: "+trap.URL+"\r\nForwarded: host="+trap.host()+"\r\n\r\n")
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	// A path that merely looks like a URL is just a path.
	if code, _, _ := get(t, e.url("/api/users/http:/"+trap.host())); code == 0 {
		t.Fatal("no response")
	}
	if trap.hits() != 0 {
		t.Errorf("trap server was contacted %d times", trap.hits())
	}
	if got := users.hits(); got != 2 {
		t.Errorf("configured upstream hits = %d, want 2", got)
	}
	if first := users.reqs[0]; first.Host != users.host() {
		t.Errorf("upstream Host = %q, want its own host %q", first.Host, users.host())
	}
}

func TestUpgradeRequestsAreRejected(t *testing.T) {
	users, _, e := twoUpstreams(t)
	for name, headers := range map[string][]string{
		"websocket":            {"Connection: Upgrade", "Upgrade: websocket", "Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==", "Sec-WebSocket-Version: 13"},
		"h2c":                  {"Connection: Upgrade, HTTP2-Settings", "Upgrade: h2c", "HTTP2-Settings: AAMAAABkAAQAAP__"},
		"upgrade header alone": {"Upgrade: websocket"},
		"connection token":     {"Connection: keep-alive, UPGRADE"},
	} {
		resp, _ := raw(t, e.addr, fmt.Sprintf("GET /api/users/1 HTTP/1.1\r\nHost: x\r\n%s\r\n\r\n", strings.Join(headers, "\r\n")))
		if resp.StatusCode != http.StatusNotImplemented {
			t.Errorf("%s: status %d, want 501", name, resp.StatusCode)
		}
	}
	if users.hits() != 0 {
		t.Errorf("upgrade request reached the upstream (%d hits)", users.hits())
	}
	// An ordinary keep-alive request is unaffected.
	if code, _, _ := get(t, e.url("/api/users/1")); code != 200 {
		t.Errorf("plain request = %d", code)
	}
}

// ---- headers ----

func TestForwardingHeadersAreSanitized(t *testing.T) {
	users, _, e := twoUpstreams(t)
	resp, _ := raw(t, e.addr, req("GET", "/api/users/1",
		"Forwarded: for=6.6.6.6;host=evil.example;proto=https",
		"X-Forwarded-For: 6.6.6.6, 7.7.7.7",
		"X-Forwarded-Host: evil.example",
		"X-Forwarded-Proto: https",
		"X-Forwarded-Port: 4443",
		"X-Forwarded-Server: evil",
		"X-Forwarded-Prefix: /admin",
		"X-Real-IP: 6.6.6.6",
		"X_Forwarded_For: 6.6.6.6",
		"X_Real_IP: 6.6.6.6",
		"x-forwarded-for: 8.8.8.8",
		"X-End-To-End: keep-me",
		"Authorization: Bearer abc",
		"Cookie: s=1",
	))
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	h := users.last().Header
	for name := range h {
		n := strings.ToLower(strings.ReplaceAll(name, "_", "-"))
		if n == "forwarded" || n == "x-real-ip" || (strings.HasPrefix(n, "x-forwarded-") && n != "x-forwarded-for" && n != "x-forwarded-proto") {
			t.Errorf("client-supplied header %q reached the upstream", name)
		}
	}
	if got := h.Values("X-Forwarded-For"); len(got) != 1 || got[0] != "127.0.0.1" {
		t.Errorf("X-Forwarded-For = %q, want only the real client IP 127.0.0.1", got)
	}
	if got := h.Get("X-Forwarded-Proto"); got != "http" {
		t.Errorf("X-Forwarded-Proto = %q, want http", got)
	}
	// Ordinary end-to-end headers, including credentials the upstream needs, pass.
	if h.Get("X-End-To-End") != "keep-me" || h.Get("Authorization") != "Bearer abc" || h.Get("Cookie") != "s=1" {
		t.Errorf("end-to-end headers were dropped: %v", h)
	}
}

func TestHopByHopHeadersAreRemoved(t *testing.T) {
	up := newStub(t, "up", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Connection", "X-Resp-Hop")
		w.Header().Set("X-Resp-Hop", "secret")
		w.Header().Set("Keep-Alive", "timeout=9")
		w.Header().Set("Proxy-Authenticate", "Basic")
		w.Header().Set("X-Resp-End-To-End", "visible")
		io.WriteString(w, "ok")
	})
	e := start(t, baseCfg(map[string]string{"up": up.URL}, rt("/svc", "up", true)))

	resp, _ := raw(t, e.addr, req("GET", "/svc/x",
		"Connection: close, X-Hop-Custom",
		"X-Hop-Custom: secret",
		"Keep-Alive: timeout=5",
		"Proxy-Authorization: Basic Zm9vOmJhcg==",
		"Proxy-Connection: keep-alive",
		"X-End-To-End: keep-me",
	))
	h := up.last().Header
	for _, name := range []string{"X-Hop-Custom", "Keep-Alive", "Proxy-Authorization", "Proxy-Connection"} {
		if h.Get(name) != "" {
			t.Errorf("hop-by-hop request header %s reached the upstream", name)
		}
	}
	if h.Get("X-End-To-End") != "keep-me" {
		t.Error("an end-to-end header was dropped")
	}
	for _, name := range []string{"X-Resp-Hop", "Keep-Alive", "Proxy-Authenticate"} {
		if resp.Header.Get(name) != "" {
			t.Errorf("hop-by-hop response header %s reached the client", name)
		}
	}
	if resp.Header.Get("X-Resp-End-To-End") != "visible" {
		t.Error("an end-to-end response header was dropped")
	}
}

func TestOutboundHostIsTheConfiguredUpstream(t *testing.T) {
	users, _, e := twoUpstreams(t)
	resp, _ := raw(t, e.addr, req("GET", "/api/users/1", "X-Anything: 1"))
	if resp.StatusCode != 200 {
		t.Fatal(resp.Status)
	}
	if got, want := users.last().Host, users.host(); got != want {
		t.Errorf("upstream saw Host %q, want %q (the client sent client.example)", got, want)
	}
}

func TestGatewayDoesNotAlterCompression(t *testing.T) {
	up := newStub(t, "up", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Encoding", "gzip")
		io.WriteString(w, "\x1f\x8bnot-really-gzip")
	})
	e := start(t, baseCfg(map[string]string{"up": up.URL}, rt("/svc", "up", true)))
	resp, body := raw(t, e.addr, req("GET", "/svc/x")) // no Accept-Encoding from the client
	if v := up.last().Header.Get("Accept-Encoding"); v != "" {
		t.Errorf("gateway invented Accept-Encoding %q", v)
	}
	if resp.Header.Get("Content-Encoding") != "gzip" || !strings.HasPrefix(body, "\x1f\x8b") {
		t.Errorf("response was transparently decoded: %q %q", resp.Header.Get("Content-Encoding"), body)
	}
}

// ---- request body policy ----

func bodyCfg(up string, limit int64) config.Config {
	cfg := baseCfg(map[string]string{"up": up}, rt("/svc", "up", true))
	cfg.Proxy.MaxRequestBodyBytes = limit
	cfg.Proxy.MaxBufferedBodyBytes = 16 * limit
	return cfg
}

func chunk(n int) string { return fmt.Sprintf("%x\r\n%s\r\n", n, strings.Repeat("a", n)) }

func TestRequestBodyLimit(t *testing.T) {
	const limit = 1024
	up := newStub(t, "up", nil)
	e := start(t, bodyCfg(up.URL, limit))
	post := func(headers, body string) (*http.Response, string) {
		return raw(t, e.addr, "POST /svc/x HTTP/1.1\r\nHost: x\r\nConnection: close\r\n"+headers+"\r\n"+body)
	}

	t.Run("declared length over the limit is refused before the body is read", func(t *testing.T) {
		// No body bytes are sent at all: the 413 must not wait for them.
		resp, _ := post(fmt.Sprintf("Content-Length: %d\r\n", limit+1), "")
		if resp.StatusCode != 413 {
			t.Errorf("status %d, want 413", resp.StatusCode)
		}
	})
	t.Run("chunked body over the limit is refused", func(t *testing.T) {
		resp, _ := post("Transfer-Encoding: chunked\r\n", chunk(600)+chunk(600)+"0\r\n\r\n")
		if resp.StatusCode != 413 {
			t.Errorf("status %d, want 413", resp.StatusCode)
		}
	})
	t.Run("single oversized chunk is refused", func(t *testing.T) {
		resp, _ := post("Transfer-Encoding: chunked\r\n", chunk(limit+1)+"0\r\n\r\n")
		if resp.StatusCode != 413 {
			t.Errorf("status %d, want 413", resp.StatusCode)
		}
	})
	if up.hits() != 0 {
		t.Fatalf("oversized requests reached the upstream (%d hits): the 413 must precede any side effect", up.hits())
	}

	t.Run("body exactly at the limit passes intact", func(t *testing.T) {
		body := strings.Repeat("b", limit)
		resp, _ := post(fmt.Sprintf("Content-Length: %d\r\n", limit), body)
		if resp.StatusCode != 200 || up.last().Body != body {
			t.Errorf("status %d, upstream body len %d", resp.StatusCode, len(up.last().Body))
		}
	})
	t.Run("chunked body at the limit passes and is sent with a Content-Length", func(t *testing.T) {
		resp, _ := post("Transfer-Encoding: chunked\r\n", chunk(512)+chunk(512)+"0\r\n\r\n")
		got := up.last()
		if resp.StatusCode != 200 || len(got.Body) != limit {
			t.Fatalf("status %d, upstream body len %d", resp.StatusCode, len(got.Body))
		}
		if got.ContentLength != limit || len(got.TE) != 0 {
			t.Errorf("upstream saw ContentLength=%d TransferEncoding=%v, want %d and none", got.ContentLength, got.TE, limit)
		}
	})
	t.Run("empty chunked body", func(t *testing.T) {
		if resp, _ := post("Transfer-Encoding: chunked\r\n", "0\r\n\r\n"); resp.StatusCode != 200 || up.last().Body != "" {
			t.Errorf("status %d", resp.StatusCode)
		}
	})
	t.Run("request without a body is unaffected", func(t *testing.T) {
		if code, _, _ := get(t, e.url("/svc/y")); code != 200 {
			t.Errorf("GET = %d", code)
		}
	})
}

func TestIncompleteBodyIsRejectedWithoutContactingTheUpstream(t *testing.T) {
	up := newStub(t, "up", nil)
	e := start(t, bodyCfg(up.URL, 1024))
	c, err := net.Dial("tcp", e.addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(wait))
	io.WriteString(c, "POST /svc/x HTTP/1.1\r\nHost: x\r\nConnection: close\r\nContent-Length: 100\r\n\r\n0123456789")
	c.(*net.TCPConn).CloseWrite() // the client gives up after 10 of 100 bytes
	resp, _ := readResp(t, c)
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("status %d, want 400", resp.StatusCode)
	}
	if up.hits() != 0 {
		t.Error("a truncated body reached the upstream")
	}
	eventually(t, "budget release", func() bool { return e.gw.budget.inUse() == 0 })
}

func TestBodyBudgetBoundsBufferedMemory(t *testing.T) {
	up := newStub(t, "up", nil)
	cfg := bodyCfg(up.URL, 100)
	cfg.Proxy.MaxBufferedBodyBytes = 100 // room for exactly one maximum-size body
	e := start(t, cfg)

	// Request 1 declares 100 bytes and sends only 10, holding the whole budget.
	c, err := net.Dial("tcp", e.addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(wait))
	io.WriteString(c, "POST /svc/x HTTP/1.1\r\nHost: x\r\nConnection: close\r\nContent-Length: 100\r\n\r\n"+strings.Repeat("a", 10))
	eventually(t, "budget reserved", func() bool { return e.gw.budget.inUse() == 100 })

	// Request 2 would exceed the budget: genuine capacity exhaustion, so 503.
	resp, err := client().Post(e.url("/svc/y"), "text/plain", strings.NewReader("tiny"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") == "" {
		t.Errorf("status %d Retry-After %q, want 503 with Retry-After", resp.StatusCode, resp.Header.Get("Retry-After"))
	}
	// Requests without a body need no budget.
	if code, _, _ := get(t, e.url("/svc/z")); code != 200 {
		t.Errorf("GET while the budget is exhausted = %d, want 200", code)
	}

	// Finishing request 1 releases the budget and the next request succeeds.
	io.WriteString(c, strings.Repeat("a", 90))
	if r1, _ := readResp(t, c); r1.StatusCode != 200 {
		t.Errorf("request 1 status %d", r1.StatusCode)
	}
	eventually(t, "budget release", func() bool { return e.gw.budget.inUse() == 0 })
	resp, err = client().Post(e.url("/svc/y"), "text/plain", strings.NewReader("tiny"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Errorf("after release status %d, want 200", resp.StatusCode)
	}
}

func TestBodyBudgetIsReleasedOnEveryPath(t *testing.T) {
	up := newStub(t, "up", func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "no", 500) })
	e := start(t, bodyCfg(up.URL, 64))
	for i := 0; i < 5; i++ {
		raw(t, e.addr, "POST /svc/x HTTP/1.1\r\nHost: x\r\nConnection: close\r\nContent-Length: 10\r\n\r\n0123456789") // upstream 500
		raw(t, e.addr, "POST /svc/x HTTP/1.1\r\nHost: x\r\nConnection: close\r\nTransfer-Encoding: chunked\r\n\r\n"+chunk(65)+"0\r\n\r\n")
		raw(t, e.addr, "POST /svc/x HTTP/1.1\r\nHost: x\r\nConnection: close\r\nContent-Length: 65\r\n\r\n")
	}
	eventually(t, "budget back to zero", func() bool { return e.gw.budget.inUse() == 0 })
}

// ---- failure handling ----

func deadPort(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	return "http://" + addr
}

func TestUnreachableUpstreamIs502AndLeaksNothing(t *testing.T) {
	dead := deadPort(t)
	e := start(t, baseCfg(map[string]string{"dead": dead}, rt("/svc", "dead", true)))
	deadAddr := strings.TrimPrefix(dead, "http://")

	resp, body := raw(t, e.addr, req("GET", "/svc/orders?token=querysecret",
		"Authorization: Bearer topsecret", "Cookie: session=cookiesecret"))
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("status %d, want 502", resp.StatusCode)
	}
	if body != "bad gateway\n" {
		t.Errorf("body %q, want the fixed phrase", body)
	}
	for _, leak := range []string{deadAddr, "127.0.0.1", "refused", "dial", "tcp"} {
		if strings.Contains(body, leak) {
			t.Errorf("error body leaks %q: %q", leak, body)
		}
	}
	logs := e.logs.String()
	if !strings.Contains(logs, `"msg":"upstream request failed"`) || !strings.Contains(logs, `"class":"connect"`) || !strings.Contains(logs, `"route":"/svc"`) {
		t.Errorf("expected a structured failure log, got:\n%s", logs)
	}
	for _, secret := range []string{"querysecret", "topsecret", "cookiesecret", "orders"} {
		if strings.Contains(logs, secret) {
			t.Errorf("log leaks %q:\n%s", secret, logs)
		}
	}
}

func blockingStub(t *testing.T) (s *stub, entered <-chan struct{}) {
	t.Helper()
	in := make(chan struct{}, 16)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	s = newStub(t, "slow", func(w http.ResponseWriter, r *http.Request) {
		in <- struct{}{}
		select {
		case <-r.Context().Done():
		case <-release:
		}
	})
	return s, in
}

func TestSlowUpstreamIs504(t *testing.T) {
	t.Run("request deadline", func(t *testing.T) {
		up, entered := blockingStub(t)
		cfg := baseCfg(map[string]string{"slow": up.URL}, rt("/svc", "slow", true))
		cfg.Proxy.RequestTimeout = config.Duration{Duration: 200 * time.Millisecond}
		e := start(t, cfg)

		began := time.Now()
		resp, body := raw(t, e.addr, req("GET", "/svc/x"))
		if resp.StatusCode != http.StatusGatewayTimeout || body != "gateway timeout\n" {
			t.Errorf("status %d body %q, want 504 and the fixed phrase", resp.StatusCode, body)
		}
		if d := time.Since(began); d > 3*time.Second {
			t.Errorf("took %v; the 200ms deadline was not enforced", d)
		}
		select {
		case <-entered:
		default:
			t.Error("the upstream never saw the request, so this did not test a slow upstream")
		}
		if !strings.Contains(e.logs.String(), `"class":"timeout"`) {
			t.Errorf("log lacks the timeout class:\n%s", e.logs.String())
		}
	})
	t.Run("response header timeout", func(t *testing.T) {
		up, _ := blockingStub(t)
		cfg := baseCfg(map[string]string{"slow": up.URL}, rt("/svc", "slow", true))
		cfg.Proxy.ResponseHeaderTimeout = config.Duration{Duration: 100 * time.Millisecond}
		e := start(t, cfg) // request_timeout stays at its 10s default
		began := time.Now()
		resp, _ := raw(t, e.addr, req("GET", "/svc/x"))
		if resp.StatusCode != http.StatusGatewayTimeout {
			t.Errorf("status %d, want 504", resp.StatusCode)
		}
		if d := time.Since(began); d > 3*time.Second {
			t.Errorf("took %v; the header timeout was not enforced", d)
		}
	})
}

func TestTimeoutsDoNotLeakUpstreamConnections(t *testing.T) {
	var tr *connTracker
	var up *stub
	entered := make(chan struct{}, 16)
	up, tr = trackedStub(t, func(w http.ResponseWriter, r *http.Request) {
		entered <- struct{}{}
		<-r.Context().Done()
	})
	cfg := baseCfg(map[string]string{"slow": up.URL}, rt("/svc", "slow", true))
	cfg.Proxy.RequestTimeout = config.Duration{Duration: 100 * time.Millisecond}
	e := start(t, cfg)

	for range 5 {
		if resp, _ := raw(t, e.addr, req("GET", "/svc/x")); resp.StatusCode != http.StatusGatewayTimeout {
			t.Fatalf("status %d, want 504", resp.StatusCode)
		}
	}
	// A timed-out round trip must close its upstream connection, not strand it.
	eventually(t, "upstream connections to close after timeouts", func() bool { return tr.live() == 0 })
	if tr.opened.Load() == 0 {
		t.Fatal("no upstream connection was ever opened")
	}
}

func TestClientCancellationReachesTheUpstream(t *testing.T) {
	entered, cancelled := make(chan struct{}, 1), make(chan struct{})
	up := newStub(t, "up", func(w http.ResponseWriter, r *http.Request) {
		entered <- struct{}{}
		<-r.Context().Done()
		close(cancelled)
	})
	e := start(t, baseCfg(map[string]string{"up": up.URL}, rt("/svc", "up", true)))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		r, _ := http.NewRequestWithContext(ctx, http.MethodGet, e.url("/svc/slow"), nil)
		resp, err := client().Do(r)
		if err == nil {
			resp.Body.Close()
		}
		done <- err
	}()
	select {
	case <-entered:
	case <-time.After(wait):
		t.Fatal("request never reached the upstream")
	}
	cancel()
	select {
	case <-cancelled:
	case <-time.After(wait):
		t.Fatal("client cancellation did not cancel the upstream request")
	}
	if err := <-done; err == nil {
		t.Error("client call succeeded after cancellation")
	}
	eventually(t, "cancellation log", func() bool { return strings.Contains(e.logs.String(), "client canceled request") })
	if strings.Contains(e.logs.String(), `"status":502`) {
		t.Error("a client cancellation was reported as a 502")
	}
}

// dyingUpstream sends a response head and a few body bytes, then drops the
// connection mid-body. chunked selects an unknown-length (streamed) response.
func dyingUpstream(t *testing.T, chunked bool) *stub {
	t.Helper()
	up := newStub(t, "up", nil)
	up.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, buf, _ := w.(http.Hijacker).Hijack()
		if chunked {
			buf.WriteString("HTTP/1.1 200 OK\r\nContent-Type: text/plain\r\nTransfer-Encoding: chunked\r\n\r\n7\r\npartial\r\n")
		} else {
			buf.WriteString("HTTP/1.1 200 OK\r\nContent-Type: text/plain\r\nContent-Length: 100\r\n\r\npartial")
		}
		buf.Flush()
		c.Close()
	})
	return up
}

// Once the status line is on the wire it cannot be replaced. ReverseProxy
// streams unknown-length responses immediately, so the client has already seen
// 200 when the upstream dies; the gateway must abort the connection rather than
// send a 502 into the middle of a 200 response.
func TestErrorAfterHeadersKeepsTheOriginalStatus(t *testing.T) {
	up := dyingUpstream(t, true)
	e := start(t, baseCfg(map[string]string{"up": up.URL}, rt("/svc", "up", true)))

	resp, err := client().Get(e.url("/svc/x"))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Errorf("status %d: a replacement status must not be written after headers", resp.StatusCode)
	}
	b, err := io.ReadAll(resp.Body)
	if err == nil {
		t.Errorf("client read %q without error; the truncated response must be visible as an error", b)
	}
	if strings.Contains(string(b), "bad gateway") {
		t.Errorf("a gateway error body was spliced into the response: %q", b)
	}
}

// With a fixed Content-Length the head is still in net/http's write buffer when
// the body fails, so the abort discards it: the client sees a failed connection,
// never a complete-looking response and never a half-written 502.
func TestErrorBeforeAnyByteIsSentAbortsTheConnection(t *testing.T) {
	up := dyingUpstream(t, false)
	e := start(t, baseCfg(map[string]string{"up": up.URL}, rt("/svc", "up", true)))

	resp, err := client().Get(e.url("/svc/x"))
	if err == nil {
		b, rerr := io.ReadAll(resp.Body)
		resp.Body.Close()
		if rerr == nil {
			t.Fatalf("client received a complete-looking response: %d %q", resp.StatusCode, b)
		}
		if strings.Contains(string(b), "bad gateway") {
			t.Errorf("gateway error body spliced into a response: %q", b)
		}
	}
}

func TestHTTPSUpstream(t *testing.T) {
	ts := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "tls-ok "+r.RequestURI) }))
	ts.Config.ErrorLog = log.New(io.Discard, "", 0) // the expected untrusted-CA handshake failure is noise
	ts.StartTLS()
	defer ts.Close()
	e := start(t, baseCfg(map[string]string{"secure": ts.URL}, rt("/svc", "secure", true)))

	// The gateway verifies upstream certificates; an unknown CA is a 502.
	if code, _, _ := get(t, e.url("/svc/x")); code != http.StatusBadGateway {
		t.Errorf("untrusted certificate: status %d, want 502", code)
	}
	if logs := e.logs.String(); !strings.Contains(logs, `"class":"tls"`) {
		t.Errorf("a certificate failure must be classified as tls:\n%s", logs)
	} else {
		assertSafeLogs(t, logs)
	}
	pool := x509.NewCertPool()
	pool.AddCert(ts.Certificate())
	e.gw.transport.TLSClientConfig.RootCAs = pool
	if code, body, _ := get(t, e.url("/svc/x")); code != 200 || body != "tls-ok /x" {
		t.Errorf("trusted certificate: %d %q", code, body)
	}
}

// ---- concurrency, reuse and lifecycle ----

func TestConcurrentRequestsRouteCorrectly(t *testing.T) {
	users, products, e := twoUpstreams(t)
	var wg sync.WaitGroup
	for g := range 32 {
		wg.Go(func() {
			c := &http.Client{Timeout: 10 * time.Second}
			for i := range 20 {
				service, prefix := "users", "/api/users"
				if (g+i)%2 == 1 {
					service, prefix = "products", "/api/products"
				}
				id := g*1000 + i
				resp, err := c.Get(e.url(fmt.Sprintf("%s/%d?n=%d", prefix, id, id)))
				if err != nil {
					t.Error(err)
					return
				}
				b, _ := io.ReadAll(resp.Body)
				resp.Body.Close()
				if want := fmt.Sprintf("%s GET /%d?n=%d", service, id, id); string(b) != want {
					t.Errorf("got %q, want %q", b, want)
					return
				}
			}
		})
	}
	wg.Wait()
	if users.hits()+products.hits() != 32*20 {
		t.Errorf("upstream hits = %d, want %d", users.hits()+products.hits(), 32*20)
	}
}

func TestUpstreamConnectionsAreReusedAndReleasedOnClose(t *testing.T) {
	up, tr := trackedStub(t, nil)
	e := start(t, baseCfg(map[string]string{"up": up.URL}, rt("/svc", "up", true)))

	for range 12 {
		if code, _, _ := get(t, e.url("/svc/x")); code != 200 {
			t.Fatalf("status %d", code)
		}
	}
	if got := tr.opened.Load(); got != 1 {
		t.Errorf("12 sequential requests opened %d upstream connections, want 1 (keep-alive reuse)", got)
	}
	if tr.live() != 1 {
		t.Errorf("live upstream connections = %d, want 1 idle pooled connection", tr.live())
	}
	e.gw.Close()
	eventually(t, "idle upstream connection to close", func() bool { return tr.live() == 0 })
}

func TestTransportIsSharedAndBounded(t *testing.T) {
	a, b := newStub(t, "a", nil), newStub(t, "b", nil)
	cfg := baseCfg(map[string]string{"a": a.URL, "b": b.URL}, rt("/a", "a", true), rt("/b", "b", true))
	e := start(t, cfg)
	p := cfg.Proxy

	for _, r := range e.gw.routes {
		if r.proxy.Transport != http.RoundTripper(e.gw.transport) {
			t.Errorf("route %s does not use the shared transport", r.prefix)
		}
		if r.proxy.Director != nil || r.proxy.Rewrite == nil {
			t.Errorf("route %s must use Rewrite, not Director", r.prefix)
		}
	}
	tr := e.gw.transport
	switch {
	case tr.Proxy != nil:
		t.Error("transport honours environment proxies")
	case tr.ForceAttemptHTTP2 || !tr.DisableCompression:
		t.Error("transport must be HTTP/1.1 and must not alter compression")
	case tr.DialContext == nil || tr.TLSHandshakeTimeout != p.TLSHandshakeTimeout.Duration,
		tr.ResponseHeaderTimeout != p.ResponseHeaderTimeout.Duration, tr.IdleConnTimeout != p.IdleConnTimeout.Duration,
		tr.MaxIdleConns != p.MaxIdleConns, tr.MaxIdleConnsPerHost != p.MaxIdleConnsPerHost, tr.MaxConnsPerHost != p.MaxConnsPerHost,
		tr.MaxResponseHeaderBytes != maxResponseHeaderBytes:
		t.Errorf("transport limits do not match configuration: %+v", tr)
	}
}

// ---- shutdown, end to end through server.Serve ----

// served runs the real server around a gateway on an ephemeral port.
func served(t *testing.T, cfg config.Config) (addr string, stop context.CancelFunc, done <-chan error) {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	gw, err := New(cfg, log)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	errc, finished := make(chan error, 1), make(chan struct{})
	go func() { errc <- server.New(cfg.Server, gw, log).Serve(ctx, ln); close(finished) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-finished:
		case <-time.After(wait):
			t.Error("Serve did not return during cleanup")
		}
		gw.Close()
	})
	return ln.Addr().String(), cancel, errc
}

func TestGracefulShutdownLetsAProxiedRequestFinish(t *testing.T) {
	entered, release := make(chan struct{}, 1), make(chan struct{})
	up := newStub(t, "up", func(w http.ResponseWriter, r *http.Request) {
		entered <- struct{}{}
		<-release
		io.WriteString(w, "finished")
	})
	addr, stop, done := served(t, baseCfg(map[string]string{"up": up.URL}, rt("/svc", "up", true)))

	res := make(chan string, 1)
	go func() {
		code, body, _ := getE(client(), "http://"+addr+"/svc/x")
		res <- fmt.Sprint(code, " ", body)
	}()
	<-entered
	stop()
	eventually(t, "listener to close", func() bool {
		c, err := net.DialTimeout("tcp", addr, time.Second)
		if err != nil {
			return true
		}
		c.Close()
		return false
	})
	close(release)
	if got := <-res; got != "200 finished" {
		t.Errorf("in-flight proxied request = %q, want \"200 finished\"", got)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Serve = %v, want nil after a graceful drain", err)
		}
	case <-time.After(wait):
		t.Fatal("Serve did not return")
	}
}

// When the drain deadline passes, closing the connection cancels the request
// context, which cancels the upstream request: no orphaned upstream work.
func TestForcedShutdownCancelsTheUpstreamRequest(t *testing.T) {
	entered, cancelled := make(chan struct{}, 1), make(chan struct{})
	up := newStub(t, "up", func(w http.ResponseWriter, r *http.Request) {
		entered <- struct{}{}
		<-r.Context().Done()
		close(cancelled)
	})
	cfg := baseCfg(map[string]string{"up": up.URL}, rt("/svc", "up", true))
	cfg.Server.ShutdownTimeout = config.Duration{Duration: 100 * time.Millisecond}
	addr, stop, done := served(t, cfg)

	go getE(client(), "http://"+addr+"/svc/x")
	<-entered
	stop()
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Serve = %v, want context.DeadlineExceeded", err)
		}
	case <-time.After(wait):
		t.Fatal("Serve did not return")
	}
	select {
	case <-cancelled:
	case <-time.After(wait):
		t.Fatal("forced connection close did not cancel the upstream request")
	}
}

// getE is get without the testing.T, for use off the test goroutine.
func getE(c *http.Client, url string) (int, string, error) {
	resp, err := c.Get(url)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), nil
}

// A client that stalls mid-body is cut off by the server's read timeout; the
// gateway answers 408 and never forwards the partial body.
func TestStalledBodyIs408AndNeverForwarded(t *testing.T) {
	up := newStub(t, "up", nil)
	gw, err := New(bodyCfg(up.URL, 1024), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewUnstartedServer(gw)
	ts.Config.ReadTimeout = 300 * time.Millisecond
	ts.Start()
	t.Cleanup(func() { ts.Close(); gw.Close() })

	// 3 of 10 declared bytes arrive, then the client goes silent.
	resp, _ := raw(t, strings.TrimPrefix(ts.URL, "http://"),
		"POST /svc/x HTTP/1.1\r\nHost: x\r\nConnection: close\r\nContent-Length: 10\r\n\r\nabc")
	if resp.StatusCode != http.StatusRequestTimeout {
		t.Errorf("status %d, want 408", resp.StatusCode)
	}
	if up.hits() != 0 {
		t.Error("a partial body reached the upstream")
	}
	eventually(t, "budget release", func() bool { return gw.budget.inUse() == 0 })
}

// ---- allocation-aware body accounting ----

type failingBody struct {
	data string
	err  error
	read bool
}

func (f *failingBody) Read(p []byte) (int, error) {
	if f.read {
		return 0, f.err
	}
	f.read = true
	return copy(p, f.data), nil
}
func (*failingBody) Close() error { return nil }

// The budget charges what readBody allocates: exactly `declared` bytes for a
// known length, exactly `limit` bytes for an unknown one, never more, with no
// growth and no second buffer.
func TestReadBodyAllocatesExactlyTheReservedSize(t *testing.T) {
	const limit = 64
	tests := []struct {
		name      string
		body      string
		declared  int64
		wantLen   int
		wantCap   int
		wantErr   error
		wantTooBg bool
	}{
		{"known length", strings.Repeat("a", 10), 10, 10, 10, nil, false},
		{"known length at the limit", strings.Repeat("a", limit), limit, limit, limit, nil, false},
		{"unknown length, small", "hello", -1, 5, limit, nil, false},
		{"unknown length, empty", "", -1, 0, limit, nil, false},
		{"unknown length, exactly the limit", strings.Repeat("a", limit), -1, limit, limit, nil, false},
		{"unknown length, one over the limit", strings.Repeat("a", limit+1), -1, 0, 0, nil, true},
		{"unknown length, far over the limit", strings.Repeat("a", 10*limit), -1, 0, 0, nil, true},
		{"declared 10, only 4 arrive", "abcd", 10, 0, 0, io.ErrUnexpectedEOF, false},
		{"declared 10, none arrive", "", 10, 0, 0, io.ErrUnexpectedEOF, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := readBody(httptest.NewRecorder(), io.NopCloser(strings.NewReader(tc.body)), tc.declared, limit)
			var tooBig *http.MaxBytesError
			switch {
			case tc.wantTooBg:
				if !errors.As(err, &tooBig) {
					t.Fatalf("err = %v, want *http.MaxBytesError", err)
				}
				return
			case tc.wantErr != nil:
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want %v", err, tc.wantErr)
				}
				return
			case err != nil:
				t.Fatal(err)
			}
			if len(got) != tc.wantLen || cap(got) != tc.wantCap || string(got) != tc.body {
				t.Errorf("len=%d cap=%d, want len=%d cap=%d (body must arrive unchanged)", len(got), cap(got), tc.wantLen, tc.wantCap)
			}
		})
	}
	t.Run("read errors are returned", func(t *testing.T) {
		boom := errors.New("boom")
		for _, declared := range []int64{-1, 10} {
			if _, err := readBody(httptest.NewRecorder(), &failingBody{data: "abc", err: boom}, declared, limit); !errors.Is(err, boom) {
				t.Errorf("declared=%d: err = %v, want %v", declared, err, boom)
			}
		}
	})
}

func TestBudgetChargesCapacityUntilTheRequestEnds(t *testing.T) {
	const limit = 1000
	entered := make(chan struct{}, 4)
	release := make(chan struct{})
	up := newStub(t, "up", func(w http.ResponseWriter, r *http.Request) {
		entered <- struct{}{}
		<-release
	})
	// Registered after the stub, so it runs before the stub's Close (cleanups are
	// LIFO) and unblocks the handlers Close would otherwise wait for.
	t.Cleanup(func() { close(release) })
	e := start(t, bodyCfg(up.URL, limit))

	// Unknown length: the whole limit is charged although only 5 bytes were sent,
	// and it stays charged while the upstream holds the request.
	c1, err := net.Dial("tcp", e.addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c1.Close()
	io.WriteString(c1, "POST /svc/x HTTP/1.1\r\nHost: x\r\nConnection: close\r\nTransfer-Encoding: chunked\r\n\r\n"+chunk(5))
	eventually(t, "unknown-length reservation", func() bool { return e.gw.budget.inUse() == limit })
	io.WriteString(c1, "0\r\n\r\n")
	<-entered
	if got := e.gw.budget.inUse(); got != limit {
		t.Errorf("while proxied, charged %d, want the full allocated capacity %d", got, limit)
	}

	// Known length: charged exactly the declared size, also while proxied.
	c2, err := net.Dial("tcp", e.addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	io.WriteString(c2, "POST /svc/x HTTP/1.1\r\nHost: x\r\nConnection: close\r\nContent-Length: 40\r\n\r\n"+strings.Repeat("z", 40))
	<-entered
	if got := e.gw.budget.inUse(); got != limit+40 {
		t.Errorf("charged %d, want %d (limit for the chunked request + 40 declared)", got, limit+40)
	}
}

func TestSimultaneousSmallBodiesAndBudgetRecovery(t *testing.T) {
	var inflight atomic.Int64
	release := make(chan struct{})
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(release) }) })
	up := newStub(t, "up", func(w http.ResponseWriter, r *http.Request) {
		inflight.Add(1)
		<-release
		io.WriteString(w, "done")
	})
	t.Cleanup(func() { once.Do(func() { close(release) }) }) // after the stub: runs before its Close
	cfg := bodyCfg(up.URL, 100)
	cfg.Proxy.MaxBufferedBodyBytes = 500
	e := start(t, cfg)

	post := func(body string) (int, string) {
		resp, err := client().Post(e.url("/svc/x"), "text/plain", strings.NewReader(body))
		if err != nil {
			return 0, err.Error()
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}

	// 1. Twenty small bodies at once fit comfortably (20 x 10 = 200 of 500).
	var wg sync.WaitGroup
	codes := make(chan int, 64)
	for i := range 20 {
		wg.Go(func() { c, _ := post(fmt.Sprintf("small-%02d!!", i)); codes <- c })
	}
	eventually(t, "20 requests held at the upstream", func() bool { return inflight.Load() == 20 })
	if got := e.gw.budget.inUse(); got != 200 {
		t.Errorf("charged %d, want 200", got)
	}
	once.Do(func() { close(release) })
	wg.Wait()
	close(codes)
	for c := range codes {
		if c != 200 {
			t.Errorf("small body got %d, want 200", c)
		}
	}
	// Every body arrived intact and exactly once.
	seenBodies := map[string]bool{}
	up.mu.Lock()
	for _, r := range up.reqs {
		seenBodies[r.Body] = true
	}
	up.mu.Unlock()
	for i := range 20 {
		if !seenBodies[fmt.Sprintf("small-%02d!!", i)] {
			t.Errorf("body %d did not arrive", i)
		}
	}
	eventually(t, "budget recovery", func() bool { return e.gw.budget.inUse() == 0 })
}

func TestBudgetExhaustionAndRecovery(t *testing.T) {
	var inflight atomic.Int64
	release := make(chan struct{})
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(release) }) })
	up := newStub(t, "up", func(w http.ResponseWriter, r *http.Request) {
		inflight.Add(1)
		<-release
	})
	t.Cleanup(func() { once.Do(func() { close(release) }) }) // after the stub: runs before its Close
	cfg := bodyCfg(up.URL, 100)
	cfg.Proxy.MaxBufferedBodyBytes = 500 // five 100-byte bodies
	e := start(t, cfg)

	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() {
			resp, err := client().Post(e.url("/svc/x"), "text/plain", strings.NewReader(strings.Repeat("h", 100)))
			if err == nil {
				resp.Body.Close()
			}
		})
	}
	eventually(t, "budget filled", func() bool { return inflight.Load() == 5 && e.gw.budget.inUse() == 500 })

	// Full: a tiny fixed-length body and an unknown-length body are both refused,
	// and neither reaches the upstream.
	before := up.hits()
	resp, err := client().Post(e.url("/svc/y"), "text/plain", strings.NewReader("x"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") == "" {
		t.Errorf("fixed-length: status %d Retry-After %q, want 503 + Retry-After", resp.StatusCode, resp.Header.Get("Retry-After"))
	}
	if r2, _ := raw(t, e.addr, "POST /svc/y HTTP/1.1\r\nHost: x\r\nConnection: close\r\nTransfer-Encoding: chunked\r\n\r\n"+chunk(1)+"0\r\n\r\n"); r2.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("unknown-length: status %d, want 503", r2.StatusCode)
	}
	if up.hits() != before {
		t.Error("a request refused for capacity reached the upstream")
	}
	once.Do(func() { close(release) })
	wg.Wait()
	eventually(t, "budget recovery", func() bool { return e.gw.budget.inUse() == 0 })

	// Recovered: the same requests now succeed.
	resp, err = client().Post(e.url("/svc/y"), "text/plain", strings.NewReader("x"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Errorf("after recovery: status %d, want 200", resp.StatusCode)
	}
	if r2, _ := raw(t, e.addr, "POST /svc/y HTTP/1.1\r\nHost: x\r\nConnection: close\r\nTransfer-Encoding: chunked\r\n\r\n"+chunk(1)+"0\r\n\r\n"); r2.StatusCode != 200 {
		t.Errorf("after recovery, unknown-length: status %d, want 200", r2.StatusCode)
	}
}

func TestBudgetReleasedWhenTheClientDisappearsMidBody(t *testing.T) {
	up := newStub(t, "up", nil)
	e := start(t, bodyCfg(up.URL, 100))
	for _, headers := range []string{"Content-Length: 50\r\n", "Transfer-Encoding: chunked\r\n"} {
		c, err := net.Dial("tcp", e.addr)
		if err != nil {
			t.Fatal(err)
		}
		io.WriteString(c, "POST /svc/x HTTP/1.1\r\nHost: x\r\nConnection: close\r\n"+headers+"\r\n"+"abc")
		eventually(t, "reservation", func() bool { return e.gw.budget.inUse() > 0 })
		c.Close() // vanishes mid-body
		eventually(t, "release after disconnect ("+strings.TrimSpace(headers)+")", func() bool { return e.gw.budget.inUse() == 0 })
	}
	if up.hits() != 0 {
		t.Error("a partial body reached the upstream")
	}
}

// ---- request trailers ----

func TestRequestTrailersAreRejected(t *testing.T) {
	up := newStub(t, "up", nil)
	e := start(t, bodyCfg(up.URL, 1024))

	cases := map[string]string{
		"undeclared trailer smuggling X-Forwarded-For": "Transfer-Encoding: chunked\r\n\r\n3\r\nabc\r\n0\r\nX-Forwarded-For: 6.6.6.6\r\n\r\n",
		"declared trailer smuggling X-Forwarded-For":   "Transfer-Encoding: chunked\r\nTrailer: X-Forwarded-For\r\n\r\n3\r\nabc\r\n0\r\nX-Forwarded-For: 6.6.6.6\r\n\r\n",
		"declared trailer smuggling X-Real-IP":         "Transfer-Encoding: chunked\r\nTrailer: X-Real-IP\r\n\r\n3\r\nabc\r\n0\r\nX-Real-IP: 6.6.6.6\r\n\r\n",
		"declared but never sent":                      "Transfer-Encoding: chunked\r\nTrailer: X-Checksum\r\n\r\n3\r\nabc\r\n0\r\n\r\n",
		"underscore spelling":                          "Transfer-Encoding: chunked\r\n\r\n3\r\nabc\r\n0\r\nX_Forwarded_For: 6.6.6.6\r\n\r\n",
		"empty chunked body with a trailer":            "Transfer-Encoding: chunked\r\n\r\n0\r\nX-Forwarded-For: 6.6.6.6\r\n\r\n",
		"Trailer header on a fixed-length request":     "Content-Length: 3\r\nTrailer: X-Forwarded-For\r\n\r\nabc",
		"Trailer header on a bodiless request":         "Trailer: X-Forwarded-For\r\n\r\n",
	}
	for name, rest := range cases {
		resp, body := raw(t, e.addr, "POST /svc/x HTTP/1.1\r\nHost: x\r\nConnection: close\r\n"+rest)
		if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "trailers are not supported") {
			t.Errorf("%s: status %d %q, want 400 naming trailers", name, resp.StatusCode, strings.TrimSpace(body))
		}
	}
	if up.hits() != 0 {
		t.Errorf("a request with trailers reached the upstream (%d hits)", up.hits())
	}
	eventually(t, "budget release", func() bool { return e.gw.budget.inUse() == 0 })

	// Ordinary chunked and fixed-length bodies are unaffected, and the upstream
	// sees only the gateway's own forwarding headers.
	for _, rest := range []string{"Transfer-Encoding: chunked\r\n\r\n3\r\nabc\r\n0\r\n\r\n", "Content-Length: 3\r\n\r\nabc"} {
		resp, _ := raw(t, e.addr, "POST /svc/x HTTP/1.1\r\nHost: x\r\nConnection: close\r\n"+rest)
		if resp.StatusCode != 200 {
			t.Fatalf("plain body: status %d", resp.StatusCode)
		}
		h := up.last().Header
		if got := h.Values("X-Forwarded-For"); len(got) != 1 || got[0] != "127.0.0.1" || h.Get("Trailer") != "" || h.Get("X-Real-Ip") != "" {
			t.Errorf("upstream headers after a plain body: %v", h)
		}
	}
}

// ---- error classification and log safety ----

const marker = "SECRET-MARKER-123"

// allowedLogKeys are the only fields a gateway failure line may carry.
var allowedLogKeys = map[string]bool{"time": true, "level": true, "msg": true, "route": true, "upstream": true, "method": true, "status": true, "class": true}

// assertSafeLogs fails if any log line has a field outside the allow-list or
// contains the marker or any raw transport wording.
func assertSafeLogs(t *testing.T, logs string) {
	t.Helper()
	for _, line := range strings.Split(strings.TrimSpace(logs), "\n") {
		if line == "" {
			continue
		}
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Errorf("log line is not JSON: %q", line)
			continue
		}
		for k := range rec {
			if !allowedLogKeys[k] {
				t.Errorf("log line has unexpected field %q (raw values must not be logged): %s", k, line)
			}
		}
		for _, leak := range []string{marker, "malformed HTTP", "transport connection broken", "unexpected EOF", "dial tcp", "127.0.0.1:"} {
			if strings.Contains(line, leak) {
				t.Errorf("log line leaks %q: %s", leak, line)
			}
		}
	}
}

// rawUpstream answers every connection with the given bytes, then closes it.
func rawUpstream(t *testing.T, reply string) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(wait))
				_, _ = bufio.NewReader(c).ReadString('\n')
				io.WriteString(c, reply)
				time.Sleep(20 * time.Millisecond)
			}()
		}
	}()
	return "http://" + l.Addr().String()
}

func TestMalformedUpstreamResponsesDoNotLeakIntoBodiesOrLogs(t *testing.T) {
	replies := map[string]string{
		"status code":      "HTTP/1.1 " + marker + " OK\r\nContent-Length: 0\r\n\r\n",
		"http version":     marker + "/9 200 OK\r\n\r\n",
		"status line junk": marker + marker + "\r\n\r\n",
		"non-numeric code": "HTTP/1.1 2" + marker + " OK\r\n\r\n",
	}
	for name, reply := range replies {
		t.Run(name, func(t *testing.T) {
			e := start(t, baseCfg(map[string]string{"up": rawUpstream(t, reply)}, rt("/svc", "up", true)))
			resp, body := raw(t, e.addr, req("GET", "/svc/x?token=querysecret", "Authorization: Bearer topsecret"))
			if resp.StatusCode != http.StatusBadGateway || body != "bad gateway\n" {
				t.Errorf("status %d body %q, want 502 and the fixed phrase", resp.StatusCode, body)
			}
			if strings.Contains(body, marker) {
				t.Errorf("client body leaks the marker: %q", body)
			}
			logs := e.logs.String()
			if !strings.Contains(logs, `"msg":"upstream request failed"`) || !strings.Contains(logs, `"class":"malformed_response"`) {
				t.Errorf("want a classified failure line, got:\n%s", logs)
			}
			for _, secret := range []string{"querysecret", "topsecret"} {
				if strings.Contains(logs, secret) {
					t.Errorf("log leaks %q", secret)
				}
			}
			assertSafeLogs(t, logs)
		})
	}
}

// The raw error never reaches the log, whatever it contains, because the handler
// logs only the class. This feeds it errors that carry the marker directly.
func TestErrorHandlerLogsOnlyTheClass(t *testing.T) {
	e := start(t, baseCfg(map[string]string{"up": "http://127.0.0.1:1"}, rt("/svc", "up", true)))
	h := e.gw.errorHandler(e.gw.routes[0])
	for _, err := range []error{
		errors.New(marker),
		fmt.Errorf("wrapped: %w", errors.New("net/http: HTTP/1.x transport connection broken: malformed HTTP status code \""+marker+"\"")),
		&net.OpError{Op: "dial", Net: "tcp", Err: errors.New(marker)},
		context.DeadlineExceeded,
	} {
		rec := httptest.NewRecorder()
		h(rec, httptest.NewRequest("GET", "/svc/x", nil), err)
		if strings.Contains(rec.Body.String(), marker) {
			t.Errorf("response body leaks the marker: %q", rec.Body)
		}
	}
	logs := e.logs.String()
	if strings.Contains(logs, marker) {
		t.Errorf("log leaks the marker:\n%s", logs)
	}
	assertSafeLogs(t, logs)
}

func TestResponseCopyFailureIsLoggedWithoutRawText(t *testing.T) {
	for _, chunked := range []bool{true, false} {
		up := dyingUpstream(t, chunked)
		e := start(t, baseCfg(map[string]string{"up": up.URL}, rt("/svc", "up", true)))
		if resp, err := client().Get(e.url("/svc/x")); err == nil {
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		}
		eventually(t, "copy failure log", func() bool { return strings.Contains(e.logs.String(), `"msg":"response copy failed"`) })
		logs := e.logs.String()
		if !strings.Contains(logs, `"class":"connection_closed"`) || !strings.Contains(logs, `"status":200`) {
			t.Errorf("chunked=%v: want class connection_closed and the committed status 200, got:\n%s", chunked, logs)
		}
		assertSafeLogs(t, logs)
	}

	// A body read error that carries the marker cannot reach the log.
	e := start(t, baseCfg(map[string]string{"up": "http://127.0.0.1:1"}, rt("/svc", "up", true)))
	res := &http.Response{StatusCode: 200, Body: &failingBody{data: "x", err: errors.New(marker)}, Request: httptest.NewRequest("GET", "/", nil)}
	_ = e.gw.trackBody(e.gw.routes[0])(res)
	io.Copy(io.Discard, res.Body)
	if logs := e.logs.String(); strings.Contains(logs, marker) || !strings.Contains(logs, `"msg":"response copy failed"`) {
		t.Errorf("want a classified copy-failure line without the marker, got:\n%s", logs)
	}
}

// ReverseProxy's own logger embeds raw error text, so it must go nowhere.
func TestReverseProxyErrorLogIsDiscarded(t *testing.T) {
	e := start(t, baseCfg(map[string]string{"up": "http://127.0.0.1:1"}, rt("/svc", "up", true)))
	for _, rt := range e.gw.routes {
		if rt.proxy.ErrorLog == nil || rt.proxy.ErrorLog.Writer() != io.Discard {
			t.Errorf("route %s: ReverseProxy.ErrorLog must write to io.Discard", rt.prefix)
		}
		rt.proxy.ErrorLog.Printf("httputil: ReverseProxy read error during body copy: %s", marker)
	}
	if got := e.logs.String(); got != "" {
		t.Errorf("ReverseProxy.ErrorLog output reached the structured log: %q", got)
	}
}

func TestClassify(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want string
	}{
		{"deadline", context.DeadlineExceeded, classTimeout},
		{"wrapped deadline", fmt.Errorf("x: %w", context.DeadlineExceeded), classTimeout},
		{"os deadline", os.ErrDeadlineExceeded, classTimeout},
		{"net timeout", &net.OpError{Op: "read", Err: os.ErrDeadlineExceeded}, classTimeout},
		{"refused", &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}, classConnect},
		{"unknown authority", x509.UnknownAuthorityError{}, classTLS},
		{"hostname", x509.HostnameError{Certificate: &x509.Certificate{}, Host: "h"}, classTLS},
		{"cert verification", &tls.CertificateVerificationError{Err: x509.UnknownAuthorityError{}}, classTLS},
		{"tls alert text", errors.New("remote error: tls: bad certificate"), classTLS},
		{"http to https", errors.New("http: server gave HTTP response to HTTPS client"), classTLS},
		{"malformed status", errors.New("net/http: HTTP/1.x transport connection broken: malformed HTTP status code \"x\""), classMalformed},
		{"malformed header", errors.New("malformed MIME header line: x"), classMalformed},
		{"oversized headers", errors.New("net/http: server response headers exceeded 262144 bytes; aborted"), classMalformed},
		{"eof", io.EOF, classConnClosed},
		{"unexpected eof", io.ErrUnexpectedEOF, classConnClosed},
		{"reset", &net.OpError{Op: "read", Err: syscall.ECONNRESET}, classConnClosed},
		{"idle closed", errors.New("http: server closed idle connection"), classConnClosed},
		{"other", errors.New("something else entirely"), classUpstream},
	}
	for _, tc := range tests {
		if got := classify(tc.err); got != tc.want {
			t.Errorf("%s: classify = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestLogMethodIsAllowListed(t *testing.T) {
	dead := deadPort(t)
	e := start(t, baseCfg(map[string]string{"dead": dead}, rt("/svc", "dead", true)))
	resp, _ := raw(t, e.addr, "SECRETMETHOD /svc/x HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n")
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if logs := e.logs.String(); strings.Contains(logs, "SECRETMETHOD") || !strings.Contains(logs, `"method":"OTHER"`) {
		t.Errorf("client-controlled method must be logged as OTHER:\n%s", logs)
	}
}
