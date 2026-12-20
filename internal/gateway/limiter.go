package gateway

import (
	"container/list"
	"sync"
	"time"

	"github.com/akshat3021/GateFlow/internal/config"
)

// One token is represented by one second of integer credit. Multiplying
// nanoseconds by the rate yields credit without floating-point rounding.
const tokenCredit = int64(time.Second)

type bucket struct {
	id     string
	credit int64
	last   time.Time
}

type limiter struct {
	mu         sync.Mutex
	rate       int64
	capacity   int64
	maxClients int
	buckets    map[string]*list.Element
	recency    list.List
	clock      func() time.Time
}

func newLimiter(c config.RateLimit) *limiter {
	return &limiter{
		rate:       int64(c.RequestsPerSecond),
		capacity:   int64(c.Burst) * tokenCredit,
		maxClients: c.MaxClients,
		buckets:    make(map[string]*list.Element),
		clock:      time.Now,
	}
}

func (l *limiter) credit(b *bucket, now time.Time) int64 {
	elapsed := int64(now.Sub(b.last))
	if elapsed <= 0 {
		return b.credit
	}
	missing := l.capacity - b.credit
	// Clamp before multiplying, even for years of idle time.
	if elapsed >= (missing+l.rate-1)/l.rate {
		return l.capacity
	}
	return b.credit + elapsed*l.rate
}

func (l *limiter) waitFor(credit int64) time.Duration {
	return time.Duration((credit + l.rate - 1) / l.rate)
}

func (l *limiter) allow(id string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.clock()
	e, exists := l.buckets[id]
	if !exists {
		if len(l.buckets) == l.maxClients {
			// Only evict a fully refilled oldest bucket. Otherwise a new
			// identity could reset another client's quota by churning IDs.
			old := l.recency.Back()
			b := old.Value.(*bucket)
			credit := l.credit(b, now)
			if credit < l.capacity {
				return false, l.waitFor(l.capacity - credit)
			}
			delete(l.buckets, b.id)
			l.recency.Remove(old)
		}
		e = l.recency.PushFront(&bucket{id: id, credit: l.capacity, last: now})
		l.buckets[id] = e
	}
	b := e.Value.(*bucket)
	b.credit = l.credit(b, now)
	if now.After(b.last) {
		b.last = now
	}
	l.recency.MoveToFront(e)
	if b.credit < tokenCredit {
		return false, l.waitFor(tokenCredit - b.credit)
	}
	b.credit -= tokenCredit
	return true, 0
}
