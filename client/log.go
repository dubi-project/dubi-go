package client

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// Log API. Reads that continue a cursor (Query, Export, Tail, Aggregate,
// field discovery) are sent once: a lost response may have consumed the
// cursor, so they are never replayed automatically. Every other read retries
// like any idempotent call. Writes carry a request ID and can be resent.
//
// Timestamps in results are the server's integers: Unix nanoseconds unless a
// field says otherwise. Record times are RFC 3339 strings.

const logPath = "/v1/log/logbases"

// Log limits for one append.
const (
	MaxLogRecords = 1024
	MaxLogBytes   = 1 << 20
)

// Logbase is a handle on a Logbase, addressed by name. The "default" Logbase
// is created on first append.
type Logbase struct {
	c    *Client
	name string
}

// Logbase returns a handle on a Logbase; an empty name means "default".
func (c *Client) Logbase(name string) *Logbase {
	if name == "" {
		name = "default"
	}
	return &Logbase{c: c, name: name}
}

// Name returns the Logbase name.
func (l *Logbase) Name() string { return l.name }

// AppendItem is the persistence state of one appended record.
type AppendItem struct {
	Index  int    `json:"index"`
	ID     string `json:"id,omitempty"`
	Status string `json:"status"` // committed, or pending when not yet known
	Error  string `json:"error,omitempty"`
}

// AppendResult reports every record of an append. Complete is true when all
// records are committed.
type AppendResult struct {
	RequestID string       `json:"-"`
	LogbaseID string       `json:"logbase_id"`
	Items     []AppendItem `json:"items"`
	Complete  bool         `json:"complete"`
}

// AppendError is an append that did not complete; Result holds the records
// already committed. It wraps the *Error, so errors.Is(err, ErrUncertain)
// and Resend work as for any write.
type AppendError struct {
	Err    *Error
	Result AppendResult
}

func (e *AppendError) Error() string { return e.Err.Error() }
func (e *AppendError) Unwrap() error { return e.Err }

// Append adds records, each a JSON object (a map, a struct or
// json.RawMessage), to the Logbase. Records are never deduplicated by content;
// the request ID identifies retries of the same append. For many small
// records use a Writer, which batches them.
// Options: WithRequestID, Gzip.
func (l *Logbase) Append(ctx context.Context, records []any, opts ...Option) (AppendResult, error) {
	o, err := l.c.collect(opts, optRequestID|optGzip)
	if err != nil {
		return AppendResult{}, err
	}
	if len(records) == 0 || len(records) > MaxLogRecords {
		return AppendResult{}, invalid("an append holds 1-1024 records")
	}
	var body bytes.Buffer
	for i, record := range records {
		raw, ok := record.(json.RawMessage)
		if !ok {
			if raw, err = json.Marshal(record); err != nil {
				return AppendResult{}, invalid("record " + strconv.Itoa(i) + " cannot be encoded")
			}
		}
		raw = bytes.TrimSpace(raw)
		if len(raw) == 0 || raw[0] != '{' {
			return AppendResult{}, invalid("record " + strconv.Itoa(i) + " is not a JSON object")
		}
		// Compact also removes embedded newlines, keeping one record per line.
		if err := json.Compact(&body, raw); err != nil {
			return AppendResult{}, invalid("record " + strconv.Itoa(i) + " is not valid JSON")
		}
		body.WriteByte('\n')
	}
	if body.Len() > MaxLogBytes {
		return AppendResult{}, invalid("an append holds at most 1 MiB")
	}
	r := Request{Method: "POST", Path: l.path("/append"), Body: body.Bytes(), ContentType: "application/x-ndjson", RequestID: o.requestID}
	if o.gzip {
		if compressed := gzipped(body.Bytes()); compressed != nil {
			r.Body = compressed
			r.Header = http.Header{"Content-Encoding": {"gzip"}}
		}
	}
	count := len(records)
	result, err := writeCall(ctx, l.c, r, func(w AppendResult) (AppendResult, error) {
		w.RequestID = o.requestID
		if !validAppend(w, count, true) {
			return w, &Error{Code: CodeUnavailable, Message: "append result incomplete", RequestID: o.requestID, Uncertain: true}
		}
		return w, nil
	})
	if failure, ok := errors.AsType[*Error](err); ok {
		var partial struct {
			Result AppendResult `json:"append_result"`
		}
		if json.Unmarshal(failure.body, &partial) == nil && len(partial.Result.Items) > 0 && validAppend(partial.Result, count, false) {
			partial.Result.RequestID = o.requestID
			return partial.Result, &AppendError{Err: failure, Result: partial.Result}
		}
	}
	return result, err
}

