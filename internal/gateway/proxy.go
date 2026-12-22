package gateway

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"strings"
	"syscall"
)

// newProxy builds the ReverseProxy for one route. It uses Rewrite, never the
// legacy Director, and the shared transport, so no connection pool is created
// per request or per route.
//
// ReverseProxy.ErrorLog is discarded on purpose. Its messages embed raw error
// text, which for a malformed upstream response contains upstream-controlled
// bytes. Failures are reported instead through errorHandler (before the first
// response byte) and trackedBody (while the body is copied), which log only a
// fixed classification and controlled metadata.
func (g *Gateway) newProxy(rt *route) *httputil.ReverseProxy {
	return &httputil.ReverseProxy{
		Rewrite:        rt.rewrite,
		Transport:      g.transport,
		ErrorHandler:   g.errorHandler(rt),
		ModifyResponse: g.trackBody(rt),
		ErrorLog:       log.New(io.Discard, "", 0),
	}
}

// rewrite builds the outbound request. The destination comes only from the
// route's configured upstream; nothing in the client request selects a host.
func (rt *route) rewrite(pr *httputil.ProxyRequest) {
	fwd := pr.In.Context().Value(forwardKey{}).(forwardPath) // set by Gateway.forward
	out := pr.Out
	out.URL.Scheme = rt.target.Scheme
	out.URL.Host = rt.target.Host
	out.URL.Path = fwd.decoded
	out.URL.RawPath = fwd.raw // keeps the client's percent-encoding byte for byte
	out.URL.RawQuery = pr.In.URL.RawQuery
	out.Host = rt.target.Host // the upstream sees its own host, not the client's

	scrubForwarding(out.Header)
	// The gateway credential is reserved even on unauthenticated routes.
	for name := range out.Header {
		if strings.EqualFold(strings.ReplaceAll(name, "_", "-"), "X-API-Key") {
			delete(out.Header, name)
		}
	}
	out.Header.Del("Expect") // the body is already fully read
	out.Trailer = nil        // trailers are rejected earlier; never forward any
	if ip, _, err := net.SplitHostPort(pr.In.RemoteAddr); err == nil {
		out.Header.Set("X-Forwarded-For", ip)
	}
	if pr.In.TLS != nil {
		out.Header.Set("X-Forwarded-Proto", "https")
	} else {
		out.Header.Set("X-Forwarded-Proto", "http")
	}
}

// scrubForwarding drops client-supplied forwarding and identity headers.
// ReverseProxy already removes Forwarded and X-Forwarded-For/Host/Proto when
// Rewrite is used; the rest (X-Forwarded-Port, X-Real-IP, ...) it passes
// through. Names are compared with "_" read as "-" because many frameworks
// treat X_Forwarded_For and X-Forwarded-For as the same header.
func scrubForwarding(h http.Header) {
	for name := range h {
		n := strings.ToLower(strings.ReplaceAll(name, "_", "-"))
		if n == "forwarded" || n == "x-real-ip" || strings.HasPrefix(n, "x-forwarded-") {
			delete(h, name)
		}
	}
}

// Failure classes. They are the only description of a transport failure that
// reaches the log: the raw error text is never logged or sent to the client.
const (
	classTimeout    = "timeout"            // a deadline expired
	classConnect    = "connect"            // could not connect to the upstream
	classTLS        = "tls"                // certificate or handshake failure
	classMalformed  = "malformed_response" // the upstream sent something that is not valid HTTP
	classConnClosed = "connection_closed"  // the upstream dropped the connection
	classUpstream   = "upstream"           // anything else
)

