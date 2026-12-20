package config

import (
	"strings"
	"testing"
)

func TestRoutePoliciesConfig(t *testing.T) {
	const start = `{"upstreams":[{"name":"a","url":"http://localhost:9001"}],"routes":[{"path_prefix":"/api","upstream":"a",`
	const end = `}]}`
	for _, tt := range []struct{ fields, want string }{
		{`"api_key_envs":["KEY_ONE"],"rate_limit":{"requests_per_second":1,"burst":2,"max_clients":8}`, ""},
		{`"api_key_envs":[]`, "must not be empty"},
		{`"api_key_envs":["SECRET","SECRET"]`, "repeated"},
		{`"api_key_envs":["1KEY"]`, "invalid"},
		{`"api_key_envs":[null]`, "must not be null"},
		{`"api_key_envs":null`, "must not be null"},
		{`"rate_limit":null`, "must not be null"},
		{`"rate_limit":{"requests_per_second":0,"burst":2,"max_clients":8}`, "requests_per_second"},
		{`"rate_limit":{"requests_per_second":1,"burst":0,"max_clients":8}`, "burst"},
		{`"rate_limit":{"requests_per_second":1,"burst":2,"max_clients":4097}`, "max_clients"},
		{`"api_key_envs":["KEY_ONE","KEY_TWO"],"rate_limit":{"requests_per_second":1,"burst":2,"max_clients":1}`, "fit all configured keys"},
		{`"rate_limit":{"requests_per_second":1,"burst":2,"max_clients":8,"unknown":1}`, "unknown field"},
	} {
		t.Run(tt.fields, func(t *testing.T) {
			_, err := Parse(strings.NewReader(start + tt.fields + end))
			if tt.want == "" && err != nil {
				t.Fatal(err)
			}
			if tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)) {
				t.Fatalf("error = %v; want %q", err, tt.want)
			}
		})
	}
}
