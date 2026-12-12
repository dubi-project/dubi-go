package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// flaky answers outcome_unknown to the first n requests, then ok.
type flaky struct {
	mu       sync.Mutex
	n        int
	answer   string
	errBody  string
	ids      []string
	bodies   []string
	paths    []string
	contents []string
}

func (f *flaky) server(t *testing.T) *Client {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.ids = append(f.ids, r.Header.Get("Dubi-Request-ID"))
		f.bodies = append(f.bodies, string(body))
		f.paths = append(f.paths, r.URL.RequestURI())
		f.contents = append(f.contents, r.Header.Get("Content-Type"))
		fail := f.n > 0
		f.n--
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if fail {
			w.WriteHeader(503)
			if f.errBody != "" {
				_, _ = io.WriteString(w, f.errBody)
				return
			}
			_, _ = io.WriteString(w, `{"code":"outcome_unknown","message":"may have committed"}`)
			return
		}
		_, _ = io.WriteString(w, f.answer)
	}))
	t.Cleanup(s.Close)
	c, err := New(Options{RandomRequestIDs: true, Endpoints: []string{s.URL}, Token: "tok", MaxAttempts: 1})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func (f *flaky) sameRequests(t *testing.T) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.ids) < 2 {
		t.Fatalf("expected a resend, got %d requests", len(f.ids))
	}
	for i := range f.ids {
		if f.ids[i] != f.ids[0] || f.bodies[i] != f.bodies[0] || f.paths[i] != f.paths[0] || f.contents[i] != f.contents[0] {
			t.Fatalf("resend %d differs:\n id %q vs %q\n body %q vs %q\n path %q vs %q", i, f.ids[i], f.ids[0], f.bodies[i], f.bodies[0], f.paths[i], f.paths[0])
		}
	}
}

func TestCachePutResendWithTTLKeepsDeadline(t *testing.T) {
	f := &flaky{n: 1, answer: `{"request_id":"x","version":"v1"}`}
	c := f.server(t)
	_, err := c.Cache().Put(context.Background(), "k", []byte("v"), TTL(time.Hour))
	if !errors.Is(err, ErrUncertain) {
		t.Fatalf("Put = %v", err)
	}
	var failure *Error
	if !errors.As(err, &failure) || !failure.Retryable() || failure.RequestID == "" {
		t.Fatalf("error = %#v", err)
	}
	time.Sleep(5 * time.Millisecond) // a recomputed TTL would change expires_at
	result, err := Resend[WriteResult](context.Background(), err)
	if err != nil || result.Version != "v1" {
		t.Fatalf("Resend = %+v, %v", result, err)
	}
	f.sameRequests(t)
	if !strings.Contains(f.bodies[0], `"request_id":"`+failure.RequestID+`"`) {
		t.Fatalf("Cache body lacks its request ID: %s", f.bodies[0])
	}
}

func TestIncrementResendReturnsCounter(t *testing.T) {
	f := &flaky{n: 1, answer: `{"request_id":"x","version":"v1","value":"7"}`}
	c := f.server(t)
	_, err := c.Cache().Increment(context.Background(), "n", 7)
	result, err := Resend[CounterResult](context.Background(), err)
	if err != nil || result.Value != 7 {
		t.Fatalf("Resend = %+v, %v", result, err)
	}
	f.sameRequests(t)
	if _, err := Resend[WriteResult](context.Background(), &Error{Code: "busy"}); !errors.Is(err, ErrNotResendable) {
		t.Fatalf("Resend of a definitive error = %v", err)
	}
}

func TestConfigResendCarriesReference(t *testing.T) {
	f := &flaky{n: 1, answer: `{"request_id":"x","version":"v2"}`,
		errBody: `{"code":"outcome_unknown","reference":{"tenant_id":"t","key":"k","origin_group_id":"g","request_id":"x","fingerprint":"f"}}`}
	c := f.server(t)
	_, err := c.Config().Put(context.Background(), "k", []byte("v"))
	result, err := Resend[WriteResult](context.Background(), err)
	if err != nil || result.Version != "v2" {
		t.Fatalf("Resend = %+v, %v", result, err)
	}
	if len(f.bodies) != 2 || strings.Contains(f.bodies[0], "reference") || !strings.Contains(f.bodies[1], `"origin_group_id":"g"`) || f.ids[0] != f.ids[1] {
		t.Fatalf("bodies = %q", f.bodies)
	}
}

