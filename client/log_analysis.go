package client

import (
	"context"
	"time"
)

// LogMetric is one aggregate computed per group, for example
// {Op: "avg", Field: "latency_ms", As: "latency"}.
type LogMetric struct {
	Op    string `json:"op"`
	Field string `json:"field"`
	As    string `json:"as"`
}

// LogAggregate groups the records matching LogQuery. Interval buckets them
// by event time (whole seconds); TopN keeps the largest groups.
type LogAggregate struct {
	LogQuery
	Metrics  []LogMetric
	GroupBy  []string
	Interval time.Duration
	TopN     int
}

type logAggregateWire struct {
	Metrics []LogMetric `json:"metrics,omitempty"`
	logQueryWire
	GroupBy         []string `json:"group_by,omitempty"`
	IntervalSeconds int64    `json:"interval_seconds,omitempty"`
	TopN            int      `json:"top_n,omitempty"`
}

func (a LogAggregate) wire() logAggregateWire {
	return logAggregateWire{
		Metrics: a.Metrics, logQueryWire: a.LogQuery.wire(), GroupBy: a.GroupBy,
		IntervalSeconds: int64(a.Interval / time.Second), TopN: a.TopN,
	}
}

// LogMetricValue is one computed metric. Value is nil when no record had the
// field; Exact is false when the result was estimated.
type LogMetricValue struct {
	Value   *string `json:"value"`
	Count   uint64  `json:"count"`
	Missing uint64  `json:"missing"`
	Invalid uint64  `json:"invalid"`
	Exact   bool    `json:"exact"`
}

// LogAggregateRow is one group: its GroupBy values, its time bucket and its
// metrics.
type LogAggregateRow struct {
	Values  map[string]*string        `json:"values,omitempty"`
	Time    string                    `json:"time,omitempty"`
	Count   uint64                    `json:"count"`
	Metrics map[string]LogMetricValue `json:"metrics,omitempty"`
}

// LogAggregateResult is the outcome of an aggregate.
type LogAggregateResult struct {
	Rows     []LogAggregateRow `json:"rows"`
	Count    uint64            `json:"count"`
	Complete bool              `json:"complete"`
	Scanned  int               `json:"scanned"`
}

// Aggregate groups and measures records in one request. Long ranges should
// use CreateAggregate, which runs as a background job.
func (l *Logbase) Aggregate(ctx context.Context, a LogAggregate) (LogAggregateResult, error) {
	return logRead[LogAggregateResult](ctx, l, "/aggregate", a.wire())
}

// LogExportPage is one page of an export, oldest first.
type LogExportPage struct {
	Records   []LogRecord `json:"records"`
	Next      string      `json:"next"`
	Complete  bool        `json:"complete"`
	Scanned   int         `json:"scanned"`
	ReadBytes int64       `json:"read_bytes"`
}

// Export reads matching records in event-time order, page by page through
// Cursor. For large ranges use CreateExport.
func (l *Logbase) Export(ctx context.Context, q LogQuery) (LogExportPage, error) {
	return logRead[LogExportPage](ctx, l, "/export", q.wire())
}

// LogTail is the next batch of a tail. Pass Cursor back in the next call;
// CaughtUp means no newer records were found.
type LogTail struct {
	Records  []LogRecord `json:"records"`
	Cursor   string      `json:"cursor"`
	CaughtUp bool        `json:"caught_up"`
	Scanned  int         `json:"scanned"`
}

// Tail follows new records matching q. Call it again with q.Cursor set to
// the returned Cursor; the SDK does not poll by itself.
func (l *Logbase) Tail(ctx context.Context, q LogQuery) (LogTail, error) {
	return logRead[LogTail](ctx, l, "/tail", q.wire())
}

// LogContextRequest selects the neighbours of one record, by its ID and event
// time. Source restricts them to records sharing these field values; Window
// bounds the search around the record.
type LogContextRequest struct {
	ID     string
	Time   string
	Source map[string]string
	Before int
	After  int
	Window time.Duration
}

// LogContext is a record with its nearest neighbours in event time.
type LogContext struct {
	Anchor   LogRecord   `json:"anchor"`
	Before   []LogRecord `json:"before"`
	After    []LogRecord `json:"after"`
	Start    string      `json:"start"`
	End      string      `json:"end"`
	Scanned  int         `json:"scanned"`
	Complete bool        `json:"complete"`
}

