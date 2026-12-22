package config

import (
	"strings"
	"testing"
)

func TestRedisRateLimitConfig(t *testing.T) {
	base := `"upstreams":[{"name":"users","url":"http://127.0.0.1:9001"}],"routes":[{"path_prefix":"/api","upstream":"users","rate_limit":{"requests_per_second":1,"burst":2,"max_clients":8,"backend":"BACKEND"}}]`
	for _, tc := range []struct {
		backend, extra string
		valid          bool
	}{
		{"memory", "", true},
		{"redis", "", false},
		{"unknown", "", false},
		{"redis", `,"redis":{"address":"127.0.0.1:6379","namespace":"demo","timeout":"500ms"}`, true},
		{"redis", `,"redis":{"address":"[::1]:6379","namespace":"demo","timeout":"500ms"}`, true},
		{"redis", `,"redis":{"address":"0.0.0.0:6379","namespace":"demo","timeout":"500ms"}`, false},
		{"redis", `,"redis":{"address":"localhost:6379","namespace":"demo","timeout":"500ms"}`, false},
		{"redis", `,"redis":{"address":"127.0.0.1:6379","namespace":"demo","timeout":"3s"}`, false},
		{"redis", `,"redis":{"address":"127.0.0.1:6379","namespace":"demo","timeout":"0s"}`, false},
		{"memory", `,"redis":{"address":"127.0.0.1:6379","namespace":"demo","timeout":"500ms"}`, false},
	} {
		doc := "{" + strings.ReplaceAll(base, "BACKEND", tc.backend) + tc.extra + "}"
		_, err := Parse(strings.NewReader(doc))
		if (err == nil) != tc.valid {
			t.Errorf("config %s: valid=%v err=%v", doc, tc.valid, err)
		}
	}
}
