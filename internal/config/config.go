// Package config loads and validates the GateFlow JSON configuration.
//
// Policy:
//   - Every field is optional. An absent field takes the default from Default;
//     absent "upstreams" and "routes" mean no proxying (health endpoint only).
//   - A field that is present is validated; zero and negative timeouts are
//     rejected because net/http treats zero as "no timeout".
//   - Durations are JSON strings in Go syntax, for example "500ms" or "1m".
//   - Unknown fields, trailing data, JSON null, repeated keys and files over
//     1 MiB are errors.
//   - Field names match case-insensitively (encoding/json behaviour), so
//     "LISTEN_ADDR" is the same field as "listen_addr" and writing both is a
//     repeated key.
//   - Every validation problem is reported, not just the first.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode"
)

const (
	// DefaultListenAddr binds to loopback only; exposing the gateway on other
	// interfaces is an explicit operator decision.
	DefaultListenAddr = "127.0.0.1:8080"

	maxFileBytes = 1 << 20
)

// Config is the root of the configuration file.
type Config struct {
	Server        Server         `json:"server"`
	Proxy         Proxy          `json:"proxy"`
	Upstreams     []Upstream     `json:"upstreams"`
	Routes        []Route        `json:"routes"`
	UpstreamPools []UpstreamPool `json:"upstream_pools"`
	HealthCheck   HealthCheck    `json:"health_check"`
	Observability Observability  `json:"observability"`
	Redis         *RedisConfig   `json:"redis"`
}

// Observability enables local metrics, the dashboard and sanitized completion logs.
type Observability struct {
	Metrics   bool `json:"metrics"`
	AccessLog bool `json:"access_log"`
	Dashboard bool `json:"dashboard"`
}

// Server holds the HTTP listener settings.
type Server struct {
	ListenAddr        string   `json:"listen_addr"`
	ReadHeaderTimeout Duration `json:"read_header_timeout"`
	ReadTimeout       Duration `json:"read_timeout"`
	WriteTimeout      Duration `json:"write_timeout"`
	IdleTimeout       Duration `json:"idle_timeout"`
	ShutdownTimeout   Duration `json:"shutdown_timeout"`
	MaxHeaderBytes    int      `json:"max_header_bytes"`
}

// Proxy holds the settings shared by every route: upstream transport limits,
// the per-request deadline and the request-body policy.
type Proxy struct {
	DialTimeout           Duration `json:"dial_timeout"`
	TLSHandshakeTimeout   Duration `json:"tls_handshake_timeout"`
	ResponseHeaderTimeout Duration `json:"response_header_timeout"`
	RequestTimeout        Duration `json:"request_timeout"`
	IdleConnTimeout       Duration `json:"idle_conn_timeout"`
	MaxIdleConns          int      `json:"max_idle_conns"`
	MaxIdleConnsPerHost   int      `json:"max_idle_conns_per_host"`
	MaxConnsPerHost       int      `json:"max_conns_per_host"`
	MaxRequestBodyBytes   int64    `json:"max_request_body_bytes"`
	MaxBufferedBodyBytes  int64    `json:"max_buffered_body_bytes"`
}

// Upstream is a named backend with a fixed base URL.
type Upstream struct {
	Name           string          `json:"name"`
	URL            string          `json:"url"`
	CircuitBreaker *CircuitBreaker `json:"circuit_breaker"`
}

// UpstreamPool names a set of backends sharing selection and health state.
type UpstreamPool struct {
	Name      string   `json:"name"`
	Upstreams []string `json:"upstreams"`
	Algorithm string   `json:"algorithm"`
}

const (
	RoundRobin       = "round_robin"
	LeastConnections = "least_connections"
)

// HealthCheck is the active probe policy for pooled backends.
type HealthCheck struct {
	Path     string   `json:"path"`
	Interval Duration `json:"interval"`
	Timeout  Duration `json:"timeout"`
}

// Route selects exactly one fixed upstream or named pool.
type Route struct {
	PathPrefix   string     `json:"path_prefix"`
	Upstream     string     `json:"upstream"`
	UpstreamPool string     `json:"upstream_pool"`
	StripPrefix  bool       `json:"strip_prefix"`
	APIKeyEnvs   []string   `json:"api_key_envs"`
	RateLimit    *RateLimit `json:"rate_limit"`
}

// Duration is a time.Duration written in JSON as a Go duration string.
type Duration struct {
	time.Duration
	// err records a malformed value so validate can report it with its field
	// name, which encoding/json does not provide for custom unmarshalers.
	err error
}

