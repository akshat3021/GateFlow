package main

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func serve(t *testing.T) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(newHandler("users", log.New(io.Discard, "", 0)))
	t.Cleanup(ts.Close)
	return ts
}

func do(t *testing.T, method, url, body string, headers ...string) (*http.Response, reply, string) {
	t.Helper()
	req, _ := http.NewRequest(method, url, strings.NewReader(body))
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var r reply
	_ = json.Unmarshal(raw, &r)
	return resp, r, string(raw)
}

func TestEchoesIdentityMethodPathQueryAndBody(t *testing.T) {
	ts := serve(t)
	resp, r, _ := do(t, "POST", ts.URL+"/42/a%20b?active=true&x=1&x=2", "hello body")
	if resp.StatusCode != 200 || resp.Header.Get("X-Mock-Service") != "users" {
		t.Fatalf("status %d, service header %q", resp.StatusCode, resp.Header.Get("X-Mock-Service"))
	}
	want := reply{Service: "users", Method: "POST", Path: "/42/a%20b", Query: "active=true&x=1&x=2", Body: "hello body", BodyBytes: 10, Host: r.Host}
	if r != want {
		t.Errorf("got %+v, want %+v", r, want)
	}
}

func TestDoesNotEchoCredentials(t *testing.T) {
	ts := serve(t)
	_, r, raw := do(t, "GET", ts.URL+"/", "", "Authorization", "Bearer topsecret", "Cookie", "s=cookiesecret",
		"X-Forwarded-For", "10.1.2.3", "X-Forwarded-Proto", "http")
	if strings.Contains(raw, "topsecret") || strings.Contains(raw, "cookiesecret") {
		t.Errorf("credentials were echoed: %s", raw)
	}
	if r.ForwardedFor != "10.1.2.3" || r.ForwardedProto != "http" {
		t.Errorf("forwarding headers not reported: %+v", r)
	}
}

func TestStatusControl(t *testing.T) {
	ts := serve(t)
	for _, code := range []int{200, 201, 404, 500, 503, 599} {
		resp, r, _ := do(t, "GET", ts.URL+"/?status="+strconv.Itoa(code), "")
		if resp.StatusCode != code || r.Service != "users" {
			t.Errorf("status=%d: got %d", code, resp.StatusCode)
		}
	}
	for _, bad := range []string{"abc", "99", "600", "-1", "1e3"} {
		if resp, _, _ := do(t, "GET", ts.URL+"/?status="+bad, ""); resp.StatusCode != http.StatusBadRequest {
			t.Errorf("status=%q: got %d, want 400", bad, resp.StatusCode)
		}
	}
}

func TestDelayIsBoundedAndHonoured(t *testing.T) {
	ts := serve(t)
	began := time.Now()
	resp, r, _ := do(t, "GET", ts.URL+"/?delay=150ms", "")
	if resp.StatusCode != 200 || r.DelayedMillis != 150 || time.Since(began) < 150*time.Millisecond {
		t.Errorf("delay not applied: status %d delayed_ms=%d elapsed=%v", resp.StatusCode, r.DelayedMillis, time.Since(began))
	}
	for _, bad := range []string{"11s", "1h", "-1s", "soon", "5"} {
		if resp, _, _ := do(t, "GET", ts.URL+"/?delay="+bad, ""); resp.StatusCode != http.StatusBadRequest {
			t.Errorf("delay=%q: got %d, want 400 (delays are bounded)", bad, resp.StatusCode)
		}
	}
}

func TestDelayStopsWhenTheClientCancels(t *testing.T) {
	ts := serve(t)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", ts.URL+"/?delay=10s", nil)
	began := time.Now()
	if resp, err := http.DefaultClient.Do(req); err == nil {
		resp.Body.Close()
		t.Fatal("expected the client to time out")
	}
	if time.Since(began) > 3*time.Second {
		t.Error("client did not time out promptly")
	}
}

func TestBodyIsTruncatedInTheEchoAndLimited(t *testing.T) {
	ts := serve(t)
	_, r, _ := do(t, "POST", ts.URL+"/", strings.Repeat("a", 5000))
	if !r.BodyTruncated || len(r.Body) != echoedBytes || r.BodyBytes != 5000 {
		t.Errorf("got truncated=%v len(body)=%d body_bytes=%d", r.BodyTruncated, len(r.Body), r.BodyBytes)
	}
	if resp, _, _ := do(t, "POST", ts.URL+"/", strings.Repeat("a", maxBody+1)); resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized body: got %d, want 413", resp.StatusCode)
	}
}
