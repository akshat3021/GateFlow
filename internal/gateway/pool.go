package gateway

import (
	"context"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/akshat3021/GateFlow/internal/config"
)

type member struct {
	name    string
	target  *url.URL
	healthy bool
	active  int
	breaker *breaker
}

// pool owns all selection, health and reservation state. A lock makes health
// changes and selection plus reservation linearizable across routes.
type pool struct {
	name      string
	algorithm string
	mu        sync.Mutex
	members   []member
	next      int
}

func (p *pool) acquire() (int, func(), *breakerAttempt, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var rejected map[int]bool
	for {
		best := -1
		for offset := range p.members {
			i := (p.next + offset) % len(p.members)
			m := &p.members[i]
			if !m.healthy || rejected[i] || !m.breaker.available() {
				continue
			}
			if best < 0 || m.active < p.members[best].active {
				best = i
			}
			if p.algorithm == config.RoundRobin {
				break
			}
		}
		if best < 0 {
			return 0, nil, nil, false
		}
		attempt, ok := p.members[best].breaker.acquire()
		if !ok {
			// Another route/pool reserved this upstream after the hint.
			// Exclude it for this selection only, and try another member.
			if rejected == nil {
				rejected = make(map[int]bool)
			}
			rejected[best] = true
			continue
		}
		p.next = (best + 1) % len(p.members)
		p.members[best].active++
		var once sync.Once
		return best, func() {
			once.Do(func() {
				p.mu.Lock()
				p.members[best].active--
				p.mu.Unlock()
			})
		}, attempt, true
	}
}

func (p *pool) setHealth(i int, healthy bool) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	changed := p.members[i].healthy != healthy
	p.members[i].healthy = healthy
	return changed
}

// StartHealthChecks starts probes once, after the listener has opened.
// Close cancels and joins every worker; a closed gateway cannot restart.
func (g *Gateway) StartHealthChecks(ctx context.Context) {
	g.lifecycle.Lock()
	defer g.lifecycle.Unlock()
	if g.closed || g.cancelHealth != nil || len(g.pools) == 0 {
		return
	}
	ctx, g.cancelHealth = context.WithCancel(ctx)
	for _, p := range g.pools {
		for i := range p.members {
			g.healthWG.Add(1)
			go func() {
				defer g.healthWG.Done()
				g.checkMember(ctx, p, i)
			}()
		}
	}
}

func (g *Gateway) checkMember(ctx context.Context, p *pool, i int) {
	m := &p.members[i] // name and target never change
	target := *m.target
	target.Path = g.health.Path
	for ctx.Err() == nil {
		healthy := g.probe(ctx, target.String())
		if ctx.Err() != nil {
			return
		}
		if p.setHealth(i, healthy) {
			g.log.Info("upstream health changed", "pool", p.name, "upstream", m.name, "healthy", healthy)
		}
		// Wait after each completed probe, not after its start. No overlapping
		// checks or bursts of catch-up work after a slow probe.
		timer := time.NewTimer(g.health.Interval.Duration)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (g *Gateway) probe(ctx context.Context, target string) bool {
	ctx, cancel := context.WithTimeout(ctx, g.health.Timeout.Duration)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return false
	}
	// RoundTrip never follows redirects. Only response headers are needed;
	// closing without draining prevents unbounded health response bodies.
	resp, err := g.healthTransport.RoundTrip(req)
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode >= 200 && resp.StatusCode < 300
}
