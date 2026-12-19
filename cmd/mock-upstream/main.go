// Command mock-upstream is a tiny demonstration HTTP service for trying out
// GateFlow. It is NOT a production microservice: it answers every request with
// a JSON description of what it received, and offers two query-string controls
// for demonstrating failure handling:
//
//	?delay=500ms   wait before answering (at most 10s)
//	?status=503    answer with this status code (200-599)
//
// Start it several times with different -name and -listen values. It binds to
// loopback by default and never echoes request headers other than the two
// forwarding headers GateFlow sets, so credentials are not reflected.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"
)

const (
	maxDelay    = 10 * time.Second
	maxBody     = 1 << 20 // larger request bodies get 413
	echoedBytes = 1024    // how much of the body is echoed back
)

type reply struct {
	Service        string `json:"service"`
	Method         string `json:"method"`
	Path           string `json:"path"`  // as received, still percent-encoded
	Query          string `json:"query"` // as received
	Host           string `json:"host"`
	ForwardedFor   string `json:"x_forwarded_for,omitempty"`
	ForwardedProto string `json:"x_forwarded_proto,omitempty"`
	BodyBytes      int    `json:"body_bytes"`
	Body           string `json:"body,omitempty"`
	BodyTruncated  bool   `json:"body_truncated,omitempty"`
	DelayedMillis  int64  `json:"delayed_ms,omitempty"`
}

func main() {
	listen := flag.String("listen", "127.0.0.1:9000", "address to listen on (loopback by default)")
	name := flag.String("name", "mock", "service identity reported in every response")
	flag.Parse()

	logger := log.New(os.Stdout, "", log.LstdFlags)
	srv := &http.Server{
		Addr:              *listen,
		Handler:           newHandler(*name, logger),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	logger.Printf("mock upstream %q listening on %s (demonstration service, not for production)", *name, *listen)

	select {
	case err := <-errc:
		logger.Fatalf("mock upstream %q: %v", *name, err)
	case <-ctx.Done():
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		_ = srv.Close()
	}
	logger.Printf("mock upstream %q stopped", *name)
}

func newHandler(name string, logger *log.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()

		var delay time.Duration
		if v := q.Get("delay"); v != "" {
			d, err := time.ParseDuration(v)
			if err != nil || d < 0 || d > maxDelay {
				http.Error(w, "delay must be a duration between 0s and 10s", http.StatusBadRequest)
				return
			}
			delay = d
		}
		status := http.StatusOK
		if v := q.Get("status"); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < 200 || n > 599 {
				http.Error(w, "status must be a number from 200 to 599", http.StatusBadRequest)
				return
			}
			status = n
		}

		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
		if err != nil {
			code := http.StatusBadRequest
			var tooBig *http.MaxBytesError
			if errors.As(err, &tooBig) {
				code = http.StatusRequestEntityTooLarge
			}
			http.Error(w, http.StatusText(code), code)
			return
		}

		if delay > 0 {
			timer := time.NewTimer(delay)
			defer timer.Stop()
			select {
			case <-timer.C:
			case <-r.Context().Done():
				logger.Printf("%s %s %s -> client went away after waiting for the %s delay (request canceled)", name, r.Method, r.URL.EscapedPath(), delay)
				return
			}
		}

		out := reply{
			Service:        name,
			Method:         r.Method,
			Path:           r.URL.EscapedPath(),
			Query:          r.URL.RawQuery,
			Host:           r.Host,
			ForwardedFor:   r.Header.Get("X-Forwarded-For"),
			ForwardedProto: r.Header.Get("X-Forwarded-Proto"),
			BodyBytes:      len(body),
			DelayedMillis:  delay.Milliseconds(),
		}
		if len(body) > echoedBytes {
			out.Body, out.BodyTruncated = string(body[:echoedBytes]), true
		} else {
			out.Body = string(body)
		}

		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Mock-Service", name)
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(out)
		logger.Printf("%s %s %s -> %d", name, r.Method, r.URL.EscapedPath(), status)
	})
}
