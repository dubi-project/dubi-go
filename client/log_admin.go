package client

import (
	"context"
	"time"
)

// LogMaintenance is the health of a Logbase's background maintenance.
type LogMaintenance struct {
	LastSuccessAt       int64  `json:"last_success_at,omitempty"`
	NextAttemptAt       int64  `json:"next_attempt_at,omitempty"`
	LastFailureAt       int64  `json:"last_failure_at,omitempty"`
	LastError           string `json:"last_error,omitempty"`
	Failures            uint64 `json:"failures_since_last_success,omitempty"`
	IndexedBatches      uint64 `json:"indexed_batches"`
	PurgedRecords       uint64 `json:"purged_records"`
	CompactPages        uint64 `json:"compact_pages"`
	DeferredCompactions uint64 `json:"deferred_compactions"`
}

// LogbaseStatus summarizes a Logbase's storage. ObservedAt is RFC 3339.
type LogbaseStatus struct {
	Logbase                  LogbaseInfo    `json:"logbase"`
	ObservedAt               string         `json:"observed_at"`
	Complete                 bool           `json:"complete"`
	Batches                  int            `json:"batches"`
	Records                  int            `json:"records"`
	InputBytes               int64          `json:"input_bytes"`
	EncodedBodyBytes         int64          `json:"encoded_body_bytes"`
	StorageComplete          bool           `json:"storage_complete"`
	UnknownSizeBatches       int            `json:"unknown_size_batches"`
	UnmarkedIndexBatches     int            `json:"unmarked_index_batches"`
	ExpiredBatches           int            `json:"expired_batches"`
	OldestUnmarkedEventTime  string         `json:"oldest_unmarked_event_time,omitempty"`
	PendingCleanupContainers int            `json:"pending_cleanup_containers"`
	CleanupComplete          bool           `json:"cleanup_complete"`
	Maintenance              LogMaintenance `json:"maintenance"`
	ReceiptPolicy            string         `json:"receipt_policy"`
}

// Status returns storage and maintenance figures for the Logbase.
func (l *Logbase) Status(ctx context.Context) (LogbaseStatus, error) {
	return logGet[LogbaseStatus](ctx, l, "/status", struct{}{})
}

// SetRetention keeps records for retention (whole seconds). Options:
// WithRequestID.
func (l *Logbase) SetRetention(ctx context.Context, retention time.Duration, opts ...Option) (LogbaseInfo, error) {
	return logWrite[LogbaseInfo](ctx, l, "/retention", struct {
		Seconds int64 `json:"retention_seconds"`
	}{int64(retention / time.Second)}, opts)
}

// Purge removes records past retention now instead of waiting for
// maintenance, and returns how many were removed. Options: WithRequestID.
func (l *Logbase) Purge(ctx context.Context, opts ...Option) (int, error) {
	result, err := logWrite[struct {
		Removed int `json:"removed_records"`
	}](ctx, l, "/purge", nil, opts)
	return result.Removed, err
}

// Retire stops a Logbase from accepting appends; its records stay readable
// until retention removes them. Options: WithRequestID.
func (l *Logbase) Retire(ctx context.Context, opts ...Option) (LogbaseInfo, error) {
	return logWrite[LogbaseInfo](ctx, l, "/retire", nil, opts)
}

// LogMaintenanceTask is one requested maintenance run. Times are Unix
// nanoseconds.
type LogMaintenanceTask struct {
	ID               string `json:"id"`
	Kind             string `json:"kind"`
	State            string `json:"state"`
	RequestedAt      int64  `json:"requested_at,omitempty"`
	UpdatedAt        int64  `json:"updated_at,omitempty"`
	ProcessedBatches uint64 `json:"processed_batches"`
	LastError        string `json:"last_error,omitempty"`
	NextAttemptAt    int64  `json:"next_attempt_at,omitempty"`
	Failures         uint64 `json:"failures"`
}

// RebuildIndex requests a rebuild of the Logbase's search index. Options:
// WithRequestID.
func (l *Logbase) RebuildIndex(ctx context.Context, opts ...Option) (LogMaintenanceTask, error) {
	return logWrite[LogMaintenanceTask](ctx, l, "/rebuild-index", nil, opts)
}

// RetryMaintenance retries failed maintenance now. Options: WithRequestID.
func (l *Logbase) RetryMaintenance(ctx context.Context, opts ...Option) (LogMaintenanceTask, error) {
	return logWrite[LogMaintenanceTask](ctx, l, "/retry-maintenance", nil, opts)
}

