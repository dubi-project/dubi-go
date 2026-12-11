package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strconv"
	"time"
)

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
// the request ID identifies retries of the same append.
// Options: WithRequestID.
func (l *Logbase) Append(ctx context.Context, records []any, opts ...Option) (AppendResult, error) {
	o, err := collect(opts, optRequestID)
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
		if err := json.Compact(&body, raw); err != nil {
			return AppendResult{}, invalid("record " + strconv.Itoa(i) + " is not valid JSON")
		}
		body.WriteByte('\n')
	}
	if body.Len() > MaxLogBytes {
		return AppendResult{}, invalid("an append holds at most 1 MiB")
	}
	r := Request{Method: "POST", Path: l.path("/append"), Body: body.Bytes(), ContentType: "application/x-ndjson", RequestID: o.requestID}
	count := len(records)
	result, err := writeCall(ctx, l.c, r, func(w AppendResult) (AppendResult, error) {
		w.RequestID = o.requestID
		if !w.Complete || len(w.Items) != count {
			return w, &Error{Code: CodeUnavailable, Message: "append result incomplete", RequestID: o.requestID, Uncertain: true}
		}
		return w, nil
	})
	var failure *Error
	if errors.As(err, &failure) {
		var partial struct {
			Result AppendResult `json:"append_result"`
		}
		if json.Unmarshal(failure.body, &partial) == nil && len(partial.Result.Items) > 0 {
			partial.Result.RequestID = o.requestID
			return partial.Result, &AppendError{Err: failure, Result: partial.Result}
		}
	}
	return result, err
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
// `service:="api" level:="error" timeout`. Zero Start/End use the server
// default window (the last 15 minutes). Fields nil returns every field.
type LogQuery struct {
	Query  string
	Start  time.Time
	End    time.Time
	Limit  int
	Cursor string
	Fields []string
}

func (q LogQuery) wire() any {
	w := struct {
		Query  string   `json:"query,omitempty"`
		Start  string   `json:"start,omitempty"`
		End    string   `json:"end,omitempty"`
		Limit  int      `json:"limit,omitempty"`
		Cursor string   `json:"cursor,omitempty"`
		Fields []string `json:"fields,omitempty"`
	}{Query: q.Query, Limit: q.Limit, Cursor: q.Cursor, Fields: q.Fields}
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
// it; Complete is false when the scan budget ran out.
type LogPage struct {
	Records  []LogRecord `json:"records"`
	Next     string      `json:"next"`
	Complete bool        `json:"complete"`
	Scanned  int         `json:"scanned"`
}

// Query reads records. Read cursors are not retried automatically: a lost
// response may have consumed them.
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
	data, _ := json.Marshal(q.wire())
	var body map[string]any
	_ = json.Unmarshal(data, &body)
	body["field"] = field
	return logRead[FieldResult](ctx, l, "/field-values", body)
}

// logRead posts a Log read. It is sent once: a lost response may have
// consumed the read cursor, so it is never replayed automatically.
func logRead[T any](ctx context.Context, l *Logbase, op string, body any) (T, error) {
	return readCall(ctx, l.c, Request{Method: "POST", Path: l.path(op), Body: body, once: true}, same[T])
}

// LogbaseInfo describes a Logbase.
type LogbaseInfo struct {
	ID               string `json:"id"`
	Name             string `json:"name"`
	RetentionSeconds int64  `json:"retention_seconds"`
	RetiredAt        int64  `json:"retired_at,omitempty"`
}

// Info returns the Logbase. It fails with ErrNotFound before the first append.
func (l *Logbase) Info(ctx context.Context) (LogbaseInfo, error) {
	return readCall(ctx, l.c, Request{Method: "GET", Path: l.path("")}, same[LogbaseInfo])
}

// Create creates a named Logbase. Options: WithRequestID.
func (l *Logbase) Create(ctx context.Context, opts ...Option) (LogbaseInfo, error) {
	o, err := collect(opts, optRequestID)
	if err != nil {
		return LogbaseInfo{}, err
	}
	return writeCall(ctx, l.c, Request{Method: "POST", Path: l.path("/create"), Body: struct{}{}, RequestID: o.requestID}, same[LogbaseInfo])
}

// LogbasePage is one page of Logbases.
type LogbasePage struct {
	Items []LogbaseInfo `json:"items"`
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
