// Package gateway is GateFlow's request path: it validates the request target,
// answers the reserved health endpoint, matches a configured route and forwards
// the request to a fixed or selected upstream with httputil.ReverseProxy.
//
// Request lifecycle:
//
//	request target validation -> reserved paths -> route match -> upgrade check
//	-> route policy -> bounded body buffering -> selection/reservation -> deadline -> proxy -> release
package gateway

import (
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/akshat3021/GateFlow/internal/config"
)

const (
	healthBody = `{"status":"ok"}` + "\n"

	// Upstream response headers are bounded; the net/http default is 10 MiB.
	maxResponseHeaderBytes = 256 << 10
)

// route is one validated routing rule, immutable after New.
type route struct {
	prefix   string
	segs     []string
	strip    bool
	upstream string
	target   *url.URL
	proxy    *httputil.ReverseProxy
	pool     *pool
	members  []*route
	policy   *routePolicy
	breaker  *breaker
}

// Gateway is an http.Handler with immutable routes and synchronized runtime state.
type Gateway struct {
	routes          []*route // longest prefix first
	transport       *http.Transport
	log             *slog.Logger
	timeout         time.Duration
	maxBody         int64
	budget          *budget
	pools           []*pool
	health          config.HealthCheck
	healthTransport *http.Transport
	lifecycle       sync.Mutex
	cancelHealth    context.CancelFunc
	healthWG        sync.WaitGroup
	closed          bool
	metrics         *metrics
	accessLog       bool
	dashboard       bool
	breakers        map[string]*breaker
}

// New builds a Gateway from validated configuration. It opens no sockets.
func New(cfg config.Config, log *slog.Logger) (*Gateway, error) {
	p := cfg.Proxy
	g := &Gateway{
		transport: newTransport(p),
		log:       log,
		timeout:   p.RequestTimeout.Duration,
		maxBody:   p.MaxRequestBodyBytes,
		budget:    &budget{limit: p.MaxBufferedBodyBytes},
	}
	g.accessLog = cfg.Observability.AccessLog
	g.dashboard = cfg.Observability.Dashboard
	var redis *redisStore
	if cfg.Redis != nil {
		redis = newRedisStore(*cfg.Redis)
	}
	if cfg.Observability.Metrics {
		g.metrics = newMetrics(cfg)
	}
	targets := make(map[string]*url.URL, len(cfg.Upstreams))
	breakers := make(map[string]*breaker)
	for _, u := range cfg.Upstreams {
		t, err := config.ParseUpstreamURL(u.URL)
		if err != nil {
			return nil, fmt.Errorf("upstream %q: %w", u.Name, err)
		}
		targets[u.Name] = t
		if u.CircuitBreaker != nil {
			breakers[u.Name] = newBreaker(u.Name, *u.CircuitBreaker, log)
		}
	}
	g.breakers = breakers
	pools := make(map[string]*pool, len(cfg.UpstreamPools))
	for _, spec := range cfg.UpstreamPools {
		p := &pool{name: spec.Name, algorithm: spec.Algorithm}
		for _, name := range spec.Upstreams {
			t, ok := targets[name]
			if !ok {
				return nil, fmt.Errorf("pool %q: unknown upstream %q", spec.Name, name)
			}
			p.members = append(p.members, member{name: name, target: t, breaker: breakers[name]})
		}
		pools[spec.Name] = p
		g.pools = append(g.pools, p)
	}
	if len(g.pools) > 0 {
		g.health = cfg.HealthCheck
		probePolicy := cfg.Proxy
		probePolicy.DialTimeout = cfg.HealthCheck.Timeout
		probePolicy.TLSHandshakeTimeout = cfg.HealthCheck.Timeout
		probePolicy.ResponseHeaderTimeout = cfg.HealthCheck.Timeout
		// The maximum number of simultaneous probes is bounded by the
		// membership limit. They cannot queue behind user requests.
		probePolicy.MaxConnsPerHost = 256
		g.healthTransport = newTransport(probePolicy)
		g.healthTransport.DisableKeepAlives = true
	}
	for _, r := range cfg.Routes {
		rt := &route{
			prefix: r.PathPrefix,
			segs:   strings.Split(r.PathPrefix[1:], "/"),
			strip:  r.StripPrefix,
		}
		policy, err := newRoutePolicy(r)
		if err != nil {
			return nil, fmt.Errorf("route %q: %w", r.PathPrefix, err)
		}
		if r.RateLimit != nil && r.RateLimit.Backend == "redis" {
			if redis == nil {
				return nil, errors.New("redis rate-limit backend requires a store")
			}
			policy.redis = newRedisLimiter(redis, r)
		}
		rt.policy = policy
		if r.UpstreamPool != "" {
			p, ok := pools[r.UpstreamPool]
			if !ok {
				return nil, fmt.Errorf("route %q: unknown pool %q", r.PathPrefix, r.UpstreamPool)
			}
			rt.pool = p
			for _, m := range p.members {
				leaf := &route{prefix: rt.prefix, segs: rt.segs, strip: rt.strip, upstream: m.name, target: m.target}
				leaf.proxy = g.newProxy(leaf)
				rt.members = append(rt.members, leaf)
			}
		} else {
			t, ok := targets[r.Upstream]
			if !ok {
				return nil, fmt.Errorf("route %q: unknown upstream %q", r.PathPrefix, r.Upstream)
			}
			rt.upstream, rt.target = r.Upstream, t
			rt.breaker = breakers[r.Upstream]
			rt.proxy = g.newProxy(rt)
		}
		g.routes = append(g.routes, rt)
	}
	// Longest prefix first, so the first match is the longest match. Prefixes are
	// unique, so the order is total and the result deterministic.
	slices.SortFunc(g.routes, func(a, b *route) int {
		return cmp.Or(cmp.Compare(len(b.segs), len(a.segs)), cmp.Compare(a.prefix, b.prefix))
	})
	return g, nil
}

