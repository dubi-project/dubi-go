// Package client implements the DUBI public HTTP protocol for the dubi
// package. It is internal on purpose: applications reach DUBI through ctx
// capabilities, never through a second, lower-level client.
package client

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// MaxResponseBytes bounds a single response body read into memory.
const MaxResponseBytes = 32 << 20

var ErrInvalid = errors.New("dubi client: invalid options")

type Options struct {
	// Endpoints are API Gateway origins. A bare host:port means https.
	Endpoints []string
	Token     string
	// CA optionally pins the cluster API CA (PEM). Empty uses system roots.
	CA []byte
	// HTTPClient replaces the transport, mainly for tests. Redirects are
	// always refused regardless of its CheckRedirect.
	HTTPClient  *http.Client
	MaxAttempts int           // default 3
	RetryDelay  time.Duration // default 250ms, doubled per attempt, at most 10s
}

type Client struct {
	endpoints []string
	token     string
	http      *http.Client
	attempts  int
	delay     time.Duration
	next      atomic.Uint32
}

// Request describes one logical operation. A non-empty RequestID marks a
// write: it is sent as Dubi-Request-ID and kept unchanged across retries and
// endpoint changes, together with the exact same body bytes.
type Request struct {
	Method      string
	Path        string
	Query       url.Values
	Body        any
	RequestID   string
	Consistency string
}

// Error is a failed operation. Uncertain means the write may have committed:
// it must be resent with the same RequestID, never treated as not executed.
type Error struct {
	Status    int
	Code      string
	Message   string
	RequestID string
	Uncertain bool
	Cause     error
}

func (e *Error) Error() string {
	text := e.Code
	if e.Message != "" {
		text += ": " + e.Message
	}
	if e.Status != 0 {
		text = fmt.Sprintf("HTTP %d %s", e.Status, text)
	}
	if e.Cause != nil {
		text += " (" + e.Cause.Error() + ")"
	}
	return "dubi: " + text
}

func (e *Error) Unwrap() error { return e.Cause }

func New(o Options) (*Client, error) {
	if o.Token == "" || strings.ContainsAny(o.Token, "\r\n ") || len(o.Endpoints) == 0 {
		return nil, ErrInvalid
	}
	endpoints := make([]string, 0, len(o.Endpoints))
	for _, raw := range o.Endpoints {
		endpoint, err := normalizeEndpoint(raw)
		if err != nil {
			return nil, err
		}
		endpoints = append(endpoints, endpoint)
	}
	if o.MaxAttempts == 0 {
		o.MaxAttempts = 3
	}
	if o.RetryDelay == 0 {
		o.RetryDelay = 250 * time.Millisecond
	}
	if o.MaxAttempts < 1 || o.MaxAttempts > 10 || o.RetryDelay < 0 || o.RetryDelay > 10*time.Second {
		return nil, ErrInvalid
	}
	var h http.Client
	if o.HTTPClient != nil {
		h = *o.HTTPClient
	} else {
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
		if len(o.CA) > 0 {
			pool := x509.NewCertPool()
			if !pool.AppendCertsFromPEM(o.CA) {
				return nil, fmt.Errorf("%w: CA is not a PEM certificate", ErrInvalid)
			}
			transport.TLSClientConfig.RootCAs = pool
		}
		h.Transport = transport
	}
	// Never forward credentials or a write through a redirect.
	h.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Client{endpoints: endpoints, token: o.Token, http: &h, attempts: o.MaxAttempts, delay: o.RetryDelay}, nil
}

func normalizeEndpoint(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", ErrInvalid
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return "", fmt.Errorf("%w: endpoint %q", ErrInvalid, raw)
	}
	return u.Scheme + "://" + u.Host, nil
}

// Endpoints returns the normalized endpoint list.
func (c *Client) Endpoints() []string { return append([]string(nil), c.endpoints...) }