func TestFileUploadResendRewindsBody(t *testing.T) {
	f := &flaky{n: 1, answer: `{"id":"0001","file":"a.txt","revision":"r1","size":5,"request_id":"x","replayed":false}`}
	c := f.server(t)
	body := bytes.NewReader([]byte("xxhello"))
	_, _ = body.Seek(2, io.SeekStart) // upload starts mid-stream
	_, err := c.Bucket("b").Put(context.Background(), "a.txt", body, ContentType("text/plain"), Tags(map[string]string{"t": "1"}))
	result, err := Resend[FileWrite](context.Background(), err)
	if err != nil || result.Revision != "r1" {
		t.Fatalf("Resend = %+v, %v", result, err)
	}
	f.sameRequests(t)
	if f.bodies[1] != "hello" {
		t.Fatalf("resent body = %q", f.bodies[1])
	}
	// A plain reader cannot be replayed: no automatic retry, no Resend.
	g := &flaky{n: 1, answer: `{}`}
	c = g.server(t)
	_, err = c.Bucket("b").Put(context.Background(), "a.txt", io.MultiReader(strings.NewReader("hello")))
	if !errors.Is(err, ErrUncertain) {
		t.Fatalf("stream upload = %v", err)
	}
	if _, err := Resend[FileWrite](context.Background(), err); !errors.Is(err, ErrNotResendable) {
		t.Fatalf("stream Resend = %v", err)
	}
}

func TestLogAppendPartialResult(t *testing.T) {
	f := &flaky{n: 1, answer: `{"logbase_id":"lb","items":[{"index":0,"id":"a","status":"committed"},{"index":1,"id":"b","status":"committed"}],"complete":true}`,
		errBody: `{"code":"outcome_unknown","append_result":{"logbase_id":"lb","items":[{"index":0,"id":"a","status":"committed"},{"index":1,"status":"pending"}],"complete":false}}`}
	c := f.server(t)
	records := []any{map[string]any{"_msg": "one"}, json.RawMessage(`{"_msg":"two"}`)}
	partial, err := c.Logbase("").Append(context.Background(), records)
	var appendErr *AppendError
	if !errors.As(err, &appendErr) || !errors.Is(err, ErrUncertain) || len(partial.Items) != 2 || partial.Items[0].ID != "a" {
		t.Fatalf("Append = %+v, %v", partial, err)
	}
	result, err := Resend[AppendResult](context.Background(), err)
	if err != nil || !result.Complete || result.RequestID != partial.RequestID {
		t.Fatalf("Resend = %+v, %v", result, err)
	}
	f.sameRequests(t)
	if f.contents[0] != "application/x-ndjson" || f.bodies[0] != "{\"_msg\":\"one\"}\n{\"_msg\":\"two\"}\n" {
		t.Fatalf("append wire = %q %q", f.contents[0], f.bodies[0])
	}
}

func TestBatchWriteFailureIsUncertainAndResendable(t *testing.T) {
	f := &flaky{n: 1, errBody: `{"code":"unavailable"}`, answer: `{"items":[{"key":"a","result":{"request_id":"r-a","version":"1"}},{"key":"b","error":{"code":"version_conflict"}}]}`}
	c := f.server(t)
	items := []CachePut{{Key: "a", Value: []byte("1")}, {Key: "b", Value: []byte("2"), Version: "old"}}
	_, err := c.Cache().PutMany(context.Background(), items)
	if !errors.Is(err, ErrUncertain) || items[0].RequestID == "" {
		t.Fatalf("PutMany = %v, %+v", err, items)
	}
	out, err := Resend[[]CacheWrite](context.Background(), err)
	if err != nil || out[0].Err != nil || !errors.Is(out[1].Err, ErrVersionConflict) || errors.Is(out[1].Err, ErrUncertain) {
		t.Fatalf("Resend = %+v, %v", out, err)
	}
	f.sameRequests(t)
}

func TestOptionsAreCheckedPerCall(t *testing.T) {
	c, _ := New(Options{RandomRequestIDs: true, Endpoints: []string{"https://example.invalid"}, Token: "t"})
	ctx := context.Background()
	if _, err := c.Cache().Get(ctx, "k", TTL(time.Hour)); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("TTL on Get = %v", err)
	}
	if _, err := c.Cache().Put(ctx, "k", nil, IfAbsent(), IfVersion("v")); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("IfAbsent+IfVersion = %v", err)
	}
	if _, err := c.Config().Put(ctx, "k", nil, WithRequestID("bad id")); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("bad request ID = %v", err)
	}
	if _, err := c.Config().Resolve(ctx, "plain"); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("Resolve without slash = %v", err)
	}
}

func TestFromEnv(t *testing.T) {
	t.Setenv("DUBI_ENDPOINT", "a:7714, https://b:7714")
	t.Setenv("DUBI_TOKEN", " tok ")
	t.Setenv("DUBI_CA", "")
	c, err := FromEnv()
	if err != nil || len(c.Endpoints()) != 2 || c.Endpoints()[0] != "https://a:7714" || c.token != "tok" {
		t.Fatalf("FromEnv = %+v, %v", c, err)
	}
	t.Setenv("DUBI_CA", "/missing.pem")
	if _, err := FromEnv(); err == nil {
		t.Fatal("unreadable DUBI_CA accepted")
	}
	t.Setenv("DUBI_CA", "")
	t.Setenv("DUBI_TOKEN", "")
	if _, err := FromEnv(); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("missing Token = %v", err)
	}
}