// UnmarshalJSON implements json.Unmarshaler.
func (d *Duration) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		d.err = errors.New(`must be a duration string such as "5s"`)
		return nil
	}
	v, err := time.ParseDuration(s)
	if err != nil {
		d.err = fmt.Errorf(`invalid duration %q (use a Go duration string such as "5s")`, s)
		return nil
	}
	d.Duration = v
	return nil
}

func seconds(n int) Duration { return Duration{Duration: time.Duration(n) * time.Second} }

// Default returns the configuration used for every field the file omits.
func Default() Config {
	return Config{Proxy: defaultProxy(), HealthCheck: HealthCheck{Path: "/healthz", Interval: seconds(2), Timeout: seconds(1)}, Server: Server{
		ListenAddr:        DefaultListenAddr,
		ReadHeaderTimeout: seconds(5),
		ReadTimeout:       seconds(15),
		WriteTimeout:      seconds(30),
		IdleTimeout:       seconds(60),
		ShutdownTimeout:   seconds(15),
		MaxHeaderBytes:    64 << 10,
	}}
}

func defaultProxy() Proxy {
	return Proxy{
		DialTimeout:           seconds(3),
		TLSHandshakeTimeout:   seconds(5),
		ResponseHeaderTimeout: seconds(8),
		RequestTimeout:        seconds(10),
		IdleConnTimeout:       seconds(90),
		MaxIdleConns:          100,
		MaxIdleConnsPerHost:   16,
		MaxConnsPerHost:       128,
		MaxRequestBodyBytes:   1 << 20,
		MaxBufferedBodyBytes:  64 << 20,
	}
}

// Load reads, parses and validates the configuration file at path.
func Load(path string) (Config, error) {
	f, err := os.Open(path)
	if err != nil {
		return Config{}, err
	}
	defer f.Close()
	cfg, err := Parse(f)
	if err != nil {
		return Config{}, fmt.Errorf("%s: %w", path, err)
	}
	return cfg, nil
}

// Parse decodes and validates a configuration document.
func Parse(r io.Reader) (Config, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxFileBytes+1))
	if err != nil {
		return Config{}, err
	}
	if len(data) > maxFileBytes {
		return Config{}, fmt.Errorf("configuration exceeds %d bytes", maxFileBytes)
	}

	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	cfg := Default()
	if err := dec.Decode(&cfg); err != nil {
		if errors.Is(err, io.EOF) {
			return Config{}, errors.New("empty configuration")
		}
		return Config{}, fmt.Errorf("decode: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Config{}, errors.New("unexpected data after the configuration object")
	}
	if err := checkStrict(data); err != nil {
		return Config{}, err
	}
	if err := cfg.validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// checkStrict rejects what encoding/json accepts silently: JSON null (it would
// leave a default in place, and no supported field takes null) and repeated
// object keys (the last one would win). Keys are compared with strings.EqualFold
// because that is how the decoder matches field names, so an alias in another
// case cannot hide a repeat. It runs after a successful decode, so data is
// known to be one well-formed JSON value.
func checkStrict(data []byte) error {
	return strictValue(json.NewDecoder(bytes.NewReader(data)), "")
}

// strictValue consumes one JSON value; path is "" for the document root.
func strictValue(dec *json.Decoder, path string) error {
	at := path
	if at == "" {
		at = "configuration"
	}
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	switch tok {
	case nil:
		return fmt.Errorf("%s: must not be null", at)
	case json.Delim('{'):
		var seen []string
		for dec.More() {
			t, err := dec.Token()
			if err != nil {
				return err
			}
			key := t.(string) // object keys are always strings
			for _, prev := range seen {
				if strings.EqualFold(prev, key) {
					return fmt.Errorf("%s: duplicate field %q (conflicts with %q; names are case-insensitive)", at, key, prev)
				}
			}
			seen = append(seen, key)
			child := key
			if path != "" {
				child = path + "." + key
			}
			if err := strictValue(dec, child); err != nil {
				return err
			}
		}
	case json.Delim('['):
		for i := 0; dec.More(); i++ {
			if err := strictValue(dec, fmt.Sprintf("%s[%d]", at, i)); err != nil {
				return err
			}
		}
	default:
		return nil // string, number or bool
	}
	_, err = dec.Token() // closing } or ]
	return err
}

// validate checks every section, then the rules that span sections.
func (c Config) validate() error {
	errs := []error{c.Server.validate(), c.Proxy.validate(), validateRouting(c.Upstreams, c.UpstreamPools, c.Routes), c.HealthCheck.validate(), validatePolicies(c.Routes), validateRedis(c)}
	if c.Observability.Dashboard && !c.Observability.Metrics {
		errs = append(errs, errors.New("observability.dashboard: requires observability.metrics"))
	}
	if c.Observability.Metrics {
		if len(c.Routes) > 256 || len(c.Upstreams) > 256 {
			errs = append(errs, errors.New("observability.metrics: at most 256 routes and 256 upstreams are supported"))
		}
		host, _, _ := net.SplitHostPort(c.Server.ListenAddr)
		ip, err := netip.ParseAddr(host)
		if err != nil || !ip.IsLoopback() {
			errs = append(errs, errors.New("observability.metrics: requires a numeric loopback server.listen_addr"))
		}
	}
	// A 504 can only be delivered if the whole request, body read plus upstream
	// call, finishes before net/http's write deadline: read + request < write.
	// Only enforced when there are routes, so health-only configurations keep
	// working unchanged. It is written as request >= write - read because all
	// three values are positive here, so the subtraction cannot overflow, while
	// the sum read + request can wrap negative for very large durations and
	// would then wrongly pass.
	s, p := c.Server, c.Proxy
	if len(c.Routes) > 0 && okDuration(s.ReadTimeout) && okDuration(s.WriteTimeout) && okDuration(p.RequestTimeout) &&
		p.RequestTimeout.Duration >= s.WriteTimeout.Duration-s.ReadTimeout.Duration {
		errs = append(errs, errors.New("proxy.request_timeout: server.read_timeout + proxy.request_timeout must be less than server.write_timeout, or clients see a dropped connection instead of 504"))
	}
	return errors.Join(errs...)
}

func okDuration(d Duration) bool { return d.err == nil && d.Duration > 0 }

type namedDuration struct {
	name string
	d    Duration
}

// checkPositive reports every duration that failed to parse or is not above zero.
func checkPositive(section string, ds ...namedDuration) []error {
	var errs []error
	for _, nd := range ds {
		err := nd.d.err
		if err == nil && nd.d.Duration <= 0 {
			err = errors.New("must be greater than zero")
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("%s.%s: %w", section, nd.name, err))
		}
	}
	return errs
}

