// Package server runs the GateFlow HTTP listener: the liveness endpoint, explicit
// timeouts and bounded graceful shutdown. It does not forward requests yet.
//
// Shutdown has distinct stages, and only some are guarantees:
//
//  1. Listener shutdown: the listener is closed first, so new connections are refused.
//  2. Graceful draining: idle connections are closed and active requests may finish
//     until the shutdown timeout.
//  3. Forced closure: at the deadline every remaining connection is closed at once.
//  4. Cooperative cancellation: closing a connection cancels that request's context.
//     A handler stops only if it observes r.Context(); Go cannot kill a goroutine.
//  5. Joining: Serve waits for the goroutine it started. net/http does not wait for
//     handler goroutines, so a handler that ignores its context can outlive Serve.
package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/akshat3021/GateFlow/internal/config"
)

const healthBody = `{"status":"ok"}` + "\n"

// Server owns one http.Server and its shutdown policy.
type Server struct {
	srv             *http.Server
	log             *slog.Logger
	shutdownTimeout time.Duration
}

// New builds a Server from validated configuration. It opens no listener.
func New(cfg config.Server, log *slog.Logger) *Server {
	return &Server{
		srv: &http.Server{
			Handler:           newHandler(),
			ReadHeaderTimeout: cfg.ReadHeaderTimeout.Duration,
			ReadTimeout:       cfg.ReadTimeout.Duration,
			WriteTimeout:      cfg.WriteTimeout.Duration,
			IdleTimeout:       cfg.IdleTimeout.Duration,
			ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelError),
		},
		log:             log,
		shutdownTimeout: cfg.ShutdownTimeout.Duration,
	}
}

// Serve accepts connections on ln until ctx is cancelled or the listener fails.
//
// On cancellation it runs the shutdown stages described in the package comment.
// It returns nil only if the listener stopped because of that shutdown and every
// request drained before the timeout; a listener failure or a missed deadline is
// returned as an error, even when cancellation raced with it. Serve closes ln in
// every case. Handler goroutines are not joined (see the package comment).
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	s.log.Info("server listening", "addr", ln.Addr().String())

	errc := make(chan error, 1)
	go func() { errc <- s.srv.Serve(ln) }()

	select {
	case err := <-errc:
		// Serve only returns on its own when the listener fails.
		return fmt.Errorf("serve: %w", err)
	case <-ctx.Done():
	}
	return s.shutdown(ctx, errc)
}

// shutdown stops the listener, drains until the deadline, force-closes what is
// left, then reports how the serve goroutine ended. serveErr receives the result
// of http.Server.Serve.
func (s *Server) shutdown(ctx context.Context, serveErr <-chan error) error {
	s.log.Info("shutdown started", "timeout", s.shutdownTimeout.String())
	// The parent is already cancelled; the shutdown deadline must not inherit that.
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.shutdownTimeout)
	defer cancel()

	var errs []error
	if err := s.srv.Shutdown(shutdownCtx); err != nil {
		_ = s.srv.Close()
		errs = append(errs, fmt.Errorf("graceful shutdown: %w", err))
	}
	// A completed Shutdown or Close makes Serve return http.ErrServerClosed.
	// Anything else is a genuine failure, for example a listener that broke just
	// as cancellation arrived, and must not be reported as a clean stop.
	if err := <-serveErr; err != nil && !errors.Is(err, http.ErrServerClosed) {
		errs = append(errs, fmt.Errorf("serve: %w", err))
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	s.log.Info("shutdown complete")
	return nil
}

// newHandler registers the routes. Unknown paths get the mux's 404 and known
// paths with the wrong method get its 405 with an Allow header.
func newHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", healthz)
	return mux
}

// healthz reports process liveness only; it says nothing about upstreams.
func healthz(w http.ResponseWriter, _ *http.Request) {
	h := w.Header()
	h.Set("Content-Type", "application/json")
	h.Set("Cache-Control", "no-store")
	_, _ = io.WriteString(w, healthBody)
}
