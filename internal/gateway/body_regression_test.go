package gateway

import (
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// finalErrorBody returns the terminal error with the final bytes rather than
// on a subsequent Read. A reader is allowed to return both data and an error.
type finalErrorBody struct {
	*strings.Reader
	err error
}

func (b *finalErrorBody) Read(p []byte) (int, error) {
	n, err := b.Reader.Read(p)
	if b.Reader.Len() == 0 {
		return n, b.err
	}
	return n, err
}

func (*finalErrorBody) Close() error { return nil }

func TestReadBodyPreservesTerminalErrors(t *testing.T) {
	const limit = 64
	for _, tc := range []struct {
		name     string
		data     string
		declared int64
		together bool
	}{
		{"short unknown, separate error", "abc", -1, false},
		{"short unknown, simultaneous error", "abc", -1, true},
		{"exact limit, separate error", strings.Repeat("a", limit), -1, false},
		{"exact limit, simultaneous error", strings.Repeat("a", limit), -1, true},
		{"fixed length, simultaneous error", "abc", 3, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var body io.ReadCloser = &failingBody{data: tc.data, err: io.ErrUnexpectedEOF}
			if tc.together {
				body = &finalErrorBody{Reader: strings.NewReader(tc.data), err: io.ErrUnexpectedEOF}
			}
			data, err := readBody(httptest.NewRecorder(), body, tc.declared, limit)
			if !errors.Is(err, io.ErrUnexpectedEOF) || data != nil {
				t.Fatalf("data length=%d err=%v, want nil data and unexpected EOF", len(data), err)
			}
		})
	}
}

func TestReadBodyAcceptsCleanEOFWithFinalBytes(t *testing.T) {
	const limit = 64
	for _, data := range []string{"", "abc", strings.Repeat("a", limit)} {
		body := &finalErrorBody{Reader: strings.NewReader(data), err: io.EOF}
		got, err := readBody(httptest.NewRecorder(), body, -1, limit)
		if err != nil || string(got) != data || cap(got) != limit {
			t.Fatalf("length=%d capacity=%d err=%v, want length=%d capacity=%d", len(got), cap(got), err, len(data), limit)
		}
	}
}

func TestMalformedChunkedBodyNeverReachesUpstream(t *testing.T) {
	const limit = 64
	up := newStub(t, "up", nil)
	e := start(t, bodyCfg(up.URL, limit))

	for _, tc := range []struct {
		name string
		wire string
	}{
		{"truncated chunk payload", "5\r\nabc"},
		{"missing terminating chunk", "3\r\nabc\r\n"},
		{"invalid chunk size", "z\r\n"},
		{"full buffer missing terminating chunk", "40\r\n" + strings.Repeat("a", limit) + "\r\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := net.Dial("tcp", e.addr)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			if err := c.SetDeadline(time.Now().Add(wait)); err != nil {
				t.Fatal(err)
			}
			if _, err := io.WriteString(c, "POST /svc/x HTTP/1.1\r\nHost: x\r\nConnection: close\r\nTransfer-Encoding: chunked\r\n\r\n"+tc.wire); err != nil {
				t.Fatal(err)
			}
			// End the request without closing the read side. This exercises
			// the invalid-body response rather than a complete client disconnect.
			if err := c.(*net.TCPConn).CloseWrite(); err != nil {
				t.Fatal(err)
			}
			resp, _ := readResp(t, c)
			if resp.StatusCode != http.StatusBadRequest {
				t.Errorf("status=%d, want 400", resp.StatusCode)
			}
			eventually(t, "reservation released", func() bool { return e.gw.budget.inUse() == 0 })
			if up.hits() != 0 {
				t.Fatalf("malformed body reached upstream: %d hits", up.hits())
			}
		})
	}

	// A valid request still works after the rejected uploads.
	resp, _ := raw(t, e.addr, "POST /svc/x HTTP/1.1\r\nHost: x\r\nConnection: close\r\nTransfer-Encoding: chunked\r\n\r\n3\r\nabc\r\n0\r\n\r\n")
	if resp.StatusCode != http.StatusOK || up.hits() != 1 || up.last().Body != "abc" {
		t.Fatalf("valid control failed: status=%d hits=%d", resp.StatusCode, up.hits())
	}
	eventually(t, "valid reservation released", func() bool { return e.gw.budget.inUse() == 0 })
}
