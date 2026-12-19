package gateway

import (
	"errors"
	"io"
	"log/slog"
	"slices"
	"testing"

	"github.com/akshat3021/GateFlow/internal/config"
)

func TestParseTargetAccepts(t *testing.T) {
	tests := []struct {
		in       string
		segs     []string
		rawSegs  []string
		rawQuery string
	}{
		{"/", []string{""}, []string{""}, ""},
		{"/api/users", []string{"api", "users"}, []string{"api", "users"}, ""},
		{"/api/users/", []string{"api", "users", ""}, []string{"api", "users", ""}, ""},
		{"/api/users/john%20doe", []string{"api", "users", "john doe"}, []string{"api", "users", "john%20doe"}, ""},
		{"/api/users/%C3%A9", []string{"api", "users", "é"}, []string{"api", "users", "%C3%A9"}, ""},
		{"/api/users/100%25", []string{"api", "users", "100%"}, []string{"api", "users", "100%25"}, ""},
		{"/api/%75sers/1", []string{"api", "users", "1"}, []string{"api", "%75sers", "1"}, ""},
		{"/a/.hidden/...", []string{"a", ".hidden", "..."}, []string{"a", ".hidden", "..."}, ""},
		{"/a/b,c=d(e)!$&'*+:@", []string{"a", "b,c=d(e)!$&'*+:@"}, []string{"a", "b,c=d(e)!$&'*+:@"}, ""},
		// encoded Unicode and literal percent signs stay supported
		{"/api/users/%E2%82%AC", []string{"api", "users", "\u20ac"}, []string{"api", "users", "%E2%82%AC"}, ""},
		{"/api/users/%F0%9F%98%80", []string{"api", "users", "\U0001F600"}, []string{"api", "users", "%F0%9F%98%80"}, ""},
		{"/api/users/%E4%B8%AD%E6%96%87", []string{"api", "users", "\u4e2d\u6587"}, []string{"api", "users", "%E4%B8%AD%E6%96%87"}, ""},
		{"/api/users/50%25off", []string{"api", "users", "50%off"}, []string{"api", "users", "50%25off"}, ""},
		{"/api/users/%25", []string{"api", "users", "%"}, []string{"api", "users", "%25"}, ""},
		{"/api/users/%25a", []string{"api", "users", "%a"}, []string{"api", "users", "%25a"}, ""},
		{"/api/users/%25%41", []string{"api", "users", "%A"}, []string{"api", "users", "%25%41"}, ""},
		{"/api/users/a%3Fb%23c", []string{"api", "users", "a?b#c"}, []string{"api", "users", "a%3Fb%23c"}, ""}, // ? and # are data once encoded
		{"/a?b=2&a=1&a=3&q=%E2%82%AC+x&e=&flag", []string{"a"}, []string{"a"}, "b=2&a=1&a=3&q=%E2%82%AC+x&e=&flag"},
		{"/a?", []string{"a"}, []string{"a"}, ""},
		{"/a?x=/?:@[]{}|^`\"<>", []string{"a"}, []string{"a"}, "x=/?:@[]{}|^`\"<>"},
	}
	for _, tc := range tests {
		got, err := parseTarget(tc.in)
		if err != nil {
			t.Errorf("parseTarget(%q): %v", tc.in, err)
			continue
		}
		if !slices.Equal(got.segs, tc.segs) || !slices.Equal(got.rawSegs, tc.rawSegs) || got.rawQuery != tc.rawQuery {
			t.Errorf("parseTarget(%q) = %+v, want segs=%q raw=%q query=%q", tc.in, got, tc.segs, tc.rawSegs, tc.rawQuery)
		}
	}
}