// Do runs the request with bounded retries and decodes a successful JSON
// response into out (when out is non-nil). Only 429, 503 and transport
// failures are retried; the caller's context bounds the whole operation.
func (c *Client) Do(ctx context.Context, r Request, out any) error {
	var body []byte
	if r.Body != nil {
		encoded, err := json.Marshal(r.Body)
		if err != nil {
			return &Error{Code: "invalid_request", Message: "request body cannot be encoded", Cause: err}
		}
		body = encoded
	}
	write := r.RequestID != ""
	start := int(c.next.Load())
	var last *Error
	uncertain := false
	for attempt := 0; attempt < c.attempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return c.finish(last, r, uncertain, err)
		}
		endpoint := c.endpoints[(start+attempt)%len(c.endpoints)]
		failure, retry, delay := c.once(ctx, endpoint, r, body, out)
		if failure == nil {
			c.next.Store(uint32((start + attempt) % len(c.endpoints)))
			return nil
		}
		if !retry {
			// A definitive server answer settles the outcome for this ID.
			uncertain = failure.Uncertain
		} else if write && failure.Uncertain {
			uncertain = true
		}
		last = failure
		if !retry || attempt == c.attempts-1 {
			break
		}
		if delay <= 0 {
			delay = min(c.delay<<attempt, 10*time.Second)
			delay = delay/2 + time.Duration(rand.Int64N(int64(delay/2)+1))
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return c.finish(last, r, uncertain, ctx.Err())
		case <-timer.C:
		}
	}
	return c.finish(last, r, uncertain, nil)
}

func (c *Client) finish(last *Error, r Request, uncertain bool, cause error) error {
	if last == nil {
		last = &Error{Code: "unavailable", Message: "request interrupted"}
	}
	out := *last
	if cause != nil {
		out.Cause = cause
	}
	out.RequestID = r.RequestID
	out.Uncertain = r.RequestID != "" && uncertain
	return &out
}

func (c *Client) once(ctx context.Context, endpoint string, r Request, body []byte, out any) (*Error, bool, time.Duration) {
	target := endpoint + r.Path
	if len(r.Query) > 0 {
		target += "?" + r.Query.Encode()
	}
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, r.Method, target, reader)
	if err != nil {
		return &Error{Code: "invalid_request", Message: "request cannot be built", Cause: err}, false, 0
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if r.RequestID != "" {
		req.Header.Set("Dubi-Request-ID", r.RequestID)
	}
	if r.Consistency != "" {
		req.Header.Set("Dubi-Consistency", r.Consistency)
	}
	response, err := c.http.Do(req)
	if err != nil {
		// A refused dial never reached the server; anything later may have.
		return &Error{Code: "unavailable", Message: "request failed", Cause: err, Uncertain: !dialFailure(err)}, true, 0
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, MaxResponseBytes+1))
	if err != nil || len(data) > MaxResponseBytes {
		if err == nil {
			err = errors.New("response too large")
		}
		return &Error{Status: response.StatusCode, Code: "unavailable", Message: "response incomplete", Cause: err, Uncertain: true}, true, 0
	}
	if response.StatusCode >= 200 && response.StatusCode < 300 {
		if out == nil || len(data) == 0 && response.StatusCode == http.StatusNoContent {
			return nil, false, 0
		}
		if err := json.Unmarshal(data, out); err != nil {
			// A lost or malformed success response never becomes a success.
			return &Error{Status: response.StatusCode, Code: "unavailable", Message: "malformed response", Cause: err, Uncertain: true}, true, 0
		}
		return nil, false, 0
	}
	var problem struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	_ = json.Unmarshal(data, &problem)
	if problem.Code == "" {
		problem.Code = statusCode(response.StatusCode)
	}
	failure := &Error{Status: response.StatusCode, Code: problem.Code, Message: problem.Message}
	failure.Uncertain = problem.Code == "outcome_unknown"
	retry := response.StatusCode == http.StatusTooManyRequests || response.StatusCode == http.StatusServiceUnavailable
	var delay time.Duration
	if seconds, err := strconv.Atoi(response.Header.Get("Retry-After")); err == nil && seconds >= 0 {
		delay = min(time.Duration(seconds)*time.Second, 10*time.Second)
	}
	return failure, retry, delay
}

func dialFailure(err error) bool {
	var op *net.OpError
	return errors.As(err, &op) && op.Op == "dial"
}

func statusCode(status int) string {
	switch status {
	case http.StatusBadRequest:
		return "invalid_request"
	case http.StatusUnauthorized:
		return "unauthorized"
	case http.StatusForbidden:
		return "forbidden"
	case http.StatusNotFound:
		return "not_found"
	case http.StatusConflict:
		return "conflict"
	case http.StatusRequestEntityTooLarge:
		return "too_large"
	case http.StatusTooManyRequests:
		return "busy"
	case http.StatusServiceUnavailable:
		return "unavailable"
	}
	return "internal_error"
}
