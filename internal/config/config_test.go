package config

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseValid(t *testing.T) {
	const in = `{"server":{
		"listen_addr":"[::1]:9090",
		"read_header_timeout":"1s",
		"read_timeout":"2s",
		"write_timeout":"3s",
		"idle_timeout":"4m",
		"shutdown_timeout":"500ms"}}` + "\n\n"
	cfg, err := Parse(strings.NewReader(in))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	want := Server{
		ListenAddr:        "[::1]:9090",
		ReadHeaderTimeout: seconds(1),
		ReadTimeout:       seconds(2),
		WriteTimeout:      seconds(3),
		IdleTimeout:       seconds(240),
		ShutdownTimeout:   Duration{Duration: 500_000_000},
		MaxHeaderBytes:    Default().Server.MaxHeaderBytes,
	}
	if cfg.Server != want {
		t.Errorf("got %+v, want %+v", cfg.Server, want)
	}
}

func TestParseDefaults(t *testing.T) {
	for _, in := range []string{`{}`, `{"server":{}}`} {
		cfg, err := Parse(strings.NewReader(in))
		if err != nil {
			t.Fatalf("Parse(%s): %v", in, err)
		}
		if cfg.Server != Default().Server {
			t.Errorf("Parse(%s) = %+v, want defaults", in, cfg.Server)
		}
	}
}

func TestParsePartialOverrideKeepsOtherDefaults(t *testing.T) {
	cfg, err := Parse(strings.NewReader(`{"server":{"read_timeout":"20s"}}`))
	if err != nil {
		t.Fatal(err)
	}
	want := Default().Server
	want.ReadTimeout = seconds(20)
	if cfg.Server != want {
		t.Errorf("got %+v, want %+v", cfg.Server, want)
	}
}

func TestDefaultBindsToLoopback(t *testing.T) {
	if got := Default().Server.ListenAddr; got != "127.0.0.1:8080" {
		t.Errorf("default listen address = %q", got)
	}
}