func TestParseTargetRejects(t *testing.T) {
	tests := []struct {
		in   string
		want error
	}{
		// not origin-form
		{"api/users", errTargetForm},
		{"*", errTargetForm},
		{"", errTargetForm},
		{"http://evil.example/x", errTargetForm},
		{"evil.example:443", errTargetForm},
		// empty segments
		{"//api/users", errEmptySegment},
		{"/api//users", errEmptySegment},
		{"/api/users//", errEmptySegment},
		// dot segments, plain and encoded
		{"/api/./users", errDotSegment},
		{"/api/../users", errDotSegment},
		{"/api/users/..", errDotSegment},
		{"/api/%2e/users", errDotSegment},
		{"/api/%2E%2E/users", errDotSegment},
		{"/api/.%2e/users", errDotSegment},
		{"/api/%2e./users", errDotSegment},
		// separators
		{"/api/users/%2f", errEncodedSep},
		{"/api/users/%2F42", errEncodedSep},
		{"/api/users/a%2Fb", errEncodedSep},
		{"/api/users/%5c", errEncodedSep},
		{"/api/users/%5C..%5C", errEncodedSep},
		{`/api/users/a\b`, errPathChar},
		// ";" after decoding (raw ";" is rejected further down)
		{"/api/users/a%3Bb", errEncodedParam},
		{"/api/users/a%3bb", errEncodedParam},
		{"/api/users/..%3B/x", errEncodedParam},
		{"/api/users/%3B", errEncodedParam},
		{"/api/users/%2e%2e%3b/x", errEncodedParam},
		// invalid UTF-8 after decoding, including overlong forms of "/" and "\\"
		{"/api/users/%FF", errBadUTF8},
		{"/api/users/%80", errBadUTF8},
		{"/api/users/%C0%AF", errBadUTF8},
		{"/api/users/%C1%9C", errBadUTF8},
		{"/api/users/%E0%80%AF", errBadUTF8},
		{"/api/users/%E2%82", errBadUTF8},
		{"/api/users/caf%E9", errBadUTF8},
		{"/api/users/%ED%A0%80", errBadUTF8},
		{"/api/users/%F4%90%80%80", errBadUTF8},
		// nested encodings: what a second decoder would turn into a prohibited character
		{"/api/users/%252f", errNestedEscape},
		{"/api/users/%252F", errNestedEscape},
		{"/api/users/%255c", errNestedEscape},
		{"/api/users/%252e%252e", errNestedEscape},
		{"/api/users/%252E%252E/x", errNestedEscape},
		{"/api/users/%25252f", errNestedEscape}, // three levels
		{"/api/users/%253b", errNestedEscape},
		{"/api/users/%2500", errNestedEscape},
		{"/api/users/%2541", errNestedEscape}, // benign after a second decode, still ambiguous
		{"/api/users/50%25ab", errNestedEscape},
		{"/api/users/%25%32%66", errNestedEscape}, // raw escapes spelling "%2f"
		{"/api/%2575sers/1", errNestedEscape},
		// C1 control characters
		{"/api/users/%C2%85", errControlChar},
		{"/api/users/%C2%9F", errControlChar},
		// control characters
		{"/api/users/%00", errControlChar},
		{"/api/users/a%0Ab", errControlChar},
		{"/api/users/%1f", errControlChar},
		{"/api/users/%7f", errControlChar},
		// characters that are never legal unencoded in the path
		{"/api/users/a;b", errPathChar},
		{"/api/users/..;/x", errPathChar},
		{"/api/users;jsessionid=1", errPathChar},
		{"/api/users/caf\u00e9", errPathChar},
		{"/api/users/a b", errPathChar},
		{"/api/users/a|b", errPathChar},
		{"/api/users/a#frag", errPathChar},
		{"/api/users/a[1]", errPathChar},
		// malformed escapes
		{"/api/users/%zz", errBadEscape},
		{"/api/users/%2", errBadEscape},
		{"/api/users/%", errBadEscape},
		{"/api/users/%g0", errBadEscape},
		// queries
		{"/a?x=1;y=2", errQueryChar},
		{"/a?x=%zz", errBadEscape},
		{"/a?x=%2", errBadEscape},
		{"/a?x=1#frag", errQueryChar},
		{"/a?x=a b", errQueryChar},
		{"/a?x=caf\u00e9", errQueryChar},
		{"/a?x=\x01", errQueryChar},
		{"/a?x=\x7f", errQueryChar},
	}
	for _, tc := range tests {
		if _, err := parseTarget(tc.in); !errors.Is(err, tc.want) {
			t.Errorf("parseTarget(%q) = %v, want %v", tc.in, err, tc.want)
		}
	}
}

