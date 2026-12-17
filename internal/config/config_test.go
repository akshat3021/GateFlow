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

// Parse rejects arrays before checkStrict sees them today, but the walker must
// stay correct for the array-valued settings later phases add (routes, upstreams).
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
		{"truncated input surfaces the error", `{"a":`, "EOF"},
		{"truncated array surfaces the error", `[1,`, "EOF"},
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