func TestParseRejects(t *testing.T) {
	tests := []struct {
		name, in, wantErr string
	}{
		{"empty input", ``, "empty configuration"},
		{"whitespace only", " \n", "empty configuration"},
		{"malformed JSON", `{"server":`, "decode"},
		{"not an object", `[]`, "decode"},
		{"top-level null", `null`, "configuration: must not be null"},
		{"server null", `{"server":null}`, "server: must not be null"},
		{"unknown top-level field", `{"srever":{}}`, "unknown field"},
		{"null listen address", `{"server":{"listen_addr":null}}`, "server.listen_addr: must not be null"},
		{"null idle timeout", `{"server":{"idle_timeout":null}}`, "server.idle_timeout: must not be null"},
		{"null after a valid field", `{"server":{"read_timeout":"1s","write_timeout":null}}`, "server.write_timeout: must not be null"},
		{"repeated key, invalid first", `{"server":{"listen_addr":"invalid","listen_addr":"127.0.0.1:8080"}}`, `server: duplicate field "listen_addr"`},
		{"repeated key, valid first", `{"server":{"listen_addr":"127.0.0.1:8080","listen_addr":"invalid"}}`, `duplicate field "listen_addr"`},
		{"repeated timeout key", `{"server":{"read_timeout":"1s","read_timeout":"2s"}}`, `duplicate field "read_timeout"`},
		{"repeated server object", `{"server":{"listen_addr":"127.0.0.1:1"},"server":{"listen_addr":"127.0.0.1:2"}}`, `configuration: duplicate field "server"`},
		{"repeated empty server object", `{"server":{},"server":{}}`, `duplicate field "server"`},
		{"alias repeats key", `{"server":{"listen_addr":"invalid","LISTEN_ADDR":"127.0.0.1:8080"}}`, `duplicate field "LISTEN_ADDR" (conflicts with "listen_addr"`},
		{"mixed-case alias repeats timeout", `{"server":{"Read_Timeout":"1s","read_timeout":"2s"}}`, "duplicate field"},
		{"alias repeats server object", `{"server":{},"SERVER":{}}`, "duplicate field"},
		{"unicode case-fold alias repeats server", `{"server":{},"\u017Ferver":{}}`, "duplicate field"},
		{"unknown server field", `{"server":{"listen":"127.0.0.1:1"}}`, "unknown field"},
		{"second JSON value", `{} {}`, "unexpected data"},
		{"trailing garbage", `{} x`, "unexpected data"},
		{"oversized", `{}` + strings.Repeat(" ", maxFileBytes), "exceeds"},

		{"empty listen address", `{"server":{"listen_addr":""}}`, "server.listen_addr"},
		{"missing port", `{"server":{"listen_addr":"127.0.0.1"}}`, "must be host:port"},
		{"bare port", `{"server":{"listen_addr":"8080"}}`, "must be host:port"},
		{"empty port", `{"server":{"listen_addr":"127.0.0.1:"}}`, "port"},
		{"named port", `{"server":{"listen_addr":"127.0.0.1:http"}}`, "port"},
		{"port zero", `{"server":{"listen_addr":"127.0.0.1:0"}}`, "port"},
		{"port too large", `{"server":{"listen_addr":"127.0.0.1:65536"}}`, "port"},
		{"signed port", `{"server":{"listen_addr":"127.0.0.1:+80"}}`, "port"},
		{"hostname", `{"server":{"listen_addr":"example.com:8080"}}`, "IP address or localhost"},
		{"bad IP", `{"server":{"listen_addr":"999.1.1.1:8080"}}`, "IP address or localhost"},
		{"listen address not a string", `{"server":{"listen_addr":8080}}`, "decode"},

		{"zero timeout", `{"server":{"read_timeout":"0s"}}`, "server.read_timeout: must be greater than zero"},
		{"negative timeout", `{"server":{"write_timeout":"-1s"}}`, "server.write_timeout: must be greater than zero"},
		{"unparsable duration", `{"server":{"idle_timeout":"soon"}}`, "server.idle_timeout: invalid duration"},
		{"duration without unit", `{"server":{"shutdown_timeout":"5"}}`, "server.shutdown_timeout: invalid duration"},
		{"empty duration string", `{"server":{"read_timeout":""}}`, "server.read_timeout: invalid duration"},
		{"numeric duration", `{"server":{"read_timeout":5}}`, "server.read_timeout: must be a duration string"},
		{"null duration", `{"server":{"read_timeout":null}}`, "server.read_timeout: must not be null"},
		{"header timeout above read timeout", `{"server":{"read_header_timeout":"20s","read_timeout":"10s"}}`, "must not exceed read_timeout"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse(strings.NewReader(tc.in))
			if err == nil {
				t.Fatalf("Parse(%.60q) succeeded, want error containing %q", tc.in, tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("error %q does not contain %q", err, tc.wantErr)
			}
		})
	}
}

// Field names match case-insensitively, as encoding/json always has. This pins
// that a single alias is accepted and lands on the same field as the canonical name.
func TestParseAcceptsCaseInsensitiveFieldNames(t *testing.T) {
	cfg, err := Parse(strings.NewReader(`{"SERVER":{"Listen_Addr":"127.0.0.1:9000","READ_TIMEOUT":"20s"}}`))
	if err != nil {
		t.Fatal(err)
	}
	want := Default().Server
	want.ListenAddr = "127.0.0.1:9000"
	want.ReadTimeout = seconds(20)
	if cfg.Server != want {
		t.Errorf("got %+v, want %+v", cfg.Server, want)
	}
}