func routeCfg(prefixes ...string) config.Config {
	cfg := config.Default()
	cfg.Upstreams = []config.Upstream{{Name: "u", URL: "http://127.0.0.1:1"}}
	for _, p := range prefixes {
		cfg.Routes = append(cfg.Routes, config.Route{PathPrefix: p, Upstream: "u"})
	}
	return cfg
}

func TestMatchWholeSegmentLongestPrefix(t *testing.T) {
	prefixes := []string{"/api", "/api/users", "/api/users/admin", "/static"}
	tests := []struct {
		path string
		want string // matched prefix, "" for no match
	}{
		{"/api", "/api"},
		{"/api/", "/api"},
		{"/api/orders", "/api"},
		{"/api/usersabc", "/api"}, // "usersabc" is not the segment "users"
		{"/api/users", "/api/users"},
		{"/api/users/42", "/api/users"},
		{"/api/users/", "/api/users"},
		{"/api/users/admin", "/api/users/admin"},
		{"/api/users/admin/x/y", "/api/users/admin"},
		{"/api/users/administrator", "/api/users"},
		{"/api/%75sers/1", "/api/users"}, // %75 is "u"
		{"/static/app.js", "/static"},
		{"/apix", ""},
		{"/stati", ""},
		{"/API", ""}, // matching is case-sensitive
		{"/", ""},
		{"/other", ""},
	}
	// The result must not depend on the order routes were configured in.
	for _, order := range [][]string{prefixes, {"/static", "/api/users/admin", "/api/users", "/api"}, {"/api/users", "/static", "/api", "/api/users/admin"}} {
		gw, err := New(routeCfg(order...), slog.New(slog.NewTextHandler(io.Discard, nil)))
		if err != nil {
			t.Fatal(err)
		}
		for _, tc := range tests {
			tg, err := parseTarget(tc.path)
			if err != nil {
				t.Fatal(err)
			}
			got := ""
			if rt := gw.match(tg.segs); rt != nil {
				got = rt.prefix
			}
			if got != tc.want {
				t.Errorf("order %v: match(%q) = %q, want %q", order, tc.path, got, tc.want)
			}
		}
	}
}

func TestForwardPath(t *testing.T) {
	tests := []struct {
		in         string
		prefixSegs int
		strip      bool
		wantRaw    string
		wantDec    string
	}{
		{"/api/users", 2, true, "/", "/"},
		{"/api/users/", 2, true, "/", "/"},
		{"/api/users/42", 2, true, "/42", "/42"},
		{"/api/users/a/b/", 2, true, "/a/b/", "/a/b/"},
		{"/api/users/john%20doe", 2, true, "/john%20doe", "/john doe"},
		{"/api/%75sers/1", 2, true, "/1", "/1"},
		{"/api/users/%C3%A9/x", 2, true, "/%C3%A9/x", "/é/x"},
		{"/api/users", 2, false, "/api/users", "/api/users"},
		{"/api/users/", 2, false, "/api/users/", "/api/users/"},
		{"/api/users/john%20doe", 2, false, "/api/users/john%20doe", "/api/users/john doe"},
		{"/api/%75sers/1", 2, false, "/api/%75sers/1", "/api/users/1"}, // raw bytes are forwarded as sent
		{"/api/users/100%25", 2, false, "/api/users/100%25", "/api/users/100%"},
	}
	for _, tc := range tests {
		tg, err := parseTarget(tc.in)
		if err != nil {
			t.Fatal(err)
		}
		raw, dec := tg.forwardPath(tc.strip, tc.prefixSegs)
		if raw != tc.wantRaw || dec != tc.wantDec {
			t.Errorf("forwardPath(%q, strip=%v) = (%q, %q), want (%q, %q)", tc.in, tc.strip, raw, dec, tc.wantRaw, tc.wantDec)
		}
	}
}

func TestNewRejectsBrokenReferences(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg := routeCfg("/a")
	cfg.Routes[0].Upstream = "ghost"
	if _, err := New(cfg, log); err == nil {
		t.Error("New accepted a route that names an unknown upstream")
	}
	cfg = routeCfg("/a")
	cfg.Upstreams[0].URL = "http://user:pw@host:1"
	if _, err := New(cfg, log); err == nil {
		t.Error("New accepted an upstream URL with credentials")
	}
}
