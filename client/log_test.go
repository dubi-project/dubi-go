package client

import (
	"bytes"
	"compress/gzip"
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

// logServer records every request and answers from a per-path script.
type logServer struct {
	mu       sync.Mutex
	requests []logRequest
	answer   func(n int, r logRequest, w http.ResponseWriter) bool // true: handled
}

type logRequest struct {
	Method, Path, RequestID, Encoding string
	Body                              string
}

func (s *logServer) client(t *testing.T, attempts int) *Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if r.Header.Get("Content-Encoding") == "gzip" {
			if z, err := gzip.NewReader(bytes.NewReader(raw)); err == nil {
				raw, _ = io.ReadAll(z)
			}
		}
		req := logRequest{r.Method, r.URL.RequestURI(), r.Header.Get("Dubi-Request-ID"), r.Header.Get("Content-Encoding"), string(raw)}
		s.mu.Lock()
		s.requests = append(s.requests, req)
		n := len(s.requests)
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if s.answer != nil && s.answer(n, req, w) {
			return
		}
		_, _ = io.WriteString(w, `{}`)
	}))
	t.Cleanup(server.Close)
	c, err := New(Options{RandomRequestIDs: true, Endpoints: []string{server.URL}, Token: "tok", MaxAttempts: attempts, RetryDelay: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func (s *logServer) all() []logRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]logRequest(nil), s.requests...)
}

func TestLogAppendGzipRetriesKeepIDAndBytes(t *testing.T) {
	s := &logServer{answer: func(n int, r logRequest, w http.ResponseWriter) bool {
		if n == 1 {
			w.WriteHeader(503)
			_, _ = io.WriteString(w, `{"code":"outcome_unknown","append_result":{"items":[{"index":0,"id":"original","status":"committed"}]}}`)
			return true
		}
		_, _ = io.WriteString(w, `{"logbase_id":"lb","complete":true,"items":[{"index":0,"id":"original","status":"committed"}]}`)
		return true
	}}
	c := s.client(t, 3)
	record := json.RawMessage(`{"_msg":"` + strings.Repeat("x", 500) + `","n":9007199254740993}`)
	result, err := c.Logbase("app").Append(context.Background(), []any{record}, Gzip())
	if err != nil || !result.Complete || result.Items[0].ID != "original" {
		t.Fatalf("Append = %+v, %v", result, err)
	}
	got := s.all()
	if len(got) != 2 || got[0].RequestID == "" || got[0].RequestID != got[1].RequestID || got[0].Body != got[1].Body {
		t.Fatalf("retry changed the request: %+v", got)
	}
	if got[0].Encoding != "gzip" || !strings.Contains(got[0].Body, "9007199254740993") {
		t.Fatalf("wire = %q %q", got[0].Encoding, got[0].Body[:40])
	}
}

func TestLogAppendRejectsIncompleteSuccess(t *testing.T) {
	s := &logServer{answer: func(n int, r logRequest, w http.ResponseWriter) bool {
		_, _ = io.WriteString(w, `{"logbase_id":"lb","complete":true,"items":[{"index":0,"id":"one","status":"pending"}]}`)
		return true
	}}
	_, err := s.client(t, 1).Logbase("").Append(context.Background(), []any{map[string]any{"a": 1}})
	if !errors.Is(err, ErrUncertain) {
		t.Fatalf("an inconsistent success must be uncertain: %v", err)
	}
}