// MaintenanceTasks lists requested maintenance runs.
func (l *Logbase) MaintenanceTasks(ctx context.Context) ([]LogMaintenanceTask, error) {
	result, err := logGet[struct {
		Tasks []LogMaintenanceTask `json:"tasks"`
	}](ctx, l, "/maintenance-tasks", struct{}{})
	return result.Tasks, err
}

// LogBacklog counts records not yet indexed, and expired records not yet
// purged. Counts refer to logical input, not physical storage.
type LogBacklog struct {
	SnapshotID                string  `json:"snapshot_id"`
	ObservedAt                int64   `json:"observed_at"`
	Batches                   int     `json:"batches"`
	Records                   int64   `json:"records"`
	PendingBatches            int     `json:"pending_batches"`
	PendingRecords            int64   `json:"pending_records"`
	PendingInputBytes         int64   `json:"pending_input_bytes"`
	PendingUnknownSizeBatches int     `json:"pending_unknown_size_batches"`
	ExpiredBatches            int     `json:"expired_batches"`
	ExpiredRecords            int64   `json:"expired_records"`
	ExpiredInputBytes         int64   `json:"expired_input_bytes"`
	ExpiredUnknownSizeBatches int     `json:"expired_unknown_size_batches"`
	InvalidSummaries          int     `json:"invalid_summaries"`
	IngestionAgeIncluded      bool    `json:"ingestion_age_included"`
	OldestPendingIngestedAt   string  `json:"oldest_pending_ingested_at,omitempty"`
	OldestPendingAgeSeconds   float64 `json:"oldest_pending_age_seconds"`
	AgeReadBytes              int64   `json:"age_read_bytes"`
	Next                      string  `json:"next,omitempty"`
	Complete                  bool    `json:"complete"`
}

type logBacklogWire struct {
	Cursor              string `json:"cursor,omitempty"`
	IncludeIngestionAge bool   `json:"include_ingestion_age,omitempty"`
}

// Backlog reads one page of the backlog; pass Next as cursor for the next
// page. withAge also measures the oldest pending record, which costs reads.
func (l *Logbase) Backlog(ctx context.Context, cursor string, withAge bool) (LogBacklog, error) {
	return logRead[LogBacklog](ctx, l, "/backlog", logBacklogWire{cursor, withAge})
}

// CancelBacklog releases an unfinished backlog cursor.
func (l *Logbase) CancelBacklog(ctx context.Context, cursor string, withAge bool) error {
	_, err := logGet[struct {
		Cancelled bool `json:"cancelled"`
	}](ctx, l, "/cancel-backlog", logBacklogWire{cursor, withAge})
	return err
}

// ObserveBacklog sums every backlog page of one snapshot. It does not poll
// and can be expensive for a long history: give ctx a deadline and check
// Complete. A complete observation is not an ingestion watermark.
func (l *Logbase) ObserveBacklog(ctx context.Context, withAge bool) (out LogBacklog, err error) {
	cursor := ""
	defer func() {
		if cursor != "" {
			release, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
			defer cancel()
			_ = l.CancelBacklog(release, cursor, withAge)
		}
	}()
	changed := &Error{Code: CodeUnavailable, Message: "backlog observation changed"}
	for pages := 0; pages < 2048; pages++ {
		page, err := l.Backlog(ctx, cursor, withAge)
		if err != nil {
			return out, err
		}
		if page.SnapshotID == "" || out.SnapshotID != "" && (out.SnapshotID != page.SnapshotID || out.ObservedAt != page.ObservedAt) || page.IngestionAgeIncluded != withAge {
			return out, changed
		}
		out.SnapshotID, out.ObservedAt, out.IngestionAgeIncluded = page.SnapshotID, page.ObservedAt, page.IngestionAgeIncluded
		out.Batches += page.Batches
		out.Records += page.Records
		out.PendingBatches += page.PendingBatches
		out.PendingRecords += page.PendingRecords
		out.PendingInputBytes += page.PendingInputBytes
		out.PendingUnknownSizeBatches += page.PendingUnknownSizeBatches
		out.ExpiredBatches += page.ExpiredBatches
		out.ExpiredRecords += page.ExpiredRecords
		out.ExpiredInputBytes += page.ExpiredInputBytes
		out.ExpiredUnknownSizeBatches += page.ExpiredUnknownSizeBatches
		out.InvalidSummaries += page.InvalidSummaries
		out.AgeReadBytes += page.AgeReadBytes
		if page.OldestPendingIngestedAt != "" {
			at, err := time.Parse(time.RFC3339Nano, page.OldestPendingIngestedAt)
			if err != nil {
				return out, &Error{Code: CodeUnavailable, Message: "malformed backlog time", Cause: err}
			}
			oldest, err := time.Parse(time.RFC3339Nano, out.OldestPendingIngestedAt)
			if err != nil || at.Before(oldest) {
				out.OldestPendingIngestedAt = page.OldestPendingIngestedAt
			}
		}
		out.OldestPendingAgeSeconds = max(out.OldestPendingAgeSeconds, page.OldestPendingAgeSeconds)
		if page.Complete {
			if page.Next != "" {
				return out, changed
			}
			out.Complete = true
			cursor = ""
			return out, nil
		}
		if page.Next == "" || page.Next == cursor {
			return out, &Error{Code: CodeUnavailable, Message: "backlog continuation did not advance"}
		}
		cursor = page.Next
	}
	return out, &Error{Code: CodeUnavailable, Message: "backlog observation exceeds 2048 pages"}
}