// gzipped returns body compressed, or nil when compression does not help.
func gzipped(body []byte) []byte {
	var out bytes.Buffer
	writer, _ := gzip.NewWriterLevel(&out, gzip.BestSpeed)
	_, _ = writer.Write(body)
	if writer.Close() != nil || out.Len() >= len(body) {
		return nil
	}
	return out.Bytes()
}

// validAppend checks an append result against the records sent: indexes in
// range and unique, committed items with distinct IDs, and, for a complete
// result, every record committed.
func validAppend(r AppendResult, count int, complete bool) bool {
	if len(r.Items) > count || complete && (!r.Complete || len(r.Items) != count || r.LogbaseID == "") {
		return false
	}
	seen := make(map[int]bool, len(r.Items))
	ids := make(map[string]bool, len(r.Items))
	for _, item := range r.Items {
		if item.Index < 0 || item.Index >= count || seen[item.Index] {
			return false
		}
		seen[item.Index] = true
		if item.Status == "committed" {
			if item.ID == "" || ids[item.ID] {
				return false
			}
			ids[item.ID] = true
		} else if complete {
			return false
		}
	}
	return true
}

// AppendStatus returns the recorded state of an earlier append.
func (l *Logbase) AppendStatus(ctx context.Context, requestID string) (AppendResult, error) {
	body := struct {
		RequestID string `json:"request_id"`
	}{requestID}
	return readCall(ctx, l.c, Request{Method: "POST", Path: l.path("/append-status"), Body: body}, func(w AppendResult) (AppendResult, error) {
		w.RequestID = requestID
		return w, nil
	})
}

// LogQuery selects records. Query is the LogsQL-style filter, for example
// `service:="api" level:="error" timeout`; empty matches every record. Zero
// Start/End use the server default window (the last 15 minutes). Fields nil
// returns every field; an empty non-nil slice returns only the built-in ones.
type LogQuery struct {
	Query  string
	Start  time.Time
	End    time.Time
	Limit  int
	Cursor string
	Fields []string
}

type logQueryWire struct {
	Query  string   `json:"query,omitempty"`
	Start  string   `json:"start,omitempty"`
	End    string   `json:"end,omitempty"`
	Limit  int      `json:"limit,omitempty"`
	Cursor string   `json:"cursor,omitempty"`
	Fields []string `json:"fields"`
}

func (q LogQuery) wire() logQueryWire {
	w := logQueryWire{Query: q.Query, Limit: q.Limit, Cursor: q.Cursor, Fields: q.Fields}
	if !q.Start.IsZero() {
		w.Start = q.Start.UTC().Format(time.RFC3339Nano)
	}
	if !q.End.IsZero() {
		w.End = q.End.UTC().Format(time.RFC3339Nano)
	}
	return w
}

// LogRecord is one stored record. Field values are strings.
type LogRecord struct {
	ID         string            `json:"_id"`
	Time       string            `json:"_time"`
	IngestedAt string            `json:"_ingested_at"`
	Fields     map[string]string `json:"fields"`
}

