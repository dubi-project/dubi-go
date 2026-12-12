package client

import (
	"time"
)

// Option adjusts one call. Each method documents the options it accepts and
// rejects the others with ErrInvalidRequest, so a misplaced option never
// silently changes meaning.
type Option func(*options)

type options struct {
	set uint32

	requestID   string
	expiresAt   time.Time // zero with persist means "no expiry"
	persist     bool
	ifAbsent    bool
	version     string
	consistency string
	noMemory    bool

	contentType string
	metadata    map[string]string
	tags        map[string]string
	fileVersion *string
	gzip        bool
}

const (
	optRequestID uint32 = 1 << iota
	optExpiry
	optIfAbsent
	optVersion
	optConsistency
	optNoMemory
	optContentType
	optMetadata
	optTags
	optFileVersion
	optGzip
)

var optionNames = map[uint32]string{
	optRequestID: "WithRequestID", optExpiry: "TTL/ExpiresAt", optIfAbsent: "IfAbsent",
	optVersion: "IfVersion/IfRevision", optConsistency: "Consistency", optNoMemory: "NoMemoryCache",
	optContentType: "ContentType", optMetadata: "Metadata", optTags: "Tags", optFileVersion: "FileVersion",
	optGzip: "Gzip",
}

// WithRequestID sets the write's request ID instead of generating one. Use it
// to retry a write after a restart: the ID, the arguments and any expiry must
// be identical to the first attempt (use ExpiresAt, not TTL).
func WithRequestID(id string) Option {
	return func(o *options) { o.set |= optRequestID; o.requestID = id }
}

// TTL sets an expiry relative to now. It is converted to an absolute deadline
// once per call, so automatic retries and Resend keep the same deadline.
func TTL(d time.Duration) Option {
	return func(o *options) {
		o.set |= optExpiry
		if d <= 0 {
			o.persist, o.expiresAt = true, time.Time{}
			return
		}
		o.persist, o.expiresAt = false, time.Now().Add(d)
	}
}

// ExpiresAt sets an absolute expiry. The zero time means no expiry.
func ExpiresAt(t time.Time) Option {
	return func(o *options) { o.set |= optExpiry; o.expiresAt, o.persist = t, t.IsZero() }
}

// IfAbsent makes a write succeed only when the key does not exist; otherwise
// it fails with ErrVersionConflict.
func IfAbsent() Option {
	return func(o *options) { o.set |= optIfAbsent; o.ifAbsent = true }
}

// IfVersion makes a write succeed only when the entry still has version;
// otherwise it fails with ErrVersionConflict.
func IfVersion(version string) Option {
	return func(o *options) { o.set |= optVersion; o.version = version }
}

// IfRevision is IfVersion for File, whose versions are called revisions.
func IfRevision(revision string) Option { return IfVersion(revision) }

// Consistency selects the read level: "strong" (default), "lease" or
// "stale=<duration>" such as "stale=5s".
func Consistency(level string) Option {
	return func(o *options) { o.set |= optConsistency; o.consistency = level }
}

// NoMemoryCache makes a Cache read skip the gateway's short-lived memory
// cache and read State directly.
func NoMemoryCache() Option {
	return func(o *options) { o.set |= optNoMemory; o.noMemory = true }
}

// ContentType sets a File's MIME type, optionally with "; charset=...".
func ContentType(value string) Option {
	return func(o *options) { o.set |= optContentType; o.contentType = value }
}

// Metadata sets a File's metadata.
func Metadata(values map[string]string) Option {
	return func(o *options) { o.set |= optMetadata; o.metadata = values }
}

// Tags sets a File's tags.
func Tags(values map[string]string) Option {
	return func(o *options) { o.set |= optTags; o.tags = values }
}

// FileVersion selects a numbered File version. "null" selects the unnumbered
// slot; without it the current version is used.
func FileVersion(version string) Option {
	return func(o *options) { o.set |= optFileVersion; o.fileVersion = &version }
}

// Gzip compresses a Log append body when that makes it smaller.
func Gzip() Option {
	return func(o *options) { o.set |= optGzip; o.gzip = true }
}

// collect applies opts and rejects any option outside allowed. A write
// without WithRequestID gets a request ID from the client.
func (c *Client) collect(opts []Option, allowed uint32) (options, error) {
	var o options
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	if extra := o.set &^ allowed; extra != 0 {
		for bit, name := range optionNames {
			if extra&bit != 0 {
				return o, invalid(name + " is not accepted by this call")
			}
		}
	}
	if o.ifAbsent && o.version != "" {
		return o, invalid("IfAbsent and IfVersion are mutually exclusive")
	}
	if o.set&optRequestID != 0 && !ValidRequestID(o.requestID) {
		return o, invalid("request ID must match [A-Za-z0-9][A-Za-z0-9_.-]{0,127}")
	}
	if o.requestID == "" {
		o.requestID = c.requestID()
	}
	return o, nil
}

// expiresMillis returns the wire deadline: 0 for no expiry.
func (o options) expiresMillis() int64 {
	if o.persist || o.expiresAt.IsZero() {
		return 0
	}
	return o.expiresAt.UnixMilli()
}

// WriteResult acknowledges a write. Replayed means the server returned the
// stored result of an earlier attempt with the same request ID.
type WriteResult struct {
	RequestID string `json:"request_id"`
	Version   string `json:"version"`
	Deleted   bool   `json:"deleted"`
	Replayed  bool   `json:"replayed"`
}
