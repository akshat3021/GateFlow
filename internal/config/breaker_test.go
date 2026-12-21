package config

import (
	"strings"
	"testing"
)

func TestCircuitBreakerConfig(t *testing.T) {
	const prefix = `{"upstreams":[{"name":"a","url":"http://localhost:9001",`
	const suffix = `}]}`
	for _, tc := range []struct {
		fields string
		want   string
	}{
		{`"circuit_breaker":{"failure_threshold":2,"open_timeout":"5s"}`, ""},
		{`"circuit_breaker":null`, "must not be null"},
		{`"circuit_breaker":{}`, "failure_threshold"},
		{`"circuit_breaker":{"failure_threshold":0,"open_timeout":"5s"}`, "failure_threshold"},
		{`"circuit_breaker":{"failure_threshold":1001,"open_timeout":"5s"}`, "failure_threshold"},
		{`"circuit_breaker":{"failure_threshold":2,"open_timeout":"0s"}`, "open_timeout"},
		{`"circuit_breaker":{"failure_threshold":2,"open_timeout":"99ms"}`, "open_timeout"},
		{`"circuit_breaker":{"failure_threshold":2,"open_timeout":"2h"}`, "open_timeout"},
		{`"circuit_breaker":{"failure_threshold":2,"open_timeout":5}`, "open_timeout"},
		{`"circuit_breaker":{"failure_threshold":2,"open_timeout":"5s","retry":true}`, "unknown field"},
	} {
		t.Run(tc.fields, func(t *testing.T) {
			_, err := Parse(strings.NewReader(prefix + tc.fields + suffix))
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("error = %v; want %q", err, tc.want)
			}
		})
	}
}
