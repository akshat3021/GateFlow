// Package config loads and validates the GateFlow JSON configuration.
//
// Policy:
//   - Every field is optional. An absent field takes the default from Default.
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
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	// DefaultListenAddr binds to loopback only; exposing the gateway on other
	// interfaces is an explicit operator decision.
	DefaultListenAddr = "127.0.0.1:8080"

	maxFileBytes = 1 << 20
)

// Config is the root of the configuration file.
type Config struct {
	Server Server `json:"server"`
}

// Server holds the HTTP listener settings.
type Server struct {
	ListenAddr        string   `json:"listen_addr"`
	ReadHeaderTimeout Duration `json:"read_header_timeout"`
	ReadTimeout       Duration `json:"read_timeout"`
	WriteTimeout      Duration `json:"write_timeout"`
	IdleTimeout       Duration `json:"idle_timeout"`
	ShutdownTimeout   Duration `json:"shutdown_timeout"`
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
	return Config{Server: Server{
		ListenAddr:        DefaultListenAddr,
		ReadHeaderTimeout: seconds(5),
		ReadTimeout:       seconds(15),
		WriteTimeout:      seconds(30),
		IdleTimeout:       seconds(60),
		ShutdownTimeout:   seconds(15),
	}}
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
	if err := cfg.Server.validate(); err != nil {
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

func (s *Server) validate() error {
	var errs []error
	if err := validateListenAddr(s.ListenAddr); err != nil {
		errs = append(errs, fmt.Errorf("server.listen_addr: %w", err))
	}
	timeouts := []struct {
		name string
		d    Duration
	}{
		{"read_header_timeout", s.ReadHeaderTimeout},
		{"read_timeout", s.ReadTimeout},
		{"write_timeout", s.WriteTimeout},
		{"idle_timeout", s.IdleTimeout},
		{"shutdown_timeout", s.ShutdownTimeout},
	}
	valid := true
	for _, t := range timeouts {
		err := t.d.err
		if err == nil && t.d.Duration <= 0 {
			err = errors.New("must be greater than zero")
		}
		if err != nil {
			valid = false
			errs = append(errs, fmt.Errorf("server.%s: %w", t.name, err))
		}
	}
	if valid && s.ReadHeaderTimeout.Duration > s.ReadTimeout.Duration {
		errs = append(errs, errors.New("server.read_header_timeout: must not exceed read_timeout"))
	}
	return errors.Join(errs...)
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
