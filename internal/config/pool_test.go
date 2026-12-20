package config

import (
	"strings"
	"testing"
	"time"
)

func TestPoolConfig(t *testing.T) {
	const upstreams = `"upstreams":[{"name":"a","url":"http://localhost:9001"},{"name":"b","url":"http://localhost:9002"}],`
	const pool = `"upstream_pools":[{"name":"p","algorithm":"round_robin","upstreams":["a","b"]}]`
	const route = `"routes":[{"path_prefix":"/api","upstream_pool":"p"}]`
	cfg, err := Parse(strings.NewReader("{" + upstreams + pool + "," + route + "}"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.HealthCheck != Default().HealthCheck || cfg.Routes[0].UpstreamPool != "p" ||
		cfg.UpstreamPools[0].Algorithm != RoundRobin {
		t.Fatalf("unexpected configuration: %+v", cfg)
	}
	cfg, err = Parse(strings.NewReader("{" + upstreams + pool + "," + route + `,"health_check":{"path":"/ready","interval":"500ms","timeout":"200ms"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.HealthCheck.Path != "/ready" || cfg.HealthCheck.Interval.Duration != 500*time.Millisecond ||
		cfg.HealthCheck.Timeout.Duration != 200*time.Millisecond {
		t.Fatalf("unexpected probe policy: %+v", cfg.HealthCheck)
	}

	for _, tt := range []struct {
		name, fields, want string
	}{
		{"unknown algorithm", strings.Replace(pool, "round_robin", "random", 1), "algorithm"},
		{"empty pool", strings.Replace(pool, `"a","b"`, "", 1), "must not be empty"},
		{"unknown member", strings.Replace(pool, `"b"`, `"ghost"`, 1), "unknown upstream"},
		{"duplicate member", strings.Replace(pool, `"b"`, `"a"`, 1), "duplicate upstream"},
		{"duplicate pool", `"upstream_pools":[{"name":"p","algorithm":"round_robin","upstreams":["a"]},{"name":"p","algorithm":"least_connections","upstreams":["b"]}]`, "duplicate pool"},
		{"unknown pool", route, "unknown pool"},
		{"both destinations", pool + `,"routes":[{"path_prefix":"/api","upstream":"a","upstream_pool":"p"}]`, "exactly one"},
		{"neither destination", `"routes":[{"path_prefix":"/api"}]`, "unknown upstream"},
		{"null health", `"health_check":null`, "must not be null"},
		{"duplicate nested key", `"health_check":{"path":"/ready","PATH":"/healthz"}`, "duplicate field"},
		{"null member", strings.Replace(pool, `"b"`, "null", 1), "must not be null"},
		{"unknown health field", `"health_check":{"enabled":true}`, "unknown field"},
		{"zero interval", `"health_check":{"interval":"0s"}`, "interval"},
		{"tight loop", `"health_check":{"interval":"10ms","timeout":"1ms"}`, "100ms"},
		{"timeout too long", `"health_check":{"interval":"1s","timeout":"2s"}`, "must not exceed interval"},
		{"query path", `"health_check":{"path":"/ready?secret=1"}`, "health_check.path"},
		{"absolute path", `"health_check":{"path":"http://example.org/ready"}`, "health_check.path"},
		{"dot path", `"health_check":{"path":"/../ready"}`, "health_check.path"},
		{"encoded path", `"health_check":{"path":"/%2f"}`, "health_check.path"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Parse(strings.NewReader("{" + upstreams + tt.fields + "}"))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want %q", err, tt.want)
			}
		})
	}
}