// Omitted fields keep their defaults, while the same field written as null is rejected.
func TestParseOmittedVersusNull(t *testing.T) {
	cfg, err := Parse(strings.NewReader(`{"server":{"read_timeout":"20s"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Server.ListenAddr; got != DefaultListenAddr {
		t.Errorf("omitted listen_addr = %q, want default %q", got, DefaultListenAddr)
	}
	if _, err := Parse(strings.NewReader(`{"server":{"listen_addr":null}}`)); err == nil {
		t.Error("explicit null listen_addr was accepted")
	}
}

// The strict walker checks nested configuration values, including array-valued
// route and upstream settings.
func TestCheckStrictWalksNestedValues(t *testing.T) {
	tests := []struct {
		name, in, wantErr string // wantErr "" means accepted
	}{
		{"clean nested document", `{"a":[{"x":1,"y":[true,"s",2.5]},{"x":2}],"b":{}}`, ""},
		{"null inside array", `{"routes":[{"p":"/"},null]}`, "routes[1]: must not be null"},
		{"repeat inside array element", `{"routes":[{"p":"/","P":"/x"}]}`, `routes[0]: duplicate field "P"`},
		{"repeat in a later element only", `{"routes":[{"p":"/"},{"q":1,"q":2}]}`, `routes[1]: duplicate field "q"`},
		{"null in nested object", `{"a":{"b":{"c":null}}}`, "a.b.c: must not be null"},
		{"same key in sibling objects is fine", `{"a":{"k":1},"b":{"k":2}}`, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := checkStrict([]byte(tc.in))
			switch {
			case tc.wantErr == "" && err != nil:
				t.Errorf("unexpected error: %v", err)
			case tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)):
				t.Errorf("error = %v, want it to contain %q", err, tc.wantErr)
			}
		})
	}
}

// Malformed JSON must be rejected, regardless of the standard library's
// version-dependent error wording.
func TestCheckStrictRejectsTruncatedInput(t *testing.T) {
	for _, input := range []string{`{"a":`, `[1,`} {
		t.Run(input, func(t *testing.T) {
			if err := checkStrict([]byte(input)); err == nil {
				t.Fatal("truncated JSON was accepted")
			}
		})
	}
}

func TestParseReportsEveryProblem(t *testing.T) {
	_, err := Parse(strings.NewReader(`{"server":{"listen_addr":"nope","read_timeout":"0s","idle_timeout":"x"}}`))
	if err == nil {
		t.Fatal("want error")
	}
	for _, field := range []string{"listen_addr", "read_timeout", "idle_timeout"} {
		if !strings.Contains(err.Error(), field) {
			t.Errorf("error %q does not mention %s", err, field)
		}
	}
}

func TestLoad(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}

	t.Run("valid file", func(t *testing.T) {
		cfg, err := Load(write("ok.json", `{"server":{"listen_addr":"127.0.0.1:9000"}}`))
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Server.ListenAddr != "127.0.0.1:9000" {
			t.Errorf("listen_addr = %q", cfg.Server.ListenAddr)
		}
	})
	t.Run("missing file", func(t *testing.T) {
		_, err := Load(filepath.Join(dir, "missing.json"))
		if !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("err = %v, want fs.ErrNotExist", err)
		}
	})
	t.Run("invalid file names its path", func(t *testing.T) {
		p := write("bad.json", `{"server":{"read_timeout":"0s"}}`)
		_, err := Load(p)
		if err == nil || !strings.Contains(err.Error(), p) {
			t.Errorf("err = %v, want it to contain %q", err, p)
		}
	})
	t.Run("directory", func(t *testing.T) {
		if _, err := Load(dir); err == nil {
			t.Error("Load(directory) succeeded")
		}
	})
}

// The example file is documentation; it must stay valid and match the defaults.
func TestExampleConfig(t *testing.T) {
	cfg, err := Load(filepath.Join("..", "..", "configs", "example.json"))
	if err != nil {
		t.Fatalf("Load(example.json): %v", err)
	}
	if cfg.Server != Default().Server {
		t.Errorf("example.json = %+v, want defaults %+v", cfg.Server, Default().Server)
	}
}

// ---- Phase 1: routing and proxy configuration ----

const validRouting = `{
  "upstreams": [
    {"name": "users", "url": "http://127.0.0.1:9001"},
    {"name": "products", "url": "https://products.internal:9443/"}
  ],
  "routes": [
    {"path_prefix": "/api/users", "upstream": "users", "strip_prefix": true},
    {"path_prefix": "/api/products", "upstream": "products"}
  ]
}`

func TestParseRoutingConfig(t *testing.T) {
	cfg, err := Parse(strings.NewReader(validRouting))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Upstreams) != 2 || len(cfg.Routes) != 2 {
		t.Fatalf("got %d upstreams, %d routes", len(cfg.Upstreams), len(cfg.Routes))
	}
	if !cfg.Routes[0].StripPrefix || cfg.Routes[1].StripPrefix {
		t.Errorf("strip_prefix = %v, %v; want true (set) and false (default)", cfg.Routes[0].StripPrefix, cfg.Routes[1].StripPrefix)
	}
	if cfg.Proxy != defaultProxy() {
		t.Errorf("omitted proxy block = %+v, want defaults %+v", cfg.Proxy, defaultProxy())
	}
}

// A Phase 0 file (server block only, or nothing) must keep loading, with no routes.
func TestPhase0ConfigStillWorks(t *testing.T) {
	for _, in := range []string{`{}`, `{"server":{"listen_addr":"127.0.0.1:9000","write_timeout":"2s"}}`} {
		cfg, err := Parse(strings.NewReader(in))
		if err != nil {
			t.Fatalf("Parse(%s): %v", in, err)
		}
		if len(cfg.Upstreams) != 0 || len(cfg.Routes) != 0 {
			t.Errorf("Parse(%s) produced routing config", in)
		}
	}
}

func TestParseProxyOverrides(t *testing.T) {
	cfg, err := Parse(strings.NewReader(`{"proxy":{"request_timeout":"3s","max_request_body_bytes":2048}}`))
	if err != nil {
		t.Fatal(err)
	}
	want := defaultProxy()
	want.RequestTimeout = seconds(3)
	want.MaxRequestBodyBytes = 2048
	if cfg.Proxy != want {
		t.Errorf("got %+v, want %+v", cfg.Proxy, want)
	}
}

func TestParseRoutingRejects(t *testing.T) {
	up := func(url string) string { return `{"upstreams":[{"name":"a","url":"` + url + `"}]}` }
	route := func(prefix string) string {
		return `{"upstreams":[{"name":"a","url":"http://h:1"}],"routes":[{"path_prefix":"` + prefix + `","upstream":"a"}]}`
	}
	tests := []struct{ name, in, wantErr string }{
		// upstream URLs
		{"empty url", up(``), "upstreams[0].url"},
		{"no scheme", up(`127.0.0.1:9001`), "upstreams[0].url"},
		{"schemeless host", up(`//h:1`), "scheme must be http or https"},
		{"ftp scheme", up(`ftp://h:1`), "scheme must be http or https"},
		{"ws scheme", up(`ws://h:1`), "scheme must be http or https"},
		{"opaque", up(`http:h`), "not a valid URL"},
		{"no host", up(`http://`), "must include a host"},
		{"port only", up(`http://:9001`), "must include a host"},
		{"credentials", up(`http://user:secret@h:1`), "must not contain credentials"},
		{"username only", up(`http://user@h:1`), "must not contain credentials"},
		{"fragment", up(`http://h:1/#frag`), "must not contain a fragment"},
		{"empty fragment", up(`http://h:1#`), "must not contain a fragment"},
		{"query", up(`http://h:1/?a=b`), "must not contain a query string"},
		{"empty query", up(`http://h:1?`), "must not contain a query string"},
		{"base path", up(`http://h:1/base`), "base path"},
		{"double slash path", up(`http://h:1//`), "base path"},
		{"port zero", up(`http://h:0`), "port must be a number from 1 to 65535"},
		{"port too large", up(`http://h:65536`), "port must be a number from 1 to 65535"},
		{"empty port", up(`http://h:`), "empty port"},
		{"non-numeric port", up(`http://h:http`), "not a valid URL"},
		{"underscore-free bad host", up(`http://ex*ample:1`), "IP address or a DNS name"},

		// names and references
		{"empty name", `{"upstreams":[{"name":"","url":"http://h:1"}]}`, "upstreams[0].name"},
		{"bad name chars", `{"upstreams":[{"name":"a b","url":"http://h:1"}]}`, "upstreams[0].name"},
		{"duplicate names", `{"upstreams":[{"name":"a","url":"http://h:1"},{"name":"a","url":"http://h:2"}]}`, `duplicate upstream name "a"`},
		{"unknown upstream", `{"routes":[{"path_prefix":"/x","upstream":"ghost"}]}`, `routes[0].upstream: unknown upstream "ghost"`},
		{"empty upstream ref", `{"upstreams":[{"name":"a","url":"http://h:1"}],"routes":[{"path_prefix":"/x"}]}`, "routes[0].upstream"},
		{"duplicate prefixes", `{"upstreams":[{"name":"a","url":"http://h:1"}],"routes":[{"path_prefix":"/x","upstream":"a"},{"path_prefix":"/y","upstream":"a"},{"path_prefix":"/x","upstream":"a"}]}`, "routes[2].path_prefix: duplicate of routes[0]"},

		// prefixes
		{"empty prefix", route(``), "routes[0].path_prefix"},
		{"relative prefix", route(`api`), "must start with"},
		{"root prefix", route(`/`), "root catch-all"},
		{"trailing slash", route(`/api/`), "trailing"},
		{"empty segment", route(`/api//x`), "empty segments"},
		{"dot segment", route(`/api/./x`), "dot segments"},
		{"dotdot segment", route(`/api/../x`), "dot segments"},
		{"percent-encoded", route(`/a%2fb`), "no percent-encoding"},
		{"space", route(`/a b`), "may only use"},
		{"query in prefix", route(`/a?x=1`), "may only use"},
		{"semicolon", route(`/a;b`), "may only use"},
		{"non-ascii", route(`/caf\u00e9`), "may only use"},
		{"reserved healthz", route(`/healthz`), "reserved path /healthz"},
		{"under healthz", route(`/healthz/live`), "reserved path /healthz"},
		{"reserved gateflow", route(`/_gateflow`), "reserved path /_gateflow"},
		{"under gateflow", route(`/_gateflow/admin`), "reserved path /_gateflow"},

		// proxy block
		{"zero dial timeout", `{"proxy":{"dial_timeout":"0s"}}`, "proxy.dial_timeout: must be greater than zero"},
		{"bad request timeout", `{"proxy":{"request_timeout":"later"}}`, "proxy.request_timeout: invalid duration"},
		{"null proxy field", `{"proxy":{"request_timeout":null}}`, "proxy.request_timeout: must not be null"},
		{"unknown proxy field", `{"proxy":{"retries":3}}`, "unknown field"},
		{"zero body limit", `{"proxy":{"max_request_body_bytes":0}}`, "proxy.max_request_body_bytes"},
		{"body limit above ceiling", `{"proxy":{"max_request_body_bytes":17825792,"max_buffered_body_bytes":1073741824}}`, "proxy.max_request_body_bytes"},
		{"negative idle conns", `{"proxy":{"max_idle_conns":-1}}`, "proxy.max_idle_conns"},
		{"idle per host above total", `{"proxy":{"max_idle_conns":4,"max_idle_conns_per_host":8}}`, "max_idle_conns_per_host: must not exceed max_idle_conns"},
		{"idle per host above max conns", `{"proxy":{"max_conns_per_host":4,"max_idle_conns_per_host":8}}`, "must not exceed max_conns_per_host"},
		{"budget below body limit", `{"proxy":{"max_request_body_bytes":2048,"max_buffered_body_bytes":1024}}`, "at least max_request_body_bytes"},
		{"body limit as string", `{"proxy":{"max_request_body_bytes":"1MB"}}`, "decode"},
		{"header bytes too small", `{"server":{"max_header_bytes":10}}`, "server.max_header_bytes"},
		{"header bytes too large", `{"server":{"max_header_bytes":2000000}}`, "server.max_header_bytes"},

		// strictness inside arrays
		{"null upstream element", `{"upstreams":[null]}`, "upstreams[0]: must not be null"},
		{"null route field", `{"routes":[{"path_prefix":null}]}`, "routes[0].path_prefix: must not be null"},
		{"null upstreams", `{"upstreams":null}`, "upstreams: must not be null"},
		{"repeated route key", `{"routes":[{"path_prefix":"/a","path_prefix":"/b","upstream":"x"}]}`, `routes[0]: duplicate field "path_prefix"`},
		{"alias of route key", `{"routes":[{"path_prefix":"/a","Path_Prefix":"/b","upstream":"x"}]}`, "duplicate field"},
		{"repeated upstreams array", `{"upstreams":[],"upstreams":[]}`, `duplicate field "upstreams"`},
		{"unknown upstream field", `{"upstreams":[{"name":"a","url":"http://h:1","weight":3}]}`, "unknown field"},
		{"unknown route field", `{"routes":[{"path_prefix":"/a","upstream":"x","methods":["GET"]}]}`, "unknown field"},
		{"routes not an array", `{"routes":{}}`, "decode"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse(strings.NewReader(tc.in))
			if err == nil {
				t.Fatalf("Parse succeeded, want error containing %q", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("error %q does not contain %q", err, tc.wantErr)
			}
		})
	}
}

func TestParseRoutingAccepts(t *testing.T) {
	for _, in := range []string{
		`{"upstreams":[{"name":"a","url":"http://localhost:9001"}]}`,
		`{"upstreams":[{"name":"a.b_c-1","url":"http://127.0.0.1:9001/"}]}`,
		`{"upstreams":[{"name":"a","url":"https://api.example.com"}]}`,
		`{"upstreams":[{"name":"a","url":"http://[::1]:9001"}]}`,
		`{"upstreams":[{"name":"a","url":"http://svc_1.internal:8080"}]}`,
		`{"upstreams":[{"name":"a","url":"http://h:1"}],"routes":[{"path_prefix":"/api/v1.2/x_y~z","upstream":"a"}]}`,
		`{"upstreams":[{"name":"a","url":"http://h:1"}],"routes":[{"path_prefix":"/healthzz","upstream":"a"},{"path_prefix":"/api/healthz","upstream":"a"},{"path_prefix":"/_gateflowx","upstream":"a"}]}`,
		`{"upstreams":[{"name":"unused","url":"http://h:1"}]}`,
	} {
		if _, err := Parse(strings.NewReader(in)); err != nil {
			t.Errorf("Parse(%s): %v", in, err)
		}
	}
}

// The deadline budget is only enforced when routes exist, and the error says why.
func TestTimeoutBudgetAgainstWriteTimeout(t *testing.T) {
	routes := `"upstreams":[{"name":"a","url":"http://h:1"}],"routes":[{"path_prefix":"/x","upstream":"a"}]`
	cases := []struct {
		name, in string
		wantErr  bool
	}{
		{"defaults with routes fit", `{` + routes + `}`, false},
		{"request timeout too long", `{"proxy":{"request_timeout":"20s"},` + routes + `}`, true},
		{"read plus request equals write", `{"server":{"read_timeout":"20s","write_timeout":"30s"},"proxy":{"request_timeout":"10s"},` + routes + `}`, true},
		{"raising write_timeout fixes it", `{"server":{"write_timeout":"60s"},"proxy":{"request_timeout":"20s"},` + routes + `}`, false},
		{"no routes: not enforced", `{"server":{"write_timeout":"2s"}}`, false},
	}
	for _, tc := range cases {
		_, err := Parse(strings.NewReader(tc.in))
		if (err != nil) != tc.wantErr {
			t.Errorf("%s: err = %v, wantErr %v", tc.name, err, tc.wantErr)
		}
		if err != nil && !strings.Contains(err.Error(), "dropped connection instead of 504") {
			t.Errorf("%s: unhelpful error: %v", tc.name, err)
		}
	}
}

// Upstream URL errors must never echo the input: it may hold a credential.
func TestUpstreamErrorsDoNotEchoCredentials(t *testing.T) {
	for _, raw := range []string{"http://admin:hunter2@h:1", "http://admin:hunter2@h:1/#x", "http://admin:hun ter2@h:1", "http://admin:hunter2@h:0"} {
		_, err := ParseUpstreamURL(raw)
		if err == nil {
			t.Errorf("ParseUpstreamURL(%q) succeeded", raw)
			continue
		}
		if strings.Contains(err.Error(), "hunter2") || strings.Contains(err.Error(), "admin") {
			t.Errorf("error %q leaks the credential", err)
		}
	}
}

func TestParseUpstreamURLReturnsOrigin(t *testing.T) {
	u, err := ParseUpstreamURL("https://svc.internal:9443/")
	if err != nil {
		t.Fatal(err)
	}
	if u.Scheme != "https" || u.Host != "svc.internal:9443" {
		t.Errorf("got scheme=%q host=%q", u.Scheme, u.Host)
	}
}

func TestDemoConfig(t *testing.T) {
	cfg, err := Load(filepath.Join("..", "..", "configs", "demo.json"))
	if err != nil {
		t.Fatalf("Load(demo.json): %v", err)
	}
	if len(cfg.Upstreams) != 2 || len(cfg.Routes) != 2 {
		t.Errorf("demo.json has %d upstreams and %d routes, want 2 and 2", len(cfg.Upstreams), len(cfg.Routes))
	}
}

// The budget check must not be fooled by durations whose sum overflows int64.
func TestTimeoutBudgetBoundaries(t *testing.T) {
	routes := `"upstreams":[{"name":"a","url":"http://h:1"}],"routes":[{"path_prefix":"/x","upstream":"a"}]`
	cfg := func(read, request, write string) string {
		return `{"server":{"read_timeout":"` + read + `","write_timeout":"` + write + `"},"proxy":{"request_timeout":"` + request + `"},` + routes + `}`
	}
	const maxish = "2562047h" // 9.2e18 ns, just below the int64 limit of 2562047h47m16.854775807s
	tests := []struct {
		name                 string
		read, request, write string
		wantErr              bool
	}{
		{"one nanosecond under the boundary", "10s", "19.999999999s", "30s", false},
		{"exactly on the boundary", "10s", "20s", "30s", true},
		{"one nanosecond over", "10s", "20.000000001s", "30s", true},
		{"read alone consumes the write budget", "30s", "1ns", "30s", true},
		{"read above write", "40s", "1ns", "30s", true},
		{"tiny request timeout", "5s", "1ns", "5.000000002s", false},
		{"tiny request timeout, boundary", "5s", "1ns", "5.000000001s", true},

		// Sum overflow: read + request wraps negative, so a sum-based check accepts these.
		{"both near the maximum, write slightly above", maxish, maxish, "2562047h47m16s", true},
		{"both near the maximum, write at the maximum", maxish, maxish, "2562047h47m16.854775807s", true},
		{"sum just over MaxInt64 (2563000h > 2562047h47m)", "1280000h", "1283000h", "2562047h47m16s", true},
		{"huge read, small request", maxish, "1ns", "2562047h47m16s", false},
		{"huge write fits normal timeouts", "1h", "1h", "2562047h47m16.854775807s", false},
		{"largest read leaves no room", "2562047h47m16.854775806s", "1ns", "2562047h47m16.854775807s", true},
		{"largest read, request does not fit", "2562047h47m16.854775806s", "2ns", "2562047h47m16.854775807s", true},
		{"largest write, normal read, request one below", "1h", "2562046h47m16.854775806s", "2562047h47m16.854775807s", false},
	}
	for _, tc := range tests {
		_, err := Parse(strings.NewReader(cfg(tc.read, tc.request, tc.write)))
		if (err != nil) != tc.wantErr {
			t.Errorf("%s (read=%s request=%s write=%s): err = %v, wantErr %v", tc.name, tc.read, tc.request, tc.write, err, tc.wantErr)
		}
		if tc.wantErr && err != nil && !strings.Contains(err.Error(), "dropped connection instead of 504") {
			// the only acceptable error here is the budget message (read_header_timeout default 5s <= read is fine)
			if !strings.Contains(err.Error(), "read_header_timeout") {
				t.Errorf("%s: unexpected error: %v", tc.name, err)
			}
		}
	}
}

// Health-only configurations are exempt however extreme their timeouts.
func TestTimeoutBudgetNotEnforcedWithoutRoutes(t *testing.T) {
	for _, in := range []string{
		`{"server":{"read_timeout":"2562047h","write_timeout":"1s"}}`,
		`{"server":{"read_timeout":"10s","write_timeout":"10s"},"proxy":{"request_timeout":"2562047h"}}`,
	} {
		if _, err := Parse(strings.NewReader(in)); err != nil {
			t.Errorf("Parse(%s): %v", in, err)
		}
	}
}
