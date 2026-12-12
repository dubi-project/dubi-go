package client

import (
	"context"
	"errors"
	"fmt"
)

// Public error codes shared by every module (see the DUBI SDK standard).
// Module-specific codes keep the server's spelling.
const (
	CodeInvalidRequest  = "invalid_request"
	CodeUnauthorized    = "unauthorized"
	CodeForbidden       = "forbidden"
	CodeNotFound        = "not_found"
	CodeVersionConflict = "version_conflict"
	CodeRequestReused   = "request_id_reused"
	CodeQuotaExceeded   = "quota_exceeded"
	CodeTooLarge        = "too_large"
	CodeBusy            = "busy"
	CodeUnavailable     = "unavailable"
	CodeOutcomeUnknown  = "outcome_unknown"
	CodeInternalError   = "internal_error"
)

// Code is an error code usable with errors.Is:
//
//	errors.Is(err, client.ErrVersionConflict)
type Code string

func (c Code) Error() string { return "dubi: " + string(c) }

var (
	ErrInvalidRequest  = Code(CodeInvalidRequest)
	ErrUnauthorized    = Code(CodeUnauthorized)
	ErrForbidden       = Code(CodeForbidden)
	ErrNotFound        = Code(CodeNotFound)
	ErrVersionConflict = Code(CodeVersionConflict)
	ErrRequestReused   = Code(CodeRequestReused)
	ErrQuotaExceeded   = Code(CodeQuotaExceeded)
	ErrTooLarge        = Code(CodeTooLarge)
	ErrBusy            = Code(CodeBusy)
	ErrUnavailable     = Code(CodeUnavailable)
)

// ErrUncertain matches any write that may have committed. Resolve it with
// Resend; never treat it as "not executed" and never retry with a new ID.
var ErrUncertain = errors.New("dubi: write outcome uncertain")

// ErrNotResendable is returned by Resend for an error that has nothing to
// resend: a read, a definitive failure, or a body that cannot be replayed.
var ErrNotResendable = errors.New("dubi: nothing to resend")

// Error is a failed call.
type Error struct {
	Status  int    // HTTP status; 0 when no response was received
	Code    string // public error code
	Message string
	// Suggestions are the server's hints for fixing the request, such as a
	// corrected Log query.
	Suggestions []string
	RequestID   string // the write's request ID, empty for reads
	// Uncertain means the write may have committed. It is set only for
	// writes, and stays set until a definitive answer for the same ID.
	Uncertain bool
	Cause     error

	body   []byte
	resend func(context.Context) (any, error)
}

func (e *Error) Error() string {
	text := e.Code
	if e.Message != "" {
		text += ": " + e.Message
	}
	if e.Status != 0 {
		text = fmt.Sprintf("HTTP %d %s", e.Status, text)
	}
	if e.RequestID != "" {
		text += " [request " + e.RequestID + "]"
	}
	if e.Uncertain {
		text += " (outcome uncertain)"
	}
	if e.Cause != nil {
		text += ": " + e.Cause.Error()
	}
	return "dubi: " + text
}

func (e *Error) Unwrap() error { return e.Cause }

func (e *Error) Is(target error) bool {
	if target == ErrUncertain {
		return e.Uncertain
	}
	code, ok := target.(Code)
	return ok && string(code) == e.Code
}

// Retryable reports whether the same call may succeed later unchanged.
func (e *Error) Retryable() bool {
	return e.Uncertain || e.Status == 0 || e.Status == 429 || e.Status >= 500
}

// Resend repeats the write behind an uncertain error: same request ID, same
// bytes, and the same result type as the original call. The server applies
// the write at most once and replays the original result if it had committed.
//
//	r, err := cache.Put(ctx, "k", v)
//	if errors.Is(err, client.ErrUncertain) {
//		r, err = client.Resend[client.WriteResult](ctx, err)
//	}
func Resend[T any](ctx context.Context, err error) (T, error) {
	var zero T
	var failure *Error
	if !errors.As(err, &failure) || failure.resend == nil {
		return zero, ErrNotResendable
	}
	value, err := failure.resend(ctx)
	if err != nil {
		return zero, err
	}
	result, ok := value.(T)
	if !ok {
		return zero, fmt.Errorf("dubi: Resend result is %T, not the requested type", value)
	}
	return result, nil
}

// canonicalCode maps legacy spellings onto the shared codes until the server
// protocol is unified (File still answers revision_conflict).
func canonicalCode(code string) string {
	if code == "revision_conflict" {
		return CodeVersionConflict
	}
	return code
}

func invalid(message string) error {
	return &Error{Code: CodeInvalidRequest, Message: message}
}

// writeCall sends a prepared write and converts its wire result. When the
// outcome is uncertain, the returned error can Resend the identical request.
func writeCall[W, T any](ctx context.Context, c *Client, r Request, convert func(W) (T, error)) (T, error) {
	var zero T
	if _, _, err := prepareBody(&r); err != nil {
		return zero, err
	}
	body, err := pin(r.Body)
	if err != nil {
		return zero, err
	}
	r.Body = body
	var run func(context.Context) (T, error)
	run = func(ctx context.Context) (T, error) {
		var wire W
		if err := c.Do(ctx, r, &wire); err != nil {
			var failure *Error
			if errors.As(err, &failure) && failure.Uncertain && replayable(r.Body) {
				failure.resend = func(ctx context.Context) (any, error) { return run(ctx) }
			}
			return zero, err
		}
		return convert(wire)
	}
	return run(ctx)
}

func replayable(body any) bool {
	switch body.(type) {
	case nil, []byte, *rewinder:
		return true
	}
	return false
}

// readCall is the read counterpart of writeCall.
func readCall[W, T any](ctx context.Context, c *Client, r Request, convert func(W) (T, error)) (T, error) {
	var wire W
	if err := c.Do(ctx, r, &wire); err != nil {
		var zero T
		return zero, err
	}
	return convert(wire)
}

func same[T any](v T) (T, error) { return v, nil }