func checkRange(field string, v, lo, hi int64) error {
	if v < lo || v > hi {
		return fmt.Errorf("%s: must be between %d and %d", field, lo, hi)
	}
	return nil
}

func (s Server) validate() error {
	var errs []error
	if err := validateListenAddr(s.ListenAddr); err != nil {
		errs = append(errs, fmt.Errorf("server.listen_addr: %w", err))
	}
	durErrs := checkPositive("server",
		namedDuration{"read_header_timeout", s.ReadHeaderTimeout},
		namedDuration{"read_timeout", s.ReadTimeout},
		namedDuration{"write_timeout", s.WriteTimeout},
		namedDuration{"idle_timeout", s.IdleTimeout},
		namedDuration{"shutdown_timeout", s.ShutdownTimeout})
	errs = append(errs, durErrs...)
	if len(durErrs) == 0 && s.ReadHeaderTimeout.Duration > s.ReadTimeout.Duration {
		errs = append(errs, errors.New("server.read_header_timeout: must not exceed read_timeout"))
	}
	if err := checkRange("server.max_header_bytes", int64(s.MaxHeaderBytes), 1<<10, 1<<20); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

const (
	maxBodyLimit     = 16 << 20 // hard ceiling for max_request_body_bytes
	maxBufferedLimit = 1 << 30
)

func (p Proxy) validate() error {
	durErrs := checkPositive("proxy",
		namedDuration{"dial_timeout", p.DialTimeout},
		namedDuration{"tls_handshake_timeout", p.TLSHandshakeTimeout},
		namedDuration{"response_header_timeout", p.ResponseHeaderTimeout},
		namedDuration{"request_timeout", p.RequestTimeout},
		namedDuration{"idle_conn_timeout", p.IdleConnTimeout})
	errs := durErrs
	for _, c := range []struct {
		field     string
		v, lo, hi int64
	}{
		{"proxy.max_idle_conns", int64(p.MaxIdleConns), 1, 100000},
		{"proxy.max_idle_conns_per_host", int64(p.MaxIdleConnsPerHost), 1, 100000},
		{"proxy.max_conns_per_host", int64(p.MaxConnsPerHost), 1, 100000},
		{"proxy.max_request_body_bytes", p.MaxRequestBodyBytes, 1, maxBodyLimit},
		{"proxy.max_buffered_body_bytes", p.MaxBufferedBodyBytes, 1, maxBufferedLimit},
	} {
		if err := checkRange(c.field, c.v, c.lo, c.hi); err != nil {
			errs = append(errs, err)
		}
	}
	if p.MaxIdleConnsPerHost > p.MaxIdleConns {
		errs = append(errs, errors.New("proxy.max_idle_conns_per_host: must not exceed max_idle_conns"))
	}
	if p.MaxIdleConnsPerHost > p.MaxConnsPerHost {
		errs = append(errs, errors.New("proxy.max_idle_conns_per_host: must not exceed max_conns_per_host"))
	}
	if p.MaxBufferedBodyBytes < p.MaxRequestBodyBytes {
		errs = append(errs, errors.New("proxy.max_buffered_body_bytes: must be at least max_request_body_bytes"))
	}
	return errors.Join(errs...)
}

// Reserved path segments belong to the gateway; no route may start with them.
var reservedSegments = []string{"healthz", "_gateflow"}

func validateRouting(ups []Upstream, pools []UpstreamPool, routes []Route) error {
	var errs []error
	names := make(map[string]bool, len(ups))
	for i, u := range ups {
		at := fmt.Sprintf("upstreams[%d]", i)
		switch {
		case !validName(u.Name):
			errs = append(errs, fmt.Errorf("%s.name: must be 1-64 characters from A-Z a-z 0-9 . _ -", at))
		case names[u.Name]:
			errs = append(errs, fmt.Errorf("%s.name: duplicate upstream name %q", at, u.Name))
		default:
			names[u.Name] = true
		}
		if u.CircuitBreaker != nil {
			errs = append(errs, u.CircuitBreaker.validate(at+".circuit_breaker"))
		}
		if _, err := ParseUpstreamURL(u.URL); err != nil {
			errs = append(errs, fmt.Errorf("%s.url: %w", at, err))
		}
	}
	poolNames := make(map[string]bool, len(pools))
	memberships := 0
	for i, pool := range pools {
		at := fmt.Sprintf("upstream_pools[%d]", i)
		if !validName(pool.Name) {
			errs = append(errs, fmt.Errorf("%s.name: invalid pool name", at))
		} else if poolNames[pool.Name] {
			errs = append(errs, fmt.Errorf("%s.name: duplicate pool name %q", at, pool.Name))
		} else {
			poolNames[pool.Name] = true
		}
		if pool.Algorithm != RoundRobin && pool.Algorithm != LeastConnections {
			errs = append(errs, fmt.Errorf("%s.algorithm: must be round_robin or least_connections", at))
		}
		if len(pool.Upstreams) == 0 {
			errs = append(errs, fmt.Errorf("%s.upstreams: must not be empty", at))
		}
		memberships += len(pool.Upstreams)
		seen := make(map[string]bool, len(pool.Upstreams))
		for j, name := range pool.Upstreams {
			if !names[name] {
				errs = append(errs, fmt.Errorf("%s.upstreams[%d]: unknown upstream %q", at, j, name))
			} else if seen[name] {
				errs = append(errs, fmt.Errorf("%s.upstreams[%d]: duplicate upstream %q", at, j, name))
			}
			seen[name] = true
		}
	}
	if memberships > 256 || len(pools) > 128 {
		errs = append(errs, errors.New("upstream_pools: at most 128 pools and 256 total memberships are supported"))
	}
	prefixes := make(map[string]int, len(routes))
	for i, r := range routes {
		at := fmt.Sprintf("routes[%d]", i)
		if err := validatePrefix(r.PathPrefix); err != nil {
			errs = append(errs, fmt.Errorf("%s.path_prefix: %w", at, err))
		} else if first, dup := prefixes[r.PathPrefix]; dup {
			errs = append(errs, fmt.Errorf("%s.path_prefix: duplicate of routes[%d]", at, first))
		} else {
			prefixes[r.PathPrefix] = i
		}
		if r.Upstream != "" && r.UpstreamPool != "" {
			errs = append(errs, fmt.Errorf("%s: specify exactly one of upstream and upstream_pool", at))
		} else if r.UpstreamPool != "" {
			if !poolNames[r.UpstreamPool] {
				errs = append(errs, fmt.Errorf("%s.upstream_pool: unknown pool %q", at, r.UpstreamPool))
			}
		} else if !names[r.Upstream] {
			errs = append(errs, fmt.Errorf("%s.upstream: unknown upstream %q", at, r.Upstream))
		}
	}
	return errors.Join(errs...)
}

func (h HealthCheck) validate() error {
	errs := checkPositive("health_check", namedDuration{"interval", h.Interval}, namedDuration{"timeout", h.Timeout})
	if okDuration(h.Interval) && h.Interval.Duration < 100*time.Millisecond {
		errs = append(errs, errors.New("health_check.interval: must be at least 100ms"))
	}
	if okDuration(h.Interval) && okDuration(h.Timeout) && h.Timeout.Duration > h.Interval.Duration {
		errs = append(errs, errors.New("health_check.timeout: must not exceed interval"))
	}
	if h.Path != "/" {
		if err := validatePathSegments(h.Path); err != nil {
			errs = append(errs, fmt.Errorf("health_check.path: %w", err))
		}
	}
	return errors.Join(errs...)
}

func validName(n string) bool {
	if n == "" || len(n) > 64 {
		return false
	}
	for _, r := range n {
		if !(r < unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("._-", r))) {
			return false
		}
	}
	return true
}