// Context returns the records around one record, read at one consistent cut.
func (l *Logbase) Context(ctx context.Context, q LogContextRequest) (LogContext, error) {
	return logGet[LogContext](ctx, l, "/context", struct {
		ID            string            `json:"id"`
		Time          string            `json:"time"`
		Source        map[string]string `json:"source,omitempty"`
		Before        int               `json:"before,omitempty"`
		After         int               `json:"after,omitempty"`
		WindowSeconds int64             `json:"window_seconds,omitempty"`
	}{q.ID, q.Time, q.Source, q.Before, q.After, int64(q.Window / time.Second)})
}

// LogJobOptions bound a background job: Run is how long it may run and
// ResultTTL how long its result is kept (whole seconds; zero uses the
// server defaults).
type LogJobOptions struct {
	Run       time.Duration
	ResultTTL time.Duration
}

// LogJob is a background export or aggregate. Times are Unix nanoseconds.
type LogJob struct {
	ID        string `json:"id"`
	Kind      string `json:"kind,omitempty"` // export or aggregate
	LogbaseID string `json:"logbase_id"`
	State     string `json:"state"`
	CreatedAt int64  `json:"created_at"`
	UpdatedAt int64  `json:"updated_at,omitempty"`
	Deadline  int64  `json:"deadline"`
	ExpiresAt int64  `json:"expires_at,omitempty"`
	Parts     int    `json:"parts"`
	Records   uint64 `json:"records"`
	Scanned   int64  `json:"scanned"`
	Failures  uint64 `json:"failures"`
	Error     string `json:"error,omitempty"`
	LastError string `json:"last_error,omitempty"`
	Cleaned   bool   `json:"cleaned"`
}

// CreateExport starts a background export of the records matching q. Read
// its parts with ExportPart once Job reports them. Options: WithRequestID.
func (l *Logbase) CreateExport(ctx context.Context, q LogQuery, job LogJobOptions, opts ...Option) (LogJob, error) {
	return logWrite[LogJob](ctx, l, "/create-export", struct {
		logQueryWire
		RunSeconds       int `json:"run_seconds,omitempty"`
		ResultTTLSeconds int `json:"result_ttl_seconds,omitempty"`
	}{q.wire(), int(job.Run / time.Second), int(job.ResultTTL / time.Second)}, opts)
}

// CreateAggregate starts a background aggregate. Read the result with
// AggregateResult once Job reports it done. Options: WithRequestID.
func (l *Logbase) CreateAggregate(ctx context.Context, a LogAggregate, job LogJobOptions, opts ...Option) (LogJob, error) {
	return logWrite[LogJob](ctx, l, "/create-aggregate", struct {
		logAggregateWire
		RunSeconds       int `json:"run_seconds,omitempty"`
		ResultTTLSeconds int `json:"result_ttl_seconds,omitempty"`
	}{a.wire(), int(job.Run / time.Second), int(job.ResultTTL / time.Second)}, opts)
}

type logJobID struct {
	ID string `json:"id"`
}

// Job returns the state of a background job.
func (l *Logbase) Job(ctx context.Context, id string) (LogJob, error) {
	return logGet[LogJob](ctx, l, "/export-status", logJobID{id})
}

// CancelJob stops a background job. Options: WithRequestID.
func (l *Logbase) CancelJob(ctx context.Context, id string, opts ...Option) (LogJob, error) {
	return logWrite[LogJob](ctx, l, "/cancel-export", logJobID{id}, opts)
}

// RetryJob restarts a failed background job. Options: WithRequestID.
func (l *Logbase) RetryJob(ctx context.Context, id string, opts ...Option) (LogJob, error) {
	return logWrite[LogJob](ctx, l, "/retry-job", logJobID{id}, opts)
}

// ExportPart reads part (from 0) of a finished export job.
func (l *Logbase) ExportPart(ctx context.Context, id string, part int) (LogExportPage, error) {
	return logGet[LogExportPage](ctx, l, "/export-part", struct {
		ID   string `json:"id"`
		Part int    `json:"part"`
	}{id, part})
}

// AggregateResult reads the result of a finished aggregate job.
func (l *Logbase) AggregateResult(ctx context.Context, id string) (LogAggregateResult, error) {
	return logGet[LogAggregateResult](ctx, l, "/aggregate-result", logJobID{id})
}

// LogJobList selects background jobs; State filters by state.
type LogJobList struct {
	Limit int    `json:"limit,omitempty"`
	After string `json:"after,omitempty"`
	State string `json:"state,omitempty"`
}

// LogJobPage is one page of background jobs.
type LogJobPage struct {
	Jobs       []LogJob `json:"jobs"`
	Next       string   `json:"next,omitempty"`
	ObservedAt int64    `json:"observed_at"`
}

// Jobs lists background jobs.
func (l *Logbase) Jobs(ctx context.Context, q LogJobList) (LogJobPage, error) {
	return logGet[LogJobPage](ctx, l, "/jobs", q)
}
