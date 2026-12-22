package config

import (
	"errors"
	"fmt"
)

// RateLimit specifies a token bucket per route and client identity.
type RateLimit struct {
	RequestsPerSecond int    `json:"requests_per_second"`
	Burst             int    `json:"burst"`
	MaxClients        int    `json:"max_clients"`
	Backend           string `json:"backend"`
}

func validatePolicies(routes []Route) error {
	var errs []error
	total := 0
	for i, r := range routes {
		at := fmt.Sprintf("routes[%d]", i)
		if r.APIKeyEnvs != nil && len(r.APIKeyEnvs) == 0 {
			errs = append(errs, fmt.Errorf("%s.api_key_envs: must not be empty", at))
		}
		if len(r.APIKeyEnvs) > 32 {
			errs = append(errs, fmt.Errorf("%s.api_key_envs: at most 32 keys", at))
		}
		seen := make(map[string]bool)
		for j, name := range r.APIKeyEnvs {
			if !validEnvName(name) || seen[name] {
				errs = append(errs, fmt.Errorf("%s.api_key_envs[%d]: invalid or repeated environment variable name", at, j))
			}
			seen[name] = true
		}
		if r.RateLimit == nil {
			continue
		}
		l := r.RateLimit
		if l.Backend != "" && l.Backend != "memory" && l.Backend != "redis" {
			errs = append(errs, fmt.Errorf("%s.rate_limit.backend: must be memory or redis", at))
		}
		errs = append(errs,
			checkRange(at+".rate_limit.requests_per_second", int64(l.RequestsPerSecond), 1, 10000),
			checkRange(at+".rate_limit.burst", int64(l.Burst), 1, 10000),
			checkRange(at+".rate_limit.max_clients", int64(l.MaxClients), 1, 4096))
		if l.MaxClients < len(r.APIKeyEnvs) {
			errs = append(errs, fmt.Errorf("%s.rate_limit.max_clients: must fit all configured keys", at))
		}
		if l.MaxClients > 0 && l.MaxClients <= 4096 {
			total += l.MaxClients
		}
	}
	if total > 65536 {
		errs = append(errs, errors.New("rate_limit: at most 65536 total client buckets"))
	}
	return errors.Join(errs...)
}

func validEnvName(s string) bool {
	if len(s) == 0 || len(s) > 64 {
		return false
	}
	for i, c := range s {
		if c != '_' && !(c >= 'A' && c <= 'Z') && !(i > 0 && c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}