// LogPage is one page of records, newest first. A non-empty Next continues
// it; Complete is false when the scan budget ran out. The remaining fields
// describe the work done.
type LogPage struct {
	Records          []LogRecord `json:"records"`
	Next             string      `json:"next"`
	Complete         bool        `json:"complete"`
	Scanned          int         `json:"scanned"`
	ReadBytes        int64       `json:"read_bytes"`
	SummaryBytes     int64       `json:"summary_bytes"`
	ExaminedBatches  int         `json:"examined_batches"`
	SkippedBatches   int         `json:"skipped_batches"`
	UnindexedBatches int         `json:"unindexed_batches"`
}

// Query reads one page of records. To read every page use QueryPages.
func (l *Logbase) Query(ctx context.Context, q LogQuery) (LogPage, error) {
	return logRead[LogPage](ctx, l, "/query", q.wire())
}

// FieldResult lists discovered field names or values. Complete is false when
// sampling or the budget cut it short.
type FieldResult struct {
	Values   []string `json:"values"`
	Complete bool     `json:"complete"`
}

// FieldNames discovers field names among records matching q.
func (l *Logbase) FieldNames(ctx context.Context, q LogQuery) (FieldResult, error) {
	return logRead[FieldResult](ctx, l, "/field-names", q.wire())
}

// FieldValues lists values of field among records matching q.
func (l *Logbase) FieldValues(ctx context.Context, field string, q LogQuery) (FieldResult, error) {
	return logRead[FieldResult](ctx, l, "/field-values", struct {
		logQueryWire
		Field string `json:"field"`
	}{q.wire(), field})
}

// ValidateQuery checks q without reading records. An invalid query fails
// with ErrInvalidRequest; the *Error's Suggestions may propose a fix.
func (l *Logbase) ValidateQuery(ctx context.Context, q LogQuery) error {
	_, err := logGet[struct {
		Valid bool `json:"valid"`
	}](ctx, l, "/validate-query", q.wire())
	return err
}

// LogQueryLimits are the budgets a query runs under.
type LogQueryLimits struct {
	CandidateRecords int   `json:"candidate_records"`
	ExaminedBatches  int   `json:"examined_batches"`
	SummaryBytes     int64 `json:"summary_bytes"`
	BodyWorkBytes    int64 `json:"body_work_bytes"`
	ResultBytes      int64 `json:"result_bytes"`
}

// LogQueryPlan explains how a query would run.
type LogQueryPlan struct {
	Valid            bool           `json:"valid"`
	Start            string         `json:"start"`
	End              string         `json:"end"`
	Limit            int            `json:"limit"`
	FilterFields     []string       `json:"filter_fields"`
	ReadAllFields    bool           `json:"read_all_fields"`
	AccessPath       []string       `json:"access_path"`
	BodyVerification bool           `json:"body_verification"`
	Limits           LogQueryLimits `json:"limits"`
	Warnings         []string       `json:"warnings"`
	Suggestions      []string       `json:"suggestions"`
}

// ExplainQuery describes how q would run, without reading records.
func (l *Logbase) ExplainQuery(ctx context.Context, q LogQuery) (LogQueryPlan, error) {
	return logGet[LogQueryPlan](ctx, l, "/explain-query", q.wire())
}

// CancelRead releases the server-side cursor of an unfinished read. kind is
// "query", "export" or "tail"; q carries the Cursor to release.
func (l *Logbase) CancelRead(ctx context.Context, q LogQuery, kind string) error {
	_, err := logGet[struct {
		Cancelled bool `json:"cancelled"`
	}](ctx, l, "/cancel-read", struct {
		logQueryWire
		Mode string `json:"mode"`
	}{q.wire(), kind})
	return err
}

// LogPages reads a query page by page from one snapshot:
//
//	pages := lb.QueryPages(q)
//	defer pages.Close(ctx)
//	for pages.Next(ctx) {
//		use(pages.Page().Records)
//	}
//	if err := pages.Err(); err != nil { ... }
//
// A failed Next is final: it never retries a possibly consumed cursor or
// starts a new snapshot. Close releases the cursor when stopping early.
type LogPages struct {
	base  *Logbase
	query LogQuery
	page  LogPage
	err   error
	done  bool
}

