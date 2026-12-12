package client

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type seen struct {
	mu     sync.Mutex
	ids    []string
	bodies []string
	auth   []string
}

func (s *seen) record(r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	s.ids = append(s.ids, r.Header.Get("Dubi-Request-ID"))
	s.bodies = append(s.bodies, string(body))
	s.auth = append(s.auth, r.Header.Get("Authorization"))
	s.mu.Unlock()
}

func newTestClient(t *testing.T, endpoints ...string) *Client {
	t.Helper()
	c, err := New(Options{RandomRequestIDs: true, Endpoints: endpoints, Token: "tok", RetryDelay: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestRetryKeepsRequestIDAndBody(t *testing.T) {
	var s seen
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.record(r)
		calls++
		if calls < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"code":"busy","message":"try later"}`)
			return
		}
		_, _ = io.WriteString(w, `{"version":"v2"}`)
	}))
	defer server.Close()
	c := newTestClient(t, server.URL)
	var out struct{ Version string }
	err := c.Do(context.Background(), Request{Method: "PUT", Path: "/v1/cache/entry", Body: map[string]any{"value": "x"}, RequestID: "req-1"}, &out)
	if err != nil || out.Version != "v2" {
		t.Fatalf("Do = %v, %+v", err, out)
	}
	if len(s.ids) != 3 {
		t.Fatalf("attempts = %d", len(s.ids))
	}
	for i := range s.ids {
		if s.ids[i] != "req-1" || s.bodies[i] != s.bodies[0] || s.auth[i] != "Bearer tok" {
			t.Fatalf("attempt %d changed identity: %q %q %q", i, s.ids[i], s.bodies[i], s.auth[i])
		}
	}
}

func TestDefinitiveRejectionIsNotRetriedOrUncertain(t *testing.T) {
	var s seen
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.record(r)
		w.WriteHeader(http.StatusConflict)
		_, _ = io.WriteString(w, `{"code":"version_conflict","message":"changed"}`)
	}))
	defer server.Close()
	err := newTestClient(t, server.URL).Do(context.Background(), Request{Method: "PUT", Path: "/x", Body: 1, RequestID: "req-2"}, nil)
	var failure *Error
	if !errors.As(err, &failure) || failure.Code != "version_conflict" || failure.Uncertain || failure.RequestID != "req-2" {
		t.Fatalf("error = %#v", err)
	}
	if len(s.ids) != 1 {
		t.Fatalf("definitive rejection retried %d times", len(s.ids))
	}
}

func TestOutcomeUnknownStaysUncertainAfterRetries(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"code":"outcome_unknown"}`)
	}))
	defer server.Close()
	err := newTestClient(t, server.URL).Do(context.Background(), Request{Method: "PUT", Path: "/x", Body: 1, RequestID: "req-3"}, nil)
	var failure *Error
	if !errors.As(err, &failure) || !failure.Uncertain {
		t.Fatalf("error = %#v", err)
	}
}

func TestLaterDefinitiveAnswerSettlesUncertainty(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"code":"outcome_unknown"}`)
			return
		}
		w.WriteHeader(http.StatusConflict)
		_, _ = io.WriteString(w, `{"code":"version_conflict"}`)
	}))
	defer server.Close()
	err := newTestClient(t, server.URL).Do(context.Background(), Request{Method: "PUT", Path: "/x", Body: 1, RequestID: "req-4"}, nil)
	var failure *Error
	if !errors.As(err, &failure) || failure.Uncertain || failure.Code != "version_conflict" {
		t.Fatalf("error = %#v", err)
	}
}

func TestMalformedSuccessIsUncertainForWrites(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"version":`)
	}))
	defer server.Close()
	c, _ := New(Options{RandomRequestIDs: true, Endpoints: []string{server.URL}, Token: "tok", MaxAttempts: 1})
	var out struct{ Version string }
	err := c.Do(context.Background(), Request{Method: "PUT", Path: "/x", Body: 1, RequestID: "req-5"}, &out)
	var failure *Error
	if !errors.As(err, &failure) || !failure.Uncertain {
		t.Fatalf("write error = %#v", err)
	}
	err = c.Do(context.Background(), Request{Method: "GET", Path: "/x"}, &out)
	if !errors.As(err, &failure) || failure.Uncertain {
		t.Fatalf("read error = %#v", err)
	}
}

func TestRefusedDialIsCertainAndRotatesEndpoint(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	dead := "http://" + listener.Addr().String()
	listener.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{}`)
	}))
	defer server.Close()
	c := newTestClient(t, dead, server.URL)
	if err := c.Do(context.Background(), Request{Method: "PUT", Path: "/x", Body: 1, RequestID: "req-6"}, nil); err != nil {
		t.Fatalf("rotation to live endpoint failed: %v", err)
	}
	only := newTestClient(t, dead)
	err = only.Do(context.Background(), Request{Method: "PUT", Path: "/x", Body: 1, RequestID: "req-7"}, nil)
	var failure *Error
	if !errors.As(err, &failure) || failure.Uncertain {
		t.Fatalf("refused dial = %#v", err)
	}
}

func TestRetryAfterAndContextDeadline(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "5")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	started := time.Now()
	err := newTestClient(t, server.URL).Do(ctx, Request{Method: "GET", Path: "/x"}, nil)
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(started) > 2*time.Second {
		t.Fatalf("Retry-After wait ignored the deadline: %v after %v", err, time.Since(started))
	}
}

func TestRedirectIsRefused(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("redirect followed with credentials")
	}))
	defer target.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer server.Close()
	if err := newTestClient(t, server.URL).Do(context.Background(), Request{Method: "GET", Path: "/x"}, nil); err == nil {
		t.Fatal("redirect treated as success")
	}
}

func TestOptionsValidation(t *testing.T) {
	for _, o := range []Options{
		{Endpoints: []string{"https://a"}},
		{Token: "t"},
		{Endpoints: []string{"https://a/path"}, Token: "t"},
		{Endpoints: []string{"ftp://a"}, Token: "t"},
		{Endpoints: []string{"https://a"}, Token: "bad token"},
		{Endpoints: []string{"https://a"}, Token: "t", CA: []byte("not pem")},
	} {
		if _, err := New(o); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("New(%+v) = %v", o, err)
		}
	}
	c, err := New(Options{RandomRequestIDs: true, Endpoints: []string{"node:7714"}, Token: "t"})
	if err != nil || !strings.HasPrefix(c.Endpoints()[0], "https://node:7714") {
		t.Fatalf("bare endpoint = %v, %v", c, err)
	}
}
