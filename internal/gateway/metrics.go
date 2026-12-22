package gateway

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/akshat3021/GateFlow/internal/config"
)

// The writer observes final status without buffering or suppressing 1xx responses.
type observedWriter struct {
	http.ResponseWriter
	status int
}

func (w *observedWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *observedWriter) WriteHeader(status int) {
	w.ResponseWriter.WriteHeader(status)
	if w.status == 0 && (status >= 200 || status == 101) {
		w.status = status
	}
}

func (w *observedWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(p)
}

func (w *observedWriter) FlushError() error {
	err := http.NewResponseController(w.ResponseWriter).Flush()
	if err == nil && w.status == 0 {
		w.status = http.StatusOK
	}
	return err
}

type observation struct {
	route, upstream string
}

func statusClass(status int, completed bool) string {
	if !completed {
		return "aborted"
	}
	switch status / 100 {
	case 2:
		return "2xx"
	case 3:
		return "3xx"
	case 4:
		return "4xx"
	case 5:
		return "5xx"
	default:
		return "other"
	}
}

func outcomes() [6]string { return [6]string{"2xx", "3xx", "4xx", "5xx", "other", "aborted"} }

func latencyBounds() [8]float64 {
	return [8]float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.5, 1, 5}
}

type requestStats struct {
	counts  [6]uint64
	buckets [8]uint64
	count   uint64
	sum     float64
	active  int64
}

func (s *requestStats) record(outcome string, elapsed time.Duration) {
	for i, label := range outcomes() {
		if outcome == label {
			s.counts[i]++
			break
		}
	}
	seconds := elapsed.Seconds()
	for i, bound := range latencyBounds() {
		if seconds <= bound {
			s.buckets[i]++
		}
	}
	s.count++
	s.sum += seconds
}

// All series are initialized from configuration. No client data becomes a key.
type metrics struct {
	mu        sync.Mutex
	startedAt time.Time
	active    int64
	routes    map[string]requestStats
	upstreams map[string]requestStats
}

func newMetrics(cfg config.Config) *metrics {
	m := &metrics{startedAt: time.Now(), routes: make(map[string]requestStats), upstreams: make(map[string]requestStats)}
	m.routes["unmatched"] = requestStats{}
	m.routes["/healthz"] = requestStats{}
	for _, r := range cfg.Routes {
		m.routes[r.PathPrefix] = requestStats{}
	}
	for _, u := range cfg.Upstreams {
		m.upstreams[u.Name] = requestStats{}
	}
	return m
}

func (m *metrics) begin() {
	m.mu.Lock()
	m.active++
	m.mu.Unlock()
}

func (m *metrics) selectUpstream(name string) {
	m.mu.Lock()
	s := m.upstreams[name]
	s.active++
	m.upstreams[name] = s
	m.mu.Unlock()
}

func (m *metrics) finish(o *observation, outcome string, elapsed time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.active--
	s := m.routes[o.route]
	s.record(outcome, elapsed)
	m.routes[o.route] = s
	if o.upstream != "" {
		s = m.upstreams[o.upstream]
		s.active--
		s.record(outcome, elapsed)
		m.upstreams[o.upstream] = s
	}
}

// Copy traffic state under one lock; rendering does not block requests.
func (m *metrics) snapshot() (time.Time, int64, map[string]requestStats, map[string]requestStats) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return time.Now(), m.active, maps.Clone(m.routes), maps.Clone(m.upstreams)
}

func (g *Gateway) serveMetrics(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if !adminLocalHost(r.Host) {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	if r.Method == http.MethodHead {
		return
	}
	_, active, routes, upstreams := g.metrics.snapshot()

	var b strings.Builder
	fmt.Fprintf(&b, "# TYPE gateflow_requests_in_flight gauge\ngateflow_requests_in_flight %d\n", active)
	fmt.Fprintln(&b, "# TYPE gateflow_requests_total counter")
	for _, name := range slices.Sorted(maps.Keys(routes)) {
		for i, outcome := range outcomes() {
			fmt.Fprintf(&b, "gateflow_requests_total{route=%q,outcome=%q} %d\n", name, outcome, routes[name].counts[i])
		}
	}
	fmt.Fprintln(&b, "# TYPE gateflow_request_duration_seconds histogram")
	for _, name := range slices.Sorted(maps.Keys(routes)) {
		s := routes[name]
		for i, bound := range latencyBounds() {
			fmt.Fprintf(&b, "gateflow_request_duration_seconds_bucket{route=%q,le=%q} %d\n", name, fmt.Sprint(bound), s.buckets[i])
		}
		fmt.Fprintf(&b, "gateflow_request_duration_seconds_bucket{route=%q,le=\"+Inf\"} %d\n", name, s.count)
		fmt.Fprintf(&b, "gateflow_request_duration_seconds_sum{route=%q} %g\ngateflow_request_duration_seconds_count{route=%q} %d\n", name, s.sum, name, s.count)
	}
	fmt.Fprintln(&b, "# TYPE gateflow_upstream_attempts_total counter")
	for _, name := range slices.Sorted(maps.Keys(upstreams)) {
		for i, outcome := range outcomes() {
			fmt.Fprintf(&b, "gateflow_upstream_attempts_total{upstream=%q,outcome=%q} %d\n", name, outcome, upstreams[name].counts[i])
		}
	}
	fmt.Fprintln(&b, "# TYPE gateflow_upstream_in_flight gauge")
	for _, name := range slices.Sorted(maps.Keys(upstreams)) {
		fmt.Fprintf(&b, "gateflow_upstream_in_flight{upstream=%q} %d\n", name, upstreams[name].active)
	}
	fmt.Fprintln(&b, "# TYPE gateflow_pool_member_healthy gauge")
	for _, p := range g.pools {
		p.mu.Lock()
		for _, member := range p.members {
			healthy := 0
			if member.healthy {
				healthy = 1
			}
			fmt.Fprintf(&b, "gateflow_pool_member_healthy{pool=%q,upstream=%q} %d\n", p.name, member.name, healthy)
		}
		p.mu.Unlock()
	}
	fmt.Fprintln(&b, "# TYPE gateflow_circuit_state gauge")
	for _, name := range slices.Sorted(maps.Keys(g.breakers)) {
		br := g.breakers[name]
		br.mu.Lock()
		state := br.state
		br.mu.Unlock()
		for _, label := range []breakerState{breakerClosed, breakerOpen, breakerHalfOpen} {
			value := 0
			if state == label {
				value = 1
			}
			fmt.Fprintf(&b, "gateflow_circuit_state{upstream=%q,state=%q} %d\n", name, label, value)
		}
	}
	_, _ = w.Write([]byte(b.String()))
}
