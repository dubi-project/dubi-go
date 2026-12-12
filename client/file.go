package client

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
)

const filePath = "/v1/file"

// Bucket is a handle on a File bucket, addressed by key or ID.
type Bucket struct {
	c    *Client
	name string
}

// Bucket returns a handle on the bucket with this key or ID.
func (c *Client) Bucket(keyOrID string) *Bucket { return &Bucket{c: c, name: keyOrID} }

// BucketInfo describes a bucket. Revision guards bucket changes.
type BucketInfo struct {
	ID          string `json:"id"`
	Key         string `json:"key"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Versioning  string `json:"versioning"`
	Revision    string `json:"revision"`
}

// FileInfo describes a stored file version. Version is nil for the
// unnumbered slot. Revision guards changes to this file.
type FileInfo struct {
	ID       string            `json:"id"`
	File     string            `json:"file"`
	Version  *string           `json:"version"`
	Revision string            `json:"revision"`
	Mimetype string            `json:"mimetype"`
	Charset  string            `json:"charset"`
	Size     int64             `json:"size"`
	SHA256   string            `json:"sha256"`
	Metadata map[string]string `json:"metadata"`
	Tags     map[string]string `json:"tags"`
	ETag     string            `json:"etag"`
}

// FileWrite is the outcome of a File write: the resulting file when there is
// one, and the write receipt.
type FileWrite struct {
	FileInfo
	RequestID string `json:"request_id"`
	Replayed  bool   `json:"replayed"`
	Changed   bool   `json:"changed"`
}

// BucketWrite is the outcome of a bucket change.
type BucketWrite struct {
	BucketInfo
	RequestID string `json:"request_id"`
	Replayed  bool   `json:"replayed"`
}

// CreateBucket creates a bucket. key is 1-63 ASCII letters or digits.
// Options: WithRequestID.
func (c *Client) CreateBucket(ctx context.Context, key, name string, opts ...Option) (BucketWrite, error) {
	o, err := c.collect(opts, optRequestID)
	if err != nil {
		return BucketWrite{}, err
	}
	r := Request{Method: "POST", Path: filePath + "/buckets", RequestID: o.requestID, Body: struct {
		Key  string `json:"key"`
		Name string `json:"name"`
	}{key, name}}
	return writeCall(ctx, c, r, same[BucketWrite])
}

// BucketPage is one page of buckets. An empty Next ends the listing.
type BucketPage struct {
	Items []BucketInfo
	Next  string
}

// Buckets pages through the Tenant's buckets.
func (c *Client) Buckets(ctx context.Context, o ListOptions) (BucketPage, error) {
	q := url.Values{}
	setList(q, o)
	return readCall(ctx, c, Request{Method: "GET", Path: filePath + "/buckets", Query: q}, func(w struct {
		Items  []BucketInfo `json:"items"`
		Cursor *string      `json:"cursor"`
	}) (BucketPage, error) {
		return BucketPage{Items: w.Items, Next: deref(w.Cursor)}, nil
	})
}

// Info returns the bucket.
func (b *Bucket) Info(ctx context.Context) (BucketInfo, error) {
	return readCall(ctx, b.c, Request{Method: "GET", Path: b.path("")}, same[BucketInfo])
}

// Drop deletes an empty bucket. revision is from Info. Options: WithRequestID.
func (b *Bucket) Drop(ctx context.Context, revision string, opts ...Option) (BucketWrite, error) {
	o, err := b.c.collect(opts, optRequestID)
	if err != nil {
		return BucketWrite{}, err
	}
	r := Request{Method: "DELETE", Path: b.path(""), Query: url.Values{"revision": {revision}}, RequestID: o.requestID}
	return writeCall(ctx, b.c, r, same[BucketWrite])
}

type uploadOptions struct {
	Metadata map[string]string `json:"metadata,omitempty"`
	Tags     map[string]string `json:"tags,omitempty"`
	Size     *int64            `json:"size,omitempty"`
	Absent   bool              `json:"absent,omitempty"`
	Revision string            `json:"revision,omitempty"`
}

// Put uploads a file, streaming body. Automatic retries and Resend need a
// body that can be read again: []byte, or an io.ReadSeeker such as *os.File
// or *bytes.Reader; any other io.Reader is sent once.
// Options: ContentType, Metadata, Tags, IfAbsent, IfRevision, WithRequestID.
func (b *Bucket) Put(ctx context.Context, file string, body io.Reader, opts ...Option) (FileWrite, error) {
	o, err := b.c.collect(opts, optContentType|optMetadata|optTags|optIfAbsent|optVersion|optRequestID)
	if err != nil {
		return FileWrite{}, err
	}
	header := http.Header{}
	control := uploadOptions{Metadata: o.metadata, Tags: o.tags, Absent: o.ifAbsent, Revision: o.version}
	if control.Metadata != nil || control.Tags != nil || control.Absent || control.Revision != "" {
		data, err := json.Marshal(control)
		if err != nil {
			return FileWrite{}, invalid("upload options cannot be encoded")
		}
		header.Set("Dubi-Options", base64.RawURLEncoding.EncodeToString(data))
	}
	contentType := o.contentType
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	var payload any = body
	if body == nil {
		payload = []byte{}
	}
	r := Request{Method: "PUT", Path: b.path("/object"), Query: url.Values{"file": {file}}, Header: header, Body: payload, ContentType: contentType, RequestID: o.requestID}
	result, err := writeCall(ctx, b.c, r, same[FileWrite])
	return result, conditionFailure(err, o)
}

// FileReader streams a file's content. Close it when done.
type FileReader struct {
	io.ReadCloser
	Info FileInfo
}

// Get opens a file for reading. Options: FileVersion.
func (b *Bucket) Get(ctx context.Context, file string, opts ...Option) (*FileReader, error) {
	o, err := b.c.collect(opts, optFileVersion)
	if err != nil {
		return nil, err
	}
	r := Request{Method: "GET", Path: b.path("/object"), Query: fileQuery(file, o), Header: http.Header{"Accept": {"*/*"}}}
	var response *Response
	if err := b.c.Do(ctx, r, &response); err != nil {
		return nil, err
	}
	h := response.Header
	info := FileInfo{ID: h.Get("Dubi-ID"), File: file, Revision: h.Get("Dubi-Revision"), SHA256: h.Get("Dubi-SHA256"), ETag: h.Get("ETag"), Size: -1}
	if v := h.Get("Dubi-Version"); v != "" && v != "null" {
		info.Version = &v
	}
	if size, err := strconv.ParseInt(h.Get("Content-Length"), 10, 64); err == nil {
		info.Size = size
	}
	info.Mimetype, info.Charset = splitContentType(h.Get("Content-Type"))
	return &FileReader{ReadCloser: response.Body, Info: info}, nil
}

// Stat returns a file's description without its content. Options: FileVersion.
func (b *Bucket) Stat(ctx context.Context, file string, opts ...Option) (FileInfo, error) {
	o, err := b.c.collect(opts, optFileVersion)
	if err != nil {
		return FileInfo{}, err
	}
	return readCall(ctx, b.c, Request{Method: "GET", Path: b.path("/info"), Query: fileQuery(file, o)}, same[FileInfo])
}

// Delete removes a file following the bucket's versioning; with FileVersion
// it permanently deletes that version.
// Options: FileVersion, IfRevision, WithRequestID.
func (b *Bucket) Delete(ctx context.Context, file string, opts ...Option) (FileWrite, error) {
	o, err := b.c.collect(opts, optFileVersion|optVersion|optRequestID)
	if err != nil {
		return FileWrite{}, err
	}
	q := fileQuery(file, o)
	if o.version != "" {
		q.Set("revision", o.version)
	}
	return writeCall(ctx, b.c, Request{Method: "DELETE", Path: b.path("/object"), Query: q, RequestID: o.requestID}, same[FileWrite])
}

// FileListOptions pages through files.
type FileListOptions struct {
	Prefix    string
	Delimiter string // "/" groups keys into virtual directories (Prefixes)
	Tags      map[string]string
	Limit     int
	Cursor    string
}

// FilePage is one page of files. An empty Next ends the listing; a page may
// be empty while Next is not.
type FilePage struct {
	Items    []FileInfo
	Prefixes []string
	Next     string
}

// List pages through current files.
func (b *Bucket) List(ctx context.Context, o FileListOptions) (FilePage, error) {
	q := url.Values{}
	setList(q, ListOptions{Prefix: o.Prefix, Limit: o.Limit, Cursor: o.Cursor})
	if o.Delimiter != "" {
		q.Set("delimiter", o.Delimiter)
	}
	for k, v := range o.Tags {
		q.Set("tag."+k, v)
	}
	return readCall(ctx, b.c, Request{Method: "GET", Path: b.path("/objects"), Query: q}, func(w struct {
		Items    []FileInfo `json:"items"`
		Prefixes []string   `json:"prefixes"`
		Cursor   *string    `json:"cursor"`
	}) (FilePage, error) {
		return FilePage{Items: w.Items, Prefixes: w.Prefixes, Next: deref(w.Cursor)}, nil
	})
}

// CopySource names the file to copy from. Bucket defaults to the target.
type CopySource struct {
	Bucket   string  `json:"bucket,omitempty"`
	File     string  `json:"file"`
	Version  *string `json:"version,omitempty"`
	Revision string  `json:"revision,omitempty"`
}

// Copy copies src to file in this bucket.
// Options: IfAbsent, IfRevision (of the target), WithRequestID.
func (b *Bucket) Copy(ctx context.Context, file string, src CopySource, opts ...Option) (FileWrite, error) {
	o, err := b.c.collect(opts, optIfAbsent|optVersion|optRequestID)
	if err != nil {
		return FileWrite{}, err
	}
	body := struct {
		Source   CopySource `json:"source"`
		Absent   bool       `json:"absent,omitempty"`
		Revision string     `json:"revision,omitempty"`
	}{src, o.ifAbsent, o.version}
	result, err := writeCall(ctx, b.c, Request{Method: "POST", Path: b.path("/copy"), Query: url.Values{"file": {file}}, Body: body, RequestID: o.requestID}, same[FileWrite])
	return result, conditionFailure(err, o)
}

// Rename moves file to newFile, keeping its ID and history. revision is the
// file's current revision. Options: WithRequestID.
func (b *Bucket) Rename(ctx context.Context, file, newFile, revision string, opts ...Option) (FileWrite, error) {
	o, err := b.c.collect(opts, optRequestID)
	if err != nil {
		return FileWrite{}, err
	}
	body := struct {
		File     string `json:"file"`
		Revision string `json:"revision"`
	}{newFile, revision}
	return writeCall(ctx, b.c, Request{Method: "POST", Path: b.path("/rename"), Query: url.Values{"file": {file}}, Body: body, RequestID: o.requestID}, same[FileWrite])
}

// FileRequest is the recorded state of a File write: pending, committed,
// rejected or unknown.
type FileRequest struct {
	RequestID string          `json:"request_id"`
	State     string          `json:"state"`
	Result    json.RawMessage `json:"result,omitempty"`
	Error     *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

// FileRequest looks up a File write by request ID. Not found does not prove
// the write never ran.
func (c *Client) FileRequest(ctx context.Context, requestID string) (FileRequest, error) {
	return readCall(ctx, c, Request{Method: "GET", Path: filePath + "/requests/" + url.PathEscape(requestID)}, same[FileRequest])
}

// conditionFailure reports a failed IfAbsent as version_conflict, the shared
// code for every failed write condition. File still answers already_exists.
func conditionFailure(err error, o options) error {
	var failure *Error
	if o.ifAbsent && errors.As(err, &failure) && failure.Code == "already_exists" {
		failure.Code = CodeVersionConflict
	}
	return err
}

func (b *Bucket) path(op string) string {
	return filePath + "/buckets/" + url.PathEscape(b.name) + op
}

func fileQuery(file string, o options) url.Values {
	q := url.Values{"file": {file}}
	if o.fileVersion != nil {
		q.Set("version", *o.fileVersion)
	}
	return q
}

func splitContentType(value string) (string, string) {
	mimetype, charset := value, ""
	for i := 0; i < len(value); i++ {
		if value[i] == ';' {
			mimetype = value[:i]
			params := value[i+1:]
			for len(params) > 0 && params[0] == ' ' {
				params = params[1:]
			}
			if len(params) > 8 && params[:8] == "charset=" {
				charset = params[8:]
			}
			break
		}
	}
	return mimetype, charset
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
