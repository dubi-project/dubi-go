package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// MaxResponseBytes bounds a single response body read into memory.
const MaxResponseBytes = 32 << 20

// Request is one logical call of the public API. Typed module methods build
// it; Do is exported as the escape hatch for routes the SDK does not wrap yet.
//
// A non-empty RequestID marks a write: it is sent as Dubi-Request-ID and kept
// unchanged, with the exact same body bytes, across retries and endpoints.
type Request struct {
	Method string
	Path   string
	Query  url.Values
	Header http.Header
	// Body is a JSON value, or raw bytes ([]byte, io.Reader) sent with
	// ContentType. An io.ReadSeeker is rewound before each attempt; any other
	// io.Reader is sent at most once.
	Body        any
	ContentType string
	RequestID   string
	Consistency string

	// batch marks a write whose items carry their own request IDs.
	batch bool
	// once disables automatic retries.
	once bool
}

// Response is an undecoded success, for streaming downloads. Pass a
// **Response as out; the caller must close Body.
type Response struct {
	Status int
	Header http.Header
	Body   io.ReadCloser
}

// Do runs r with bounded retries. A successful body is decoded into out: JSON
// by default, raw into *[]byte, or left open for **Response. Only 429, 5xx and
// transport failures are retried; ctx bounds the whole call, retries included.
func (c *Client) Do(ctx context.Context, r Request, out any) error {
	if ctx == nil {
		return invalid("nil context")
	}
	body, replayable, err := prepareBody(&r)
	if err != nil {
		return err
	}
	write := r.RequestID != "" || r.batch
	if r.RequestID != "" && !ValidRequestID(r.RequestID) {
		return invalid("request ID must match [A-Za-z0-9][A-Za-z0-9_.-]{0,127}")
	}
	start := int(c.next.Load())
	var last *Error
	uncertain := false
	for attempt := 0; attempt < c.attempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return c.finish(last, r, uncertain, err)
		}
		reader, err := body()
		if err != nil {
			return c.finish(last, r, uncertain, err)
		}
		endpoint := c.endpoints[(start+attempt)%len(c.endpoints)]
		failure, retry, delay := c.once(ctx, endpoint, r, reader, out, write)
		if failure == nil {
			c.next.Store(uint32((start + attempt) % len(c.endpoints)))
			return nil
		}
		if !retry {
			// A definitive server answer settles the outcome for this ID.
			uncertain = failure.Uncertain
		} else if failure.Uncertain {
			uncertain = true
		}
		last = failure
		if !retry || !replayable || r.once || attempt == c.attempts-1 {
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

// prepareBody fixes the body bytes once, so every attempt sends the same
// request. It reports whether the body can be sent again.
func prepareBody(r *Request) (func() (io.Reader, error), bool, error) {
	switch v := r.Body.(type) {
	case nil:
		return func() (io.Reader, error) { return nil, nil }, true, nil
	case []byte:
		return func() (io.Reader, error) { return bytes.NewReader(v), nil }, true, nil
	case *rewinder:
		return func() (io.Reader, error) {
			_, err := v.ReadSeeker.Seek(v.origin, io.SeekStart)
			return v.ReadSeeker, err
		}, true, nil
	case io.ReadSeeker:
		origin, err := v.Seek(0, io.SeekCurrent)
		if err != nil {
			return nil, false, invalid("body cannot seek")
		}
		return func() (io.Reader, error) {
			_, err := v.Seek(origin, io.SeekStart)
			return v, err
		}, true, nil
	case io.Reader:
		used := false
		return func() (io.Reader, error) {
			if used {
				return nil, errors.New("dubi: body cannot be sent again")
			}
			used = true
			return v, nil
		}, false, nil
	default:
		data, err := json.Marshal(v)
		if err != nil {
			return nil, false, invalid("body cannot be encoded as JSON")
		}
		r.Body = data
		if r.ContentType == "" {
			r.ContentType = "application/json"
		}
		return func() (io.Reader, error) { return bytes.NewReader(data), nil }, true, nil
	}
}

// rewinder pins a seekable body to the position of the original call, so a
// later Resend sends the same bytes again.
type rewinder struct {
	io.ReadSeeker
	origin int64
}

func pin(body any) (any, error) {
	if seeker, ok := body.(io.ReadSeeker); ok {
		if _, isRewinder := body.(*rewinder); !isRewinder {
			origin, err := seeker.Seek(0, io.SeekCurrent)
			if err != nil {
				return nil, invalid("body cannot seek")
			}
			return &rewinder{seeker, origin}, nil
		}
	}
	return body, nil
}

func (c *Client) finish(last *Error, r Request, uncertain bool, cause error) error {
	if last == nil {
		last = &Error{Code: CodeUnavailable, Message: "request interrupted"}
	}
	out := *last
	if cause != nil {
		out.Cause = cause
	}
	out.RequestID = r.RequestID
	out.Uncertain = (r.RequestID != "" || r.batch) && uncertain
	return &out
}

func (c *Client) once(ctx context.Context, endpoint string, r Request, body io.Reader, out any, write bool) (*Error, bool, time.Duration) {
	target := endpoint + r.Path
	if len(r.Query) > 0 {
		target += "?" + r.Query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, r.Method, target, body)
	if err != nil {
		return &Error{Code: CodeInvalidRequest, Message: "request cannot be built", Cause: err}, false, 0
	}
	for name, values := range r.Header {
		req.Header[name] = append([]string(nil), values...)
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if req.Header.Get("Accept") == "" {
		req.Header.Set("Accept", "application/json")
	}
	if body != nil && r.ContentType != "" {
		req.Header.Set("Content-Type", r.ContentType)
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
		return &Error{Code: CodeUnavailable, Message: "request failed", Cause: err, Uncertain: write && !dialFailure(err)}, true, 0
	}
	success := response.StatusCode >= 200 && response.StatusCode < 300
	if stream, ok := out.(**Response); ok && success {
		*stream = &Response{Status: response.StatusCode, Header: response.Header, Body: response.Body}
		return nil, false, 0
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, MaxResponseBytes+1))
	if err != nil || len(data) > MaxResponseBytes {
		if err == nil {
			err = errors.New("response too large")
		}
		return &Error{Status: response.StatusCode, Code: CodeUnavailable, Message: "response incomplete", Cause: err, Uncertain: write}, true, 0
	}
	if success {
		switch target := out.(type) {
		case nil:
		case *[]byte:
			*target = data
		default:
			if err := json.Unmarshal(data, out); err != nil {
				// A lost or malformed success response never becomes a success.
				return &Error{Status: response.StatusCode, Code: CodeUnavailable, Message: "malformed response", Cause: err, Uncertain: write}, true, 0
			}
		}
		return nil, false, 0
	}
	var problem struct {
		Code        string   `json:"code"`
		Message     string   `json:"message"`
		Suggestions []string `json:"suggestions"`
	}
	_ = json.Unmarshal(data, &problem)
	if problem.Code == "" {
		problem.Code = statusCode(response.StatusCode)
	}
	failure := &Error{Status: response.StatusCode, Code: canonicalCode(problem.Code), Message: problem.Message, Suggestions: problem.Suggestions, body: data}
	retry := response.StatusCode == http.StatusTooManyRequests || response.StatusCode >= 500
	// A write answered with 5xx may have committed; 429 is admission control.
	failure.Uncertain = failure.Code == CodeOutcomeUnknown || write && response.StatusCode >= 500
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
		return CodeInvalidRequest
	case http.StatusUnauthorized:
		return CodeUnauthorized
	case http.StatusForbidden:
		return CodeForbidden
	case http.StatusNotFound:
		return CodeNotFound
	case http.StatusConflict:
		return "conflict"
	case http.StatusRequestEntityTooLarge:
		return CodeTooLarge
	case http.StatusTooManyRequests:
		return CodeBusy
	case http.StatusServiceUnavailable:
		return CodeUnavailable
	}
	return CodeInternalError
}