// validatePrefix requires an absolute path of unreserved-character segments,
// without trailing or empty segments, dot segments, percent-encoding or
// anything that could be read two ways. The root path "/" is not supported yet.
func validatePathSegments(p string) error {
	if !strings.HasPrefix(p, "/") || p == "/" {
		return errors.New(`must start with "/" and name at least one segment (a root catch-all route is not supported)`)
	}
	segs := strings.Split(p[1:], "/")
	for _, seg := range segs {
		switch {
		case seg == "":
			return errors.New(`must not contain empty segments or a trailing "/"`)
		case seg == "." || seg == "..":
			return errors.New("must not contain dot segments")
		}
		for _, r := range seg {
			if !(r < unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("-._~", r))) {
				return fmt.Errorf("segment %q may only use A-Z a-z 0-9 - . _ ~ (no percent-encoding)", seg)
			}
		}
	}
	return nil
}

func validatePrefix(p string) error {
	if err := validatePathSegments(p); err != nil {
		return err
	}
	first := strings.Split(p[1:], "/")[0]
	for _, res := range reservedSegments {
		if first == res {
			return fmt.Errorf("shadows the reserved path /%s", res)
		}
	}
	return nil
}

// ParseUpstreamURL validates an upstream base URL and returns it. Only
// http and https origins are accepted: no credentials, fragment, query string
// or base path, because the gateway forwards the request path unchanged (or
// prefix-stripped) and never joins it to a base path. Errors never echo the
// input, so a mistyped credential cannot reach logs.
func ParseUpstreamURL(raw string) (*url.URL, error) {
	switch {
	case strings.Contains(raw, "#"):
		return nil, errors.New("must not contain a fragment")
	case strings.Contains(raw, "?"):
		return nil, errors.New("must not contain a query string")
	}
	u, err := url.Parse(raw)
	switch {
	case err != nil || u.Opaque != "":
		return nil, errors.New("is not a valid URL")
	case u.Scheme != "http" && u.Scheme != "https":
		return nil, errors.New("scheme must be http or https")
	case u.User != nil:
		return nil, errors.New("must not contain credentials")
	case u.Hostname() == "":
		return nil, errors.New("must include a host")
	case u.Path != "" && u.Path != "/" || u.RawPath != "":
		return nil, errors.New(`must not have a base path (use "http://host:port")`)
	case strings.HasSuffix(u.Host, ":"):
		return nil, errors.New("has an empty port")
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return nil, errors.New("port must be a number from 1 to 65535")
		}
	}
	if host := u.Hostname(); !validHost(host) {
		return nil, errors.New("host must be an IP address or a DNS name")
	}
	return u, nil
}

func validHost(h string) bool {
	if _, err := netip.ParseAddr(h); err == nil && !strings.Contains(h, "%") {
		return true
	}
	for _, r := range h {
		if !(r < unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("-._", r))) {
			return false
		}
	}
	return true
}

// validateListenAddr requires host:port with a numeric port in 1-65535 and a
// host that is empty, "localhost" or an IP literal, so validation never
// depends on DNS.
func validateListenAddr(addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("%q must be host:port", addr)
	}
	if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
		return fmt.Errorf("port %q must be a number from 1 to 65535", port)
	}
	if host != "" && host != "localhost" {
		if _, err := netip.ParseAddr(host); err != nil {
			return fmt.Errorf("host %q must be an IP address or localhost", host)
		}
	}
	return nil
}
