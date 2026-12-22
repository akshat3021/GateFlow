package gateway

import (
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/akshat3021/GateFlow/internal/config"
)

type routePolicy struct {
	keys    [][sha256.Size]byte
	limiter *limiter
	redis   *redisLimiter
}

func newRoutePolicy(r config.Route) (*routePolicy, error) {
	if len(r.APIKeyEnvs) == 0 && r.RateLimit == nil {
		return nil, nil
	}
	p := &routePolicy{}
	for _, name := range r.APIKeyEnvs {
		key, ok := os.LookupEnv(name)
		if !ok || !validKey(key) {
			return nil, errors.New("API key environment variable is missing or invalid")
		}
		digest := sha256.Sum256([]byte(key))
		for _, existing := range p.keys {
			if subtle.ConstantTimeCompare(existing[:], digest[:]) == 1 {
				return nil, errors.New("duplicate API key values")
			}
		}
		p.keys = append(p.keys, digest)
	}
	if r.RateLimit != nil && r.RateLimit.Backend != "redis" {
		p.limiter = newLimiter(*r.RateLimit)
	}
	return p, nil
}

func validKey(s string) bool {
	if len(s) < 16 || len(s) > 256 {
		return false
	}
	for _, c := range s {
		if c < 33 || c > 126 || c == ',' {
			return false
		}
	}
	return true
}

// authenticate accepts exactly one X-API-Key header and consumes it before
// forwarding. Reject aliases that downstream frameworks might normalize.
func (p *routePolicy) authenticate(r *http.Request) (int, bool) {
	var value string
	count := 0
	alias := false
	for name, values := range r.Header {
		if strings.EqualFold(strings.ReplaceAll(name, "_", "-"), "X-API-Key") {
			delete(r.Header, name)
			if !strings.EqualFold(name, "X-API-Key") {
				alias = true
			}
			count += len(values)
			if len(values) == 1 {
				value = values[0]
			}
		}
	}
	if alias || count != 1 || !validKey(value) {
		return 0, false
	}
	digest := sha256.Sum256([]byte(value))
	match, index := 0, 0
	for i, expected := range p.keys {
		equal := subtle.ConstantTimeCompare(expected[:], digest[:])
		index = subtle.ConstantTimeSelect(equal, i, index)
		match |= equal
	}
	return index, match == 1
}

func peerIdentity(addr string) (string, bool) {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return "", false
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return "", false
	}
	return ip.WithZone("").Unmap().String(), true
}

func (p *routePolicy) admit(w http.ResponseWriter, r *http.Request) bool {
	identity := ""
	if len(p.keys) > 0 {
		id, ok := p.authenticate(r)
		if !ok {
			w.Header().Set("WWW-Authenticate", "ApiKey")
			w.Header().Set("Cache-Control", "no-store")
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return false
		}
		identity = strconv.Itoa(id)
	}
	if p.limiter == nil && p.redis == nil {
		return true
	}
	if identity == "" {
		var ok bool
		identity, ok = peerIdentity(r.RemoteAddr)
		if !ok {
			http.Error(w, "invalid client address", http.StatusBadRequest)
			return false
		}
	}
	var allowed bool
	var retry time.Duration
	if p.redis != nil {
		var err error
		allowed, retry, err = p.redis.allow(r.Context(), identity)
		if err != nil {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Retry-After", "1")
			http.Error(w, "rate limit unavailable", http.StatusServiceUnavailable)
			return false
		}
	} else {
		allowed, retry = p.limiter.allow(identity)
	}
	if !allowed {
		seconds := (retry + time.Second - 1) / time.Second
		w.Header().Set("Retry-After", strconv.FormatInt(int64(seconds), 10))
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, "rate limit exceeded", http.StatusTooManyRequests)
	}
	return allowed
}