func TestLogWriterBackpressureAndClose(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	s := &logServer{answer: func(n int, r logRequest, w http.ResponseWriter) bool {
		close(entered)
		<-release
		_, _ = io.WriteString(w, `{"logbase_id":"lb","complete":true,"items":[{"index":0,"id":"one","status":"committed"},{"index":1,"id":"two","status":"committed"}]}`)
		return true
	}}
	w, err := s.client(t, 1).Logbase("app").NewWriter(WriterOptions{BatchRecords: 2, PendingRecords: 2, FlushInterval: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	a, err := w.Submit(ctx, map[string]any{"_msg": "one"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := w.Submit(ctx, json.RawMessage(`{"_msg":"two"}`))
	if err != nil {
		t.Fatal(err)
	}
	<-entered
	if _, err := w.Submit(ctx, map[string]any{}); !errors.Is(err, ErrBackpressure) {
		t.Fatalf("full queue = %v", err)
	}
	short, stop := context.WithTimeout(ctx, time.Millisecond)
	defer stop()
	if _, err := a.Wait(short); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Wait = %v", err)
	}
	if err := w.Close(short); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Close = %v", err)
	}
	if _, err := w.Submit(ctx, map[string]any{}); !errors.Is(err, ErrWriterClosed) {
		t.Fatalf("Submit after Close = %v", err)
	}
	close(release)
	for i, r := range []*Receipt{a, b} {
		if item, err := r.Wait(ctx); err != nil || item.Index != i || item.Status != "committed" {
			t.Fatalf("receipt %d = %+v, %v", i, item, err)
		}
	}
	if err := w.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if stats := w.Statistics(); stats.PendingRecords != 0 || stats.PendingBytes != 0 || !stats.Closed {
		t.Fatalf("statistics = %+v", stats)
	}
	if _, err := s.client(t, 1).Logbase("").NewWriter(WriterOptions{BatchRecords: 2000}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("invalid options = %v", err)
	}
}

func TestLogWriterPartialFailureIsResendable(t *testing.T) {
	s := &logServer{answer: func(n int, r logRequest, w http.ResponseWriter) bool {
		if n == 1 {
			w.WriteHeader(503)
			_, _ = io.WriteString(w, `{"code":"outcome_unknown","append_result":{"logbase_id":"lb","complete":false,"items":[{"index":0,"id":"one","status":"committed"},{"index":1,"status":"pending"}]}}`)
			return true
		}
		_, _ = io.WriteString(w, `{"logbase_id":"lb","complete":true,"items":[{"index":0,"id":"one","status":"committed"},{"index":1,"id":"two","status":"committed"}]}`)
		return true
	}}
	w, _ := s.client(t, 1).Logbase("app").NewWriter(WriterOptions{BatchRecords: 2})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	a, _ := w.Submit(ctx, map[string]any{"n": 1})
	b, _ := w.Submit(ctx, map[string]any{"n": 2})
	if item, err := a.Wait(ctx); err != nil || item.ID != "one" {
		t.Fatalf("committed record = %+v, %v", item, err)
	}
	_, err := b.Wait(ctx)
	var appendErr *AppendError
	if !errors.As(err, &appendErr) || !errors.Is(err, ErrUncertain) {
		t.Fatalf("pending record = %v", err)
	}
	result, err := Resend[AppendResult](ctx, err)
	if err != nil || !result.Complete {
		t.Fatalf("Resend = %+v, %v", result, err)
	}
	if got := s.all(); len(got) != 2 || got[0].RequestID != got[1].RequestID || got[0].Body != got[1].Body {
		t.Fatalf("resend changed the batch: %+v", got)
	}
	_ = w.Close(ctx)
}

func TestLogAPIRoutesAndWire(t *testing.T) {
	s := &logServer{}
	c := s.client(t, 1)
	lb := c.Logbase("app")
	ctx := context.Background()
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	q := LogQuery{Query: `level:="error"`, Start: start, Limit: 10}
	agg := LogAggregate{LogQuery: q, Metrics: []LogMetric{{Op: "count", As: "n"}}, GroupBy: []string{"service"}, Interval: time.Minute, TopN: 5}
	calls := []struct {
		path  string
		write bool
		call  func() error
		body  string // substring of the wire body
	}{
		{"/v1/log/logbases/app/query", false, func() error { _, e := lb.Query(ctx, q); return e }, `"start":"2026-12-01T00:00:00Z","limit":10,"fields":null`},
		{"/v1/log/logbases/app/validate-query", false, func() error { return lb.ValidateQuery(ctx, q) }, `"query":"level:=\"error\""`},
		{"/v1/log/logbases/app/explain-query", false, func() error { _, e := lb.ExplainQuery(ctx, q); return e }, ""},
		{"/v1/log/logbases/app/field-values", false, func() error { _, e := lb.FieldValues(ctx, "level", q); return e }, `"field":"level"`},
		{"/v1/log/logbases/app/aggregate", false, func() error { _, e := lb.Aggregate(ctx, agg); return e }, `"group_by":["service"],"interval_seconds":60,"top_n":5`},
		{"/v1/log/logbases/app/export", false, func() error { _, e := lb.Export(ctx, q); return e }, ""},
		{"/v1/log/logbases/app/tail", false, func() error { _, e := lb.Tail(ctx, q); return e }, ""},
		{"/v1/log/logbases/app/context", false, func() error {
			_, e := lb.Context(ctx, LogContextRequest{ID: "r1", Time: "t", Before: 2, Window: time.Hour})
			return e
		}, `"window_seconds":3600`},
		{"/v1/log/logbases/app/create-export", true, func() error { _, e := lb.CreateExport(ctx, q, LogJobOptions{Run: time.Minute}); return e }, `"run_seconds":60`},
		{"/v1/log/logbases/app/create-aggregate", true, func() error {
			_, e := lb.CreateAggregate(ctx, agg, LogJobOptions{ResultTTL: time.Hour})
			return e
		}, `"interval_seconds":60,"top_n":5,"result_ttl_seconds":3600`},
		{"/v1/log/logbases/app/export-status", false, func() error { _, e := lb.Job(ctx, "j1"); return e }, `{"id":"j1"}`},
		{"/v1/log/logbases/app/cancel-export", true, func() error { _, e := lb.CancelJob(ctx, "j1"); return e }, `{"id":"j1"}`},
		{"/v1/log/logbases/app/retry-job", true, func() error { _, e := lb.RetryJob(ctx, "j1"); return e }, `{"id":"j1"}`},
		{"/v1/log/logbases/app/export-part", false, func() error { _, e := lb.ExportPart(ctx, "j1", 2); return e }, `{"id":"j1","part":2}`},
		{"/v1/log/logbases/app/aggregate-result", false, func() error { _, e := lb.AggregateResult(ctx, "j1"); return e }, `{"id":"j1"}`},
		{"/v1/log/logbases/app/jobs", false, func() error { _, e := lb.Jobs(ctx, LogJobList{State: "done"}); return e }, `{"state":"done"}`},
		{"/v1/log/logbases/app/status", false, func() error { _, e := lb.Status(ctx); return e }, `{}`},
		{"/v1/log/logbases/app/retention", true, func() error { _, e := lb.SetRetention(ctx, 48*time.Hour); return e }, `{"retention_seconds":172800}`},
		{"/v1/log/logbases/app/purge", true, func() error { _, e := lb.Purge(ctx); return e }, `{}`},
		{"/v1/log/logbases/app/retire", true, func() error { _, e := lb.Retire(ctx); return e }, `{}`},
		{"/v1/log/logbases/app/rebuild-index", true, func() error { _, e := lb.RebuildIndex(ctx); return e }, ""},
		{"/v1/log/logbases/app/retry-maintenance", true, func() error { _, e := lb.RetryMaintenance(ctx); return e }, ""},
		{"/v1/log/logbases/app/maintenance-tasks", false, func() error { _, e := lb.MaintenanceTasks(ctx); return e }, ""},
		{"/v1/log/logbases/app/backlog", false, func() error { _, e := lb.Backlog(ctx, "c1", true); return e }, `{"cursor":"c1","include_ingestion_age":true}`},
		{"/v1/log/logbases/app/put-alert-rule", true, func() error {
			_, e := lb.PutAlertRule(ctx, LogAlertRule{Name: "errors", Query: "level:=error", Enabled: true, Window: 5 * time.Minute, Every: time.Minute, Threshold: 3})
			return e
		}, `"window_seconds":300,"every_seconds":60,"threshold":3`},
		{"/v1/log/logbases/app/delete-alert-rule", true, func() error { return lb.DeleteAlertRule(ctx, "rule1") }, `{"id":"rule1"}`},
		{"/v1/log/logbases/app/alert-rules", false, func() error { _, e := lb.AlertRules(ctx, 20, "x"); return e }, `{"after":"x","limit":20}`},
		{"/v1/log/logbases/app/alert-events", false, func() error { _, e := lb.AlertEvents(ctx, 0, ""); return e }, `{}`},
	}
	for _, call := range calls {
		before := len(s.all())
		if err := call.call(); err != nil {
			t.Fatalf("%s: %v", call.path, err)
		}
		got := s.all()[before:]
		if len(got) != 1 {
			t.Fatalf("%s sent %d requests", call.path, len(got))
		}
		r := got[0]
		if r.Method != "POST" || r.Path != call.path || (r.RequestID != "") != call.write || !strings.Contains(r.Body, call.body) {
			t.Fatalf("%s: %+v", call.path, r)
		}
	}
}

func TestLogCursorReadsAreSentOnce(t *testing.T) {
	s := &logServer{answer: func(n int, r logRequest, w http.ResponseWriter) bool {
		w.WriteHeader(503)
		_, _ = io.WriteString(w, `{"code":"unavailable"}`)
		return true
	}}
	lb := s.client(t, 3).Logbase("app")
	if _, err := lb.Query(context.Background(), LogQuery{Cursor: "c1"}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Query = %v", err)
	}
	if n := len(s.all()); n != 1 {
		t.Fatalf("cursor read sent %d times", n)
	}
	if _, err := lb.Status(context.Background()); err == nil {
		t.Fatal("Status succeeded")
	}
	if n := len(s.all()); n != 4 {
		t.Fatalf("idempotent read sent %d times in all, want 1+3", n)
	}
}

func TestLogQueryPagesAndClose(t *testing.T) {
	s := &logServer{answer: func(n int, r logRequest, w http.ResponseWriter) bool {
		switch {
		case strings.HasSuffix(r.Path, "/cancel-read"):
			_, _ = io.WriteString(w, `{"cancelled":true}`)
		case !strings.Contains(r.Body, `"cursor"`):
			_, _ = io.WriteString(w, `{"records":[{"_id":"a"}],"next":"c1"}`)
		default:
			_, _ = io.WriteString(w, `{"records":[{"_id":"b"}],"next":"c2"}`)
		}
		return true
	}}
	lb := s.client(t, 1).Logbase("app")
	ctx := context.Background()
	pages := lb.QueryPages(LogQuery{Query: "x"})
	var ids []string
	for i := 0; i < 2 && pages.Next(ctx); i++ {
		ids = append(ids, pages.Page().Records[0].ID)
	}
	if err := pages.Close(ctx); err != nil || pages.Err() != nil || strings.Join(ids, ",") != "a,b" {
		t.Fatalf("pages = %v, %v, %v", ids, err, pages.Err())
	}
	got := s.all()
	last := got[len(got)-1]
	if !strings.HasSuffix(last.Path, "/cancel-read") || !strings.Contains(last.Body, `"cursor":"c2"`) || !strings.Contains(last.Body, `"mode":"query"`) {
		t.Fatalf("Close sent %+v", last)
	}
	if pages.Next(ctx) {
		t.Fatal("Next after Close")
	}
}

func TestObserveBacklogSumsOneSnapshot(t *testing.T) {
	s := &logServer{answer: func(n int, r logRequest, w http.ResponseWriter) bool {
		if strings.Contains(r.Body, `"cursor":"p2"`) {
			_, _ = io.WriteString(w, `{"snapshot_id":"s","observed_at":7,"records":5,"pending_records":2,"oldest_pending_ingested_at":"2026-12-01T00:00:00Z","complete":true}`)
		} else {
			_, _ = io.WriteString(w, `{"snapshot_id":"s","observed_at":7,"records":10,"pending_records":1,"oldest_pending_ingested_at":"2026-12-02T00:00:00Z","next":"p2"}`)
		}
		return true
	}}
	backlog, err := s.client(t, 1).Logbase("app").ObserveBacklog(context.Background(), false)
	if err != nil || !backlog.Complete || backlog.Records != 15 || backlog.PendingRecords != 3 || backlog.OldestPendingIngestedAt != "2026-12-01T00:00:00Z" {
		t.Fatalf("backlog = %+v, %v", backlog, err)
	}
}

func TestLogbasesListAndSuggestions(t *testing.T) {
	s := &logServer{answer: func(n int, r logRequest, w http.ResponseWriter) bool {
		if r.Method == "GET" {
			_, _ = io.WriteString(w, `{"logbases":[{"id":"lb1","name":"default"}],"next":"default"}`)
			return true
		}
		w.WriteHeader(400)
		_, _ = io.WriteString(w, `{"code":"invalid_request","message":"bad query","suggestions":["level:=\"error\""]}`)
		return true
	}}
	c := s.client(t, 1)
	page, err := c.Logbases(context.Background(), 10, "")
	if err != nil || len(page.Items) != 1 || page.Items[0].Name != "default" || page.Next != "default" {
		t.Fatalf("Logbases = %+v, %v", page, err)
	}
	err = c.Logbase("").ValidateQuery(context.Background(), LogQuery{Query: "level=error"})
	var failure *Error
	if !errors.As(err, &failure) || !errors.Is(err, ErrInvalidRequest) || len(failure.Suggestions) != 1 {
		t.Fatalf("ValidateQuery = %v", err)
	}
}