// classify maps a transport error to a fixed class. It may inspect the error
// text to decide, but never returns or logs any of it.
func classify(err error) string {
	var (
		netErr  net.Error
		opErr   *net.OpError
		certErr *tls.CertificateVerificationError
		hostErr x509.HostnameError
		authErr x509.UnknownAuthorityError
		invErr  x509.CertificateInvalidError
		recErr  tls.RecordHeaderError
	)
	text := err.Error()
	switch {
	case errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()):
		return classTimeout
	case errors.As(err, &certErr), errors.As(err, &hostErr), errors.As(err, &authErr), errors.As(err, &invErr), errors.As(err, &recErr),
		strings.Contains(text, "tls:"), strings.Contains(text, "x509:"), strings.Contains(text, "HTTP response to HTTPS client"):
		return classTLS
	case errors.As(err, &opErr) && opErr.Op == "dial":
		return classConnect
	case strings.Contains(text, "malformed HTTP"), strings.Contains(text, "transport connection broken"),
		strings.Contains(text, "malformed MIME"), strings.Contains(text, "invalid header"),
		strings.Contains(text, "headers exceeded"), strings.Contains(text, "chunk"):
		return classMalformed
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, syscall.ECONNRESET),
		strings.Contains(text, "server closed idle connection"):
		return classConnClosed
	}
	return classUpstream
}

// safeMethod returns the request method only if it is one of the standard
// ones. The method is client-controlled, so anything else is logged as "OTHER".
func safeMethod(m string) string {
	switch m {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch,
		http.MethodDelete, http.MethodOptions, http.MethodTrace:
		return m
	}
	return "OTHER"
}

// errorHandler turns a failure that happens before any response byte was
// written into a safe status. The client body is a fixed phrase and the log line
// carries only the class and controlled metadata (route prefix and upstream name
// come from validated configuration). Failures after the response started never
// reach here: ReverseProxy aborts the connection instead, because a second
// status line cannot be sent; trackedBody logs those.
func (g *Gateway) errorHandler(rt *route) func(http.ResponseWriter, *http.Request, error) {
	return func(w http.ResponseWriter, r *http.Request, err error) {
		// Canceled (not DeadlineExceeded) means the client went away or the
		// connection was force-closed. There is nobody to answer.
		if errors.Is(r.Context().Err(), context.Canceled) {
			g.log.Info("client canceled request", "route", rt.prefix, "upstream", rt.upstream, "method", safeMethod(r.Method))
			panic(http.ErrAbortHandler)
		}
		observeAttempt(r.Context(), attemptFailure)
		class := classify(err)
		status, msg := http.StatusBadGateway, "bad gateway"
		if class == classTimeout {
			status, msg = http.StatusGatewayTimeout, "gateway timeout"
		}
		g.log.Warn("upstream request failed",
			"route", rt.prefix, "upstream", rt.upstream, "method", safeMethod(r.Method), "status", status, "class", class)
		http.Error(w, msg, status)
	}
}

// trackBody wraps each upstream response body so that a failure while it is
// being copied to the client (after the status was already sent, so no error
// response is possible) is still logged, classified, without any raw text.
func (g *Gateway) trackBody(rt *route) func(*http.Response) error {
	return func(res *http.Response) error {
		method := ""
		if res.Request != nil {
			result := attemptSuccess
			if res.StatusCode >= 500 {
				result = attemptFailure
			}
			observeAttempt(res.Request.Context(), result)
			method = res.Request.Method
		}
		res.Body = &trackedBody{ReadCloser: res.Body, onErr: func(err error) {
			if errors.Is(err, context.Canceled) {
				g.log.Info("client canceled response", "route", rt.prefix, "upstream", rt.upstream, "method", safeMethod(method))
				return
			}
			g.log.Warn("response copy failed",
				"route", rt.prefix, "upstream", rt.upstream, "method", safeMethod(method), "status", res.StatusCode, "class", classify(err))
		}}
		return nil
	}
}

// trackedBody reports the first read error of an upstream response body. Reads
// come from the single goroutine copying the response, so no locking is needed.
type trackedBody struct {
	io.ReadCloser
	onErr  func(error)
	failed bool
}

func (b *trackedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && err != io.EOF && !b.failed {
		b.failed = true
		b.onErr(err)
	}
	return n, err
}