// Close joins health workers and releases idle connections. Active proxy
// requests end with their own context (see server.Serve).
func (g *Gateway) Close() {
	g.lifecycle.Lock()
	defer g.lifecycle.Unlock()
	g.closed = true
	if g.cancelHealth != nil {
		g.cancelHealth()
		g.healthWG.Wait()
	}
	if g.healthTransport != nil {
		g.healthTransport.CloseIdleConnections()
	}
	g.transport.CloseIdleConnections()
}

// newTransport builds the transport policy shared by routes and probes. Every limit is
// explicit. It never reads HTTP_PROXY, never negotiates HTTP/2 with upstreams
// and never compresses or decompresses on the client's behalf, so the gateway
// stays transparent. Go's transport does not follow redirects here: ReverseProxy
// calls it directly, so a 3xx is passed to the client as the upstream sent it.
func newTransport(p config.Proxy) *http.Transport {
	dialer := &net.Dialer{Timeout: p.DialTimeout.Duration, KeepAlive: 30 * time.Second}
	return &http.Transport{
		Proxy:                  nil,
		DialContext:            dialer.DialContext,
		TLSClientConfig:        &tls.Config{MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout:    p.TLSHandshakeTimeout.Duration,
		ResponseHeaderTimeout:  p.ResponseHeaderTimeout.Duration,
		IdleConnTimeout:        p.IdleConnTimeout.Duration,
		MaxIdleConns:           p.MaxIdleConns,
		MaxIdleConnsPerHost:    p.MaxIdleConnsPerHost,
		MaxConnsPerHost:        p.MaxConnsPerHost,
		MaxResponseHeaderBytes: maxResponseHeaderBytes,
		DisableCompression:     true,
		ForceAttemptHTTP2:      false,
	}
}

// ServeHTTP dispatches without http.ServeMux on purpose: the mux redirects
// requests whose path it considers unclean, and the gateway must reject them
// instead of normalizing them.
func (g *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if g.dashboard && g.metrics != nil && g.serveDashboard(w, r) {
		return
	}
	if g.metrics != nil && r.RequestURI == "/_gateflow/metrics" {
		g.serveMetrics(w, r)
		return
	}
	if g.metrics == nil && !g.accessLog {
		g.dispatch(w, r, nil)
		return
	}
	o := &observation{route: "unmatched"}
	rw := &observedWriter{ResponseWriter: w}
	start := time.Now()
	if g.metrics != nil {
		g.metrics.begin()
	}
	completed := false
	defer func() {
		elapsed := time.Since(start)
		status := rw.status
		if status == 0 && completed {
			status = http.StatusOK
		}
		outcome := statusClass(status, completed)
		if g.metrics != nil {
			g.metrics.finish(o, outcome, elapsed)
		}
		if g.accessLog && g.log != nil {
			g.log.Info("request complete", "route", o.route, "upstream", o.upstream,
				"method", safeMethod(r.Method), "status", status, "outcome", outcome,
				"duration_ms", float64(elapsed)/float64(time.Millisecond))
		}
	}()
	g.dispatch(rw, r, o)
	completed = true
}

func (g *Gateway) dispatch(w http.ResponseWriter, r *http.Request, o *observation) {
	// Only origin-form targets ("/path?query") are served. CONNECT, absolute-form
	// ("GET http://host/") and asterisk-form ("OPTIONS *") are proxy request forms.
	if r.Method == http.MethodConnect || !strings.HasPrefix(r.RequestURI, "/") {
		http.Error(w, "bad request: "+errTargetForm.Error(), http.StatusBadRequest)
		return
	}
	t, err := parseTarget(r.RequestURI)
	if err != nil {
		http.Error(w, "bad request: "+err.Error(), http.StatusBadRequest)
		return
	}

	switch t.segs[0] {
	case "healthz":
		if len(t.segs) == 1 {
			if o != nil {
				o.route = "/healthz"
			}
			healthz(w, r)
			return
		}
		http.NotFound(w, r)
		return
	case "_gateflow":
		http.NotFound(w, r)
		return
	}

	rt := g.match(t.segs)
	if rt == nil {
		http.NotFound(w, r)
		return
	}
	if o != nil {
		o.route = rt.prefix
	}
	if isUpgrade(r) {
		http.Error(w, "protocol upgrades are not supported", http.StatusNotImplemented)
		return
	}
	if rt.policy != nil && !rt.policy.admit(w, r) {
		return
	}
	g.forward(w, r, rt, t, o)
}

// match returns the route with the longest prefix of segs, or nil.
func (g *Gateway) match(segs []string) *route {
	for _, rt := range g.routes {
		if hasPrefix(segs, rt.segs) {
			return rt
		}
	}
	return nil
}

// healthz reports process liveness only; it says nothing about upstreams.
func healthz(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "application/json")
	h.Set("Cache-Control", "no-store")
	_, _ = io.WriteString(w, healthBody)
}

