package gateway

import (
	"embed"
	"encoding/json"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"time"
)

//go:embed dashboard/index.html dashboard/style.css dashboard/app.js
var dashboardAssets embed.FS

type dashboardTraffic struct {
	Name       string            `json:"name"`
	Outcomes   map[string]uint64 `json:"outcomes"`
	Count      uint64            `json:"count"`
	SumSeconds float64           `json:"sum_seconds"`
	Buckets    [8]uint64         `json:"buckets"`
	Active     int64             `json:"active"`
}

type dashboardMember struct {
	Pool     string `json:"pool"`
	Upstream string `json:"upstream"`
	Healthy  bool   `json:"healthy"`
}

type dashboardSnapshot struct {
	StartedAt time.Time               `json:"started_at"`
	SampledAt time.Time               `json:"sampled_at"`
	Active    int64                   `json:"active"`
	Bounds    [8]float64              `json:"latency_bounds_seconds"`
	Routes    []dashboardTraffic      `json:"routes"`
	Upstreams []dashboardTraffic      `json:"upstreams"`
	Members   []dashboardMember       `json:"members"`
	Circuits  map[string]breakerState `json:"circuits"`
}

func dashboardRows(stats map[string]requestStats) []dashboardTraffic {
	rows := make([]dashboardTraffic, 0, len(stats))
	for _, name := range slices.Sorted(maps.Keys(stats)) {
		s := stats[name]
		counts := make(map[string]uint64, len(outcomes()))
		for i, outcome := range outcomes() {
			counts[outcome] = s.counts[i]
		}
		rows = append(rows, dashboardTraffic{
			Name: name, Outcomes: counts, Count: s.count, SumSeconds: s.sum,
			Buckets: s.buckets, Active: s.active,
		})
	}
	return rows
}

func (g *Gateway) dashboardSnapshot() dashboardSnapshot {
	sampled, active, routes, upstreams := g.metrics.snapshot()
	s := dashboardSnapshot{
		StartedAt: g.metrics.startedAt, SampledAt: sampled, Active: active,
		Bounds: latencyBounds(), Routes: dashboardRows(routes), Upstreams: dashboardRows(upstreams),
		Members: []dashboardMember{}, Circuits: make(map[string]breakerState),
	}
	for _, p := range g.pools {
		p.mu.Lock()
		for _, m := range p.members {
			s.Members = append(s.Members, dashboardMember{Pool: p.name, Upstream: m.name, Healthy: m.healthy})
		}
		p.mu.Unlock()
	}
	for name, b := range g.breakers {
		b.mu.Lock()
		s.Circuits[name] = b.state
		b.mu.Unlock()
	}
	return s
}

// The numeric loopback Host restriction also rejects arbitrary DNS hostnames
// that resolve to loopback. This is not authentication.
func dashboardLocalHost(host string) bool {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = host[1 : len(host)-1]
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.IsLoopback()
}

// serveDashboard handles only the exact reserved targets, never routed traffic.
func (g *Gateway) serveDashboard(w http.ResponseWriter, r *http.Request) bool {
	var file, contentType string
	switch r.RequestURI {
	case "/_gateflow/dashboard":
		file, contentType = "dashboard/index.html", "text/html; charset=utf-8"
	case "/_gateflow/dashboard.css":
		file, contentType = "dashboard/style.css", "text/css; charset=utf-8"
	case "/_gateflow/dashboard.js":
		file, contentType = "dashboard/app.js", "text/javascript; charset=utf-8"
	case "/_gateflow/snapshot":
		contentType = "application/json"
	default:
		return false
	}
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
	if !dashboardLocalHost(r.Host) {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return true
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.Set("Allow", "GET, HEAD")
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return true
	}
	h.Set("Content-Type", contentType)
	if r.Method == http.MethodHead {
		return true
	}
	if file != "" {
		data, err := dashboardAssets.ReadFile(file)
		if err != nil {
			http.Error(w, "Dashboard asset unavailable", http.StatusInternalServerError)
			return true
		}
		_, _ = w.Write(data)
		return true
	}
	data, err := json.Marshal(g.dashboardSnapshot())
	if err != nil {
		http.Error(w, "Snapshot unavailable", http.StatusInternalServerError)
		return true
	}
	_, _ = w.Write(data)
	return true
}