// QueryPages returns a page iterator for q. q is copied.
func (l *Logbase) QueryPages(q LogQuery) *LogPages {
	if q.Fields != nil {
		q.Fields = append([]string{}, q.Fields...)
	}
	return &LogPages{base: l, query: q}
}

// Next reads the next page and reports whether there is one.
func (p *LogPages) Next(ctx context.Context) bool {
	if p.done || p.err != nil {
		return false
	}
	page, err := p.base.Query(ctx, p.query)
	if err != nil {
		p.err = err
		return false
	}
	if !page.Complete && page.Next == "" || page.Complete && page.Next != "" || page.Next != "" && page.Next == p.query.Cursor {
		p.err = &Error{Code: CodeUnavailable, Message: "query continuation did not advance"}
		return false
	}
	p.page = page
	p.query.Cursor = page.Next
	p.done = page.Complete
	return true
}

// Page returns the page read by the last successful Next.
func (p *LogPages) Page() LogPage { return p.page }

// Err returns the error that stopped the iteration, if any.
func (p *LogPages) Err() error { return p.err }

// Close stops the iteration and releases an unfinished cursor.
func (p *LogPages) Close(ctx context.Context) error {
	p.done = true
	if p.query.Cursor == "" {
		return nil
	}
	if err := p.base.CancelRead(ctx, p.query, "query"); err != nil {
		return err
	}
	p.query.Cursor = ""
	return nil
}

// logRead posts a cursor read. It is sent once: a lost response may have
// consumed the read cursor, so it is never replayed automatically.
func logRead[T any](ctx context.Context, l *Logbase, op string, body any) (T, error) {
	return readCall(ctx, l.c, Request{Method: "POST", Path: l.path(op), Body: body, once: true}, same[T])
}

// logGet posts an idempotent read, retried like any read.
func logGet[T any](ctx context.Context, l *Logbase, op string, body any) (T, error) {
	return readCall(ctx, l.c, Request{Method: "POST", Path: l.path(op), Body: body}, same[T])
}

// logWrite posts a Log mutation with a request ID. Options: WithRequestID.
func logWrite[T any](ctx context.Context, l *Logbase, op string, body any, opts []Option) (T, error) {
	o, err := l.c.collect(opts, optRequestID)
	if err != nil {
		var zero T
		return zero, err
	}
	if body == nil {
		body = struct{}{}
	}
	return writeCall(ctx, l.c, Request{Method: "POST", Path: l.path(op), Body: body, RequestID: o.requestID}, same[T])
}

// LogbaseInfo describes a Logbase.
type LogbaseInfo struct {
	ID               string `json:"id"`
	Name             string `json:"name"`
	RetentionSeconds int64  `json:"retention_seconds"`
	RetiredAt        int64  `json:"retired_at,omitempty"`
	DeletedBefore    int64  `json:"deleted_before_ns,omitempty"`
}

// Info returns the Logbase. It fails with ErrNotFound before the first append.
func (l *Logbase) Info(ctx context.Context) (LogbaseInfo, error) {
	return readCall(ctx, l.c, Request{Method: "GET", Path: l.path("")}, same[LogbaseInfo])
}

// Create creates a named Logbase. Options: WithRequestID.
func (l *Logbase) Create(ctx context.Context, opts ...Option) (LogbaseInfo, error) {
	return logWrite[LogbaseInfo](ctx, l, "/create", nil, opts)
}

// LogbasePage is one page of Logbases.
type LogbasePage struct {
	Items []LogbaseInfo `json:"logbases"`
	Next  string        `json:"next"`
}

// Logbases pages through the Tenant's Logbases; after is the last name seen.
func (c *Client) Logbases(ctx context.Context, limit int, after string) (LogbasePage, error) {
	q := url.Values{}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	if after != "" {
		q.Set("after", after)
	}
	return readCall(ctx, c, Request{Method: "GET", Path: logPath, Query: q}, same[LogbasePage])
}

func (l *Logbase) path(op string) string {
	return logPath + "/" + url.PathEscape(l.name) + op
}