// LogAlertSilence mutes a rule between two RFC 3339 times.
type LogAlertSilence struct {
	Start string `json:"start"`
	End   string `json:"end"`
}

// LogAlertRoute sends the groups matching Match to Webhook. Secrets are
// write-only; PreserveDestination keeps the stored webhook and secret.
type LogAlertRoute struct {
	Name                string            `json:"name"`
	Match               map[string]string `json:"match,omitempty"`
	Webhook             string            `json:"webhook,omitempty"`
	WebhookSecret       string            `json:"webhook_secret,omitempty"`
	PreserveDestination bool              `json:"preserve_destination,omitempty"`
}

// LogAlertRule fires when Query matches at least Threshold records within
// Window, evaluated every Every. Durations are whole seconds. Omit ID to
// create a rule; set it to replace one. PreserveWebhook keeps the stored
// webhook and secret.
type LogAlertRule struct {
	ID              string
	Name            string
	Query           string
	Severity        string
	Enabled         bool
	Window          time.Duration
	Every           time.Duration
	Threshold       uint64
	For             time.Duration
	Cooldown        time.Duration
	GroupBy         []string
	NotifyResolved  bool
	Silences        []LogAlertSilence
	Routes          []LogAlertRoute
	Webhook         string
	WebhookSecret   string
	PreserveWebhook bool
}

func (r LogAlertRule) wire() any {
	return struct {
		GroupBy         []string          `json:"group_by,omitempty"`
		Silences        []LogAlertSilence `json:"silences,omitempty"`
		Routes          []LogAlertRoute   `json:"routes,omitempty"`
		Severity        string            `json:"severity,omitempty"`
		ID              string            `json:"id,omitempty"`
		Name            string            `json:"name"`
		Query           string            `json:"query"`
		Enabled         bool              `json:"enabled"`
		WindowSeconds   int64             `json:"window_seconds"`
		EverySeconds    int64             `json:"every_seconds"`
		Threshold       uint64            `json:"threshold"`
		ForSeconds      int64             `json:"for_seconds,omitempty"`
		CooldownSeconds int64             `json:"cooldown_seconds,omitempty"`
		NotifyResolved  bool              `json:"notify_resolved,omitempty"`
		Webhook         string            `json:"webhook,omitempty"`
		WebhookSecret   string            `json:"webhook_secret,omitempty"`
		PreserveWebhook bool              `json:"preserve_webhook,omitempty"`
	}{
		r.GroupBy, r.Silences, r.Routes, r.Severity, r.ID, r.Name, r.Query, r.Enabled,
		int64(r.Window / time.Second), int64(r.Every / time.Second), r.Threshold,
		int64(r.For / time.Second), int64(r.Cooldown / time.Second), r.NotifyResolved,
		r.Webhook, r.WebhookSecret, r.PreserveWebhook,
	}
}

// LogAlertRouteInfo is a stored route; its destination is not returned.
type LogAlertRouteInfo struct {
	Name       string            `json:"name"`
	Match      map[string]string `json:"match,omitempty"`
	Configured bool              `json:"configured"`
}

// LogAlertGroup is the state of one GroupBy group of a rule.
type LogAlertGroup struct {
	Values       map[string]*string `json:"values"`
	Count        uint64             `json:"count"`
	PendingSince int64              `json:"pending_since,omitempty"`
	LastFiredAt  int64              `json:"last_fired_at,omitempty"`
	Firing       bool               `json:"firing"`
}