// isUpgrade reports whether the client asked to switch protocols (WebSocket,
// h2c). ReverseProxy would tunnel it, so the gateway refuses instead.
func isUpgrade(r *http.Request) bool {
	if r.Header.Get("Upgrade") != "" {
		return true
	}
	for _, v := range r.Header.Values("Connection") {
		for _, tok := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(tok), "upgrade") {
				return true
			}
		}
	}
	return false
}

type forwardKey struct{}

// forwardPath carries the validated upstream path from ServeHTTP to Rewrite.
type forwardPath struct{ raw, decoded string }

// forward applies the body policy and the request deadline, then hands the
// request to the route's ReverseProxy.
func (g *Gateway) forward(w http.ResponseWriter, r *http.Request, rt *route, t target, o *observation) {
	release, ok := g.bufferBody(w, r)
	if !ok {
		return
	}
	defer release()
	var attempt *breakerAttempt
	if rt.pool != nil {
		i, done, selected, ok := rt.pool.acquire()
		if !ok {
			message := "no healthy upstream"
			for i := range rt.pool.members {
				if rt.pool.members[i].breaker != nil {
					message = "no eligible upstream"
					break
				}
			}
			http.Error(w, message, http.StatusServiceUnavailable)
			return
		}
		defer done()
		attempt = selected
		rt = rt.members[i]
	} else {
		var ok bool
		attempt, ok = rt.breaker.acquire()
		if !ok {
			http.Error(w, "upstream temporarily unavailable", http.StatusServiceUnavailable)
			return
		}
	}
	if attempt != nil {
		defer attempt.finish()
	}

	if o != nil {
		o.upstream = rt.upstream
		if g.metrics != nil {
			g.metrics.selectUpstream(o.upstream)
		}
	}

	// The deadline covers only the upstream phase. Body reading is bounded by
	// the server's read_timeout; config validation keeps read_timeout +
	// request_timeout below write_timeout so the 504 can still be written.
	ctx, cancel := context.WithTimeout(r.Context(), g.timeout)
	defer cancel()
	raw, decoded := t.forwardPath(rt.strip, len(rt.segs))
	ctx = context.WithValue(ctx, forwardKey{}, forwardPath{raw, decoded})
	if attempt != nil {
		ctx = context.WithValue(ctx, breakerAttemptKey{}, attempt)
	}
	rt.proxy.ServeHTTP(w, r.WithContext(ctx))
}

// errTrailers is the client-visible reason for rejecting request trailers.
const errTrailers = "bad request: request trailers are not supported"

