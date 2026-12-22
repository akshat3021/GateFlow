package config

import (
	"strings"
	"testing"
)

func TestObservabilityConfig(t *testing.T) {
	for _, tc := range []struct {
		input string
		valid bool
	}{
		{`{}`, true},
		{`{"observability":{"dashboard":true}}`, false},
		{`{"observability":{"metrics":true,"dashboard":true}}`, true},
		{`{"server":{"listen_addr":"0.0.0.0:8080"},"observability":{"metrics":true,"dashboard":true}}`, false},
		{`{"observability":{"dashboard":null}}`, false},
		{`{"observability":{"metrics":true,"access_log":true}}`, true},
		{`{"server":{"listen_addr":"[::1]:8080"},"observability":{"metrics":true}}`, true},
		{`{"server":{"listen_addr":"0.0.0.0:8080"},"observability":{"metrics":true}}`, false},
		{`{"server":{"listen_addr":"localhost:8080"},"observability":{"metrics":true}}`, false},
		{`{"server":{"listen_addr":"0.0.0.0:8080"},"observability":{"access_log":true}}`, true},
		{`{"observability":{"metrics":null}}`, false},
		{`{"observability":{"unknown":true}}`, false},
	} {
		_, err := Parse(strings.NewReader(tc.input))
		if (err == nil) != tc.valid {
			t.Errorf("%s: error=%v, valid=%v", tc.input, err, tc.valid)
		}
	}
	if Default().Observability != (Observability{}) {
		t.Fatal("observability must be opt-in")
	}
}
