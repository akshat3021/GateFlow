package config

import (
	"errors"
	"net"
	"net/netip"
	"time"
)

// RedisConfig is the optional shared rate-limit store for local demonstrations.
// Remote Redis, TLS, authentication and Redis Cluster are deliberately out of scope.
type RedisConfig struct {
	Address   string   `json:"address"`
	Namespace string   `json:"namespace"`
	Timeout   Duration `json:"timeout"`
}

func validateRedis(c Config) error {
	used := false
	for _, r := range c.Routes {
		if r.RateLimit != nil && r.RateLimit.Backend == "redis" {
			used = true
		}
	}
	if c.Redis == nil {
		if used {
			return errors.New("redis: required by redis rate-limit backend")
		}
		return nil
	}
	if !used {
		return errors.New("redis: configured but no route uses redis rate-limit backend")
	}
	r := c.Redis
	var errs []error
	host, _, _ := net.SplitHostPort(r.Address)
	ip, err := netip.ParseAddr(host)
	if validateListenAddr(r.Address) != nil || err != nil || !ip.IsLoopback() {
		errs = append(errs, errors.New("redis.address: must be a numeric loopback IP and valid port"))
	}
	if !validName(r.Namespace) {
		errs = append(errs, errors.New("redis.namespace: must be a valid name"))
	}
	errs = append(errs, checkPositive("redis", namedDuration{"timeout", r.Timeout})...)
	if r.Timeout.Duration > 2*time.Second {
		errs = append(errs, errors.New("redis.timeout: must not exceed 2s"))
	}
	// Admission uses a separate deadline before body reading and proxying.
	s, p := c.Server, c.Proxy
	if okDuration(s.WriteTimeout) && okDuration(s.ReadTimeout) && okDuration(p.RequestTimeout) && okDuration(r.Timeout) {
		remaining := s.WriteTimeout.Duration - s.ReadTimeout.Duration
		if remaining <= p.RequestTimeout.Duration || remaining-p.RequestTimeout.Duration <= r.Timeout.Duration {
			errs = append(errs, errors.New("redis.timeout: read + redis + proxy timeouts must be less than server.write_timeout"))
		}
	}
	return errors.Join(errs...)
}