// bufferBody reads the whole request body, within the limit, before anything is
// sent upstream. An oversized request therefore gets 413 with no upstream side
// effect, at the cost of memory and latency.
//
// Memory accounting: the body buffer is allocated once, at exactly the size
// reserved from the budget (the declared Content-Length, or the full limit when
// the length is unknown), so the bytes charged equal the capacity allocated and
// stay charged until the request ends. There is no growth and no transient
// second buffer. When the budget cannot cover the reservation the request gets
// 503. The budget bounds the body buffers of requests in flight; it does not
// bound the process heap (see readBody and ARCHITECTURE.md 2.7).
//
// Request trailers are rejected: the body is forwarded with a plain
// Content-Length, which cannot carry them, and silently dropping data the
// client sent would hide the problem. On ok the returned func releases the
// reservation.
func (g *Gateway) bufferBody(w http.ResponseWriter, r *http.Request) (release func(), ok bool) {
	// A declared trailer shows up in r.Trailer (chunked) or stays in the header
	// (not chunked); both are refused before any body is read.
	if _, declared := r.Header["Trailer"]; declared || len(r.Trailer) > 0 {
		http.Error(w, errTrailers, http.StatusBadRequest)
		return nil, false
	}
	if r.Body == nil || r.Body == http.NoBody {
		return func() {}, true
	}
	if r.ContentLength > g.maxBody {
		http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
		return nil, false
	}
	reserved := g.maxBody
	if r.ContentLength >= 0 {
		reserved = r.ContentLength
	}
	if !g.budget.tryReserve(reserved) {
		w.Header().Set("Retry-After", "1")
		http.Error(w, "gateway is at capacity", http.StatusServiceUnavailable)
		return nil, false
	}
	data, err := readBody(w, r.Body, r.ContentLength, g.maxBody)
	if err != nil {
		g.budget.release(reserved)
		var tooBig *http.MaxBytesError
		var netErr net.Error
		switch {
		case errors.As(err, &tooBig):
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
		case errors.As(err, &netErr) && netErr.Timeout():
			http.Error(w, "request body timed out", http.StatusRequestTimeout)
		default:
			http.Error(w, "bad request: incomplete request body", http.StatusBadRequest)
		}
		return nil, false
	}
	// Go merges every trailer a chunked body carries into r.Trailer once the body
	// has been read to its end, declared or not.
	if len(r.Trailer) > 0 {
		g.budget.release(reserved)
		http.Error(w, errTrailers, http.StatusBadRequest)
		return nil, false
	}
	r.Body = io.NopCloser(bytes.NewReader(data))
	r.ContentLength = int64(len(data))
	r.TransferEncoding = nil // upstream gets a plain Content-Length, not chunked
	r.Trailer = nil
	return func() { g.budget.release(reserved) }, true
}

// readBody reads a request body into a buffer allocated once: declared bytes
// when the length is known, limit bytes when it is not. It returns exactly the
// bytes sent. A body longer than limit fails with *http.MaxBytesError; a body
// shorter than its declared length fails with io.ErrUnexpectedEOF. The only
// other allocations are small, constant-size per-request structures (the
// MaxBytesReader and a one-byte probe), which are not charged to the budget.
func readBody(w http.ResponseWriter, body io.ReadCloser, declared, limit int64) ([]byte, error) {
	size := limit
	if declared >= 0 {
		size = declared
	}
	buf := make([]byte, size)
	// Preserve net/http's private MaxBytesReader connection-close hook.
	if observed, ok := w.(*observedWriter); ok {
		w = observed.ResponseWriter
	}
	limited := http.MaxBytesReader(w, body, limit)
	// Read directly so a clean EOF from the HTTP body is distinguishable from
	// an underlying ErrUnexpectedEOF. ReadFull would conflate the two for a
	// short unknown-length body and discard errors returned with a full buffer.
	var probe [1]byte
	n, emptyReads := 0, 0
	for {
		if declared >= 0 && n == len(buf) {
			return buf, nil
		}
		dst := buf[n:]
		if len(dst) == 0 {
			// Unknown-length body at the limit: require a clean end of body.
			dst = probe[:]
		}
		m, err := limited.Read(dst)
		if err != nil && err != io.EOF {
			return nil, err
		}
		if n == len(buf) && m > 0 {
			return nil, &http.MaxBytesError{Limit: limit}
		}
		n += m
		if err == io.EOF {
			if declared >= 0 && n != len(buf) {
				return nil, io.ErrUnexpectedEOF
			}
			return buf[:n], nil
		}
		if m == 0 {
			emptyReads++
			if emptyReads >= 100 {
				return nil, io.ErrNoProgress
			}
		} else {
			emptyReads = 0
		}
	}
}

// budget bounds the bytes charged to request-body buffers across all requests.
type budget struct {
	mu          sync.Mutex
	used, limit int64
}

func (b *budget) tryReserve(n int64) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if n > b.limit-b.used { // written to be overflow-safe
		return false
	}
	b.used += n
	return true
}

func (b *budget) release(n int64) {
	b.mu.Lock()
	b.used -= n
	b.mu.Unlock()
}

func (b *budget) inUse() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.used
}