// LogAlertRuleInfo is a stored rule with its evaluation state.
type LogAlertRuleInfo struct {
	ID                     string              `json:"id"`
	Name                   string              `json:"name"`
	Query                  string              `json:"query"`
	Severity               string              `json:"severity"`
	Enabled                bool                `json:"enabled"`
	WindowSeconds          int64               `json:"window_seconds"`
	EverySeconds           int64               `json:"every_seconds"`
	Threshold              uint64              `json:"threshold"`
	ForSeconds             int64               `json:"for_seconds"`
	CooldownSeconds        int64               `json:"cooldown_seconds"`
	GroupBy                []string            `json:"group_by,omitempty"`
	Groups                 []LogAlertGroup     `json:"groups,omitempty"`
	Silences               []LogAlertSilence   `json:"silences,omitempty"`
	SilencedUntil          int64               `json:"silenced_until,omitempty"`
	Routes                 []LogAlertRouteInfo `json:"routes,omitempty"`
	NotifyResolved         bool                `json:"notify_resolved"`
	WebhookConfigured      bool                `json:"webhook_configured"`
	EvaluationPending      bool                `json:"evaluation_pending"`
	EvaluationDelaySeconds int64               `json:"evaluation_delay_seconds"`
	LastEvaluatedAt        int64               `json:"last_evaluated_at,omitempty"`
	LastCount              uint64              `json:"last_count"`
	Firing                 bool                `json:"firing"`
	LastError              string              `json:"last_error,omitempty"`
}

// PutAlertRule creates or replaces an alert rule. Options: WithRequestID.
func (l *Logbase) PutAlertRule(ctx context.Context, rule LogAlertRule, opts ...Option) (LogAlertRuleInfo, error) {
	return logWrite[LogAlertRuleInfo](ctx, l, "/put-alert-rule", rule.wire(), opts)
}

// DeleteAlertRule removes an alert rule. Options: WithRequestID.
func (l *Logbase) DeleteAlertRule(ctx context.Context, id string, opts ...Option) error {
	_, err := logWrite[struct {
		Deleted bool `json:"deleted"`
	}](ctx, l, "/delete-alert-rule", logJobID{id}, opts)
	return err
}

// LogAlertRulePage is one page of alert rules.
type LogAlertRulePage struct {
	Rules []LogAlertRuleInfo `json:"rules"`
	Next  string             `json:"next,omitempty"`
}

type logPageWire struct {
	After string `json:"after,omitempty"`
	Limit int    `json:"limit,omitempty"`
}

// AlertRules pages through alert rules; after is the last ID seen.
func (l *Logbase) AlertRules(ctx context.Context, limit int, after string) (LogAlertRulePage, error) {
	return logGet[LogAlertRulePage](ctx, l, "/alert-rules", logPageWire{after, limit})
}

// LogAlertEvent is one firing or resolution of a rule and its delivery.
type LogAlertEvent struct {
	ID            string  `json:"id"`
	RuleID        string  `json:"rule_id"`
	LogbaseID     string  `json:"logbase_id"`
	Kind          string  `json:"kind"`
	Severity      string  `json:"severity"`
	Query         *string `json:"query,omitempty"`
	Route         string  `json:"route,omitempty"`
	Count         uint64  `json:"count"`
	WindowStart   int64   `json:"window_start"`
	WindowEnd     int64   `json:"window_end"`
	CreatedAt     int64   `json:"created_at"`
	Delivery      string  `json:"delivery"`
	Attempts      int     `json:"attempts"`
	NextAttemptAt int64   `json:"next_attempt_at,omitempty"`
	LastError     string  `json:"last_error,omitempty"`
	Groups        []struct {
		Values map[string]*string `json:"values"`
		Count  uint64             `json:"count"`
	} `json:"groups,omitempty"`
}

// LogAlertEventPage is one page of alert events.
type LogAlertEventPage struct {
	Events []LogAlertEvent `json:"events"`
	Next   string          `json:"next,omitempty"`
}

// AlertEvents pages through alert events; after is the last ID seen.
func (l *Logbase) AlertEvents(ctx context.Context, limit int, after string) (LogAlertEventPage, error) {
	return logGet[LogAlertEventPage](ctx, l, "/alert-events", logPageWire{after, limit})
}
