package client

import (
	"context"
	"net/url"
	"strconv"
	"time"
)

const cachePath = "/v1/cache"

// Cache is a handle on one Cachebase. Values are raw bytes (at most 64 KiB);
// encoding them is the caller's choice.
type Cache struct {
	c   *Client
	key string // empty for the default Cachebase
}

// Cache returns the Tenant's default Cachebase. It exists without setup.
func (c *Client) Cache() *Cache { return &Cache{c: c} }

// Cachebase returns a named Cachebase by its key. The key is resolved to the
// Cachebase ID on first use; "default" is the default Cachebase.
func (c *Client) Cachebase(key string) *Cache {
	if key == "default" {
		key = ""
	}
	return &Cache{c: c, key: key}
}

// CacheEntry is a stored value. ExpiresAt is zero and TTL is -1 for an entry
// without expiry.
type CacheEntry struct {
	Key       string
	Value     []byte
	Version   string
	ExpiresAt time.Time
	TTL       time.Duration
}

type cacheEntryWire struct {
	Version   string `json:"version"`
	Value     []byte `json:"value"`
	ExpiresAt int64  `json:"expires_at"`
	TTLMillis int64  `json:"ttl_ms"`
}

func (w cacheEntryWire) entry(key string) *CacheEntry {
	e := &CacheEntry{Key: key, Value: w.Value, Version: w.Version, TTL: -1}
	if e.Value == nil {
		e.Value = []byte{}
	}
	if w.ExpiresAt != 0 {
		e.ExpiresAt = time.UnixMilli(w.ExpiresAt)
		e.TTL = time.Duration(w.TTLMillis) * time.Millisecond
	}
	return e
}

// Get reads a key. A missing or expired key fails with ErrNotFound.
// Options: Consistency, NoMemoryCache.
func (k *Cache) Get(ctx context.Context, key string, opts ...Option) (*CacheEntry, error) {
	o, err := k.c.collect(opts, optConsistency|optNoMemory)
	if err != nil {
		return nil, err
	}
	r, err := k.request(ctx, "GET", "/entry", key, nil)
	if err != nil {
		return nil, err
	}
	if o.noMemory {
		r.Query.Set("memory_cache", "false")
	}
	r.Consistency = o.consistency
	return readCall(ctx, k.c, r, func(w cacheEntryWire) (*CacheEntry, error) { return w.entry(key), nil })
}

type cacheMutation struct {
	RequestID string `json:"request_id"`
	Value     []byte `json:"value,omitempty"`
	Version   string `json:"version,omitempty"`
	IfAbsent  bool   `json:"if_absent,omitempty"`
	ExpiresAt int64  `json:"expires_at,omitempty"`
}

// Put stores value. Without an expiry option the entry is persistent; an
// existing TTL is replaced, not kept.
// Options: TTL, ExpiresAt, IfAbsent, IfVersion, WithRequestID.
func (k *Cache) Put(ctx context.Context, key string, value []byte, opts ...Option) (WriteResult, error) {
	o, err := k.c.collect(opts, optExpiry|optIfAbsent|optVersion|optRequestID)
	if err != nil {
		return WriteResult{}, err
	}
	body := cacheMutation{RequestID: o.requestID, Value: value, Version: o.version, IfAbsent: o.ifAbsent, ExpiresAt: o.expiresMillis()}
	return k.write(ctx, "PUT", "/entry", key, o.requestID, body)
}

// Delete removes a key. Deleting a missing key succeeds with Deleted false.
// Options: IfVersion, WithRequestID.
func (k *Cache) Delete(ctx context.Context, key string, opts ...Option) (WriteResult, error) {
	o, err := k.c.collect(opts, optVersion|optRequestID)
	if err != nil {
		return WriteResult{}, err
	}
	return k.write(ctx, "DELETE", "/entry", key, o.requestID, cacheMutation{RequestID: o.requestID, Version: o.version})
}

// ExpireAt sets an absolute expiry on an existing key; the zero time removes
// the expiry. It never revives an expired key. Options: WithRequestID.
func (k *Cache) ExpireAt(ctx context.Context, key string, at time.Time, opts ...Option) (WriteResult, error) {
	o, err := k.c.collect(opts, optRequestID)
	if err != nil {
		return WriteResult{}, err
	}
	millis := int64(0)
	if !at.IsZero() {
		millis = at.UnixMilli()
	}
	body := struct {
		RequestID string `json:"request_id"`
		ExpiresAt *int64 `json:"expires_at"`
	}{o.requestID, &millis}
	return k.write(ctx, "PUT", "/ttl", key, o.requestID, body)
}

// Expire sets the expiry to ttl from now; ttl <= 0 removes the expiry.
func (k *Cache) Expire(ctx context.Context, key string, ttl time.Duration, opts ...Option) (WriteResult, error) {
	at := time.Time{}
	if ttl > 0 {
		at = time.Now().Add(ttl)
	}
	return k.ExpireAt(ctx, key, at, opts...)
}

// TTL returns the remaining lifetime, -1 for no expiry. A missing key fails
// with ErrNotFound. Options: Consistency.
func (k *Cache) TTL(ctx context.Context, key string, opts ...Option) (time.Duration, error) {
	o, err := k.c.collect(opts, optConsistency)
	if err != nil {
		return 0, err
	}
	r, err := k.request(ctx, "GET", "/ttl", key, nil)
	if err != nil {
		return 0, err
	}
	r.Consistency = o.consistency
	return readCall(ctx, k.c, r, func(w struct {
		TTL int64 `json:"ttl_ms"`
	}) (time.Duration, error) {
		if w.TTL < 0 {
			return -1, nil
		}
		return time.Duration(w.TTL) * time.Millisecond, nil
	})
}

// CounterResult is the outcome of Increment.
type CounterResult struct {
	WriteResult
	Value int64
}

// Increment atomically adds delta and returns the new value. A missing key
// starts from 0; an existing TTL is kept. Options: WithRequestID.
func (k *Cache) Increment(ctx context.Context, key string, delta int64, opts ...Option) (CounterResult, error) {
	o, err := k.c.collect(opts, optRequestID)
	if err != nil {
		return CounterResult{}, err
	}
	r, err := k.request(ctx, "POST", "/increment", key, struct {
		RequestID string `json:"request_id"`
		Delta     string `json:"delta"`
	}{o.requestID, strconv.FormatInt(delta, 10)})
	if err != nil {
		return CounterResult{}, err
	}
	r.RequestID = o.requestID
	type wire struct {
		WriteResult
		Value string `json:"value"`
	}
	return writeCall(ctx, k.c, r, func(w wire) (CounterResult, error) {
		value, err := strconv.ParseInt(w.Value, 10, 64)
		if err != nil {
			return CounterResult{}, &Error{Code: CodeUnavailable, Message: "malformed counter value", RequestID: w.RequestID}
		}
		return CounterResult{WriteResult: w.WriteResult, Value: value}, nil
	})
}

// CacheItem is one result of a batch read: Entry, or Err (ErrNotFound for a
// missing key).
type CacheItem struct {
	Key   string
	Entry *CacheEntry
	Err   error
}

type cacheOutcome struct {
	Key    string          `json:"key"`
	Entry  *cacheEntryWire `json:"entry"`
	Result *WriteResult    `json:"result"`
	Error  *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func (out cacheOutcome) err(requestID string) error {
	if out.Error == nil {
		return nil
	}
	e := &Error{Code: canonicalCode(out.Error.Code), Message: out.Error.Message, RequestID: requestID}
	e.Uncertain = requestID != "" && (e.Code == CodeOutcomeUnknown || e.Code == CodeUnavailable || e.Code == CodeBusy)
	return e
}

// GetMany reads up to 64 keys in order, duplicates kept. It is not a snapshot.
// Options: Consistency, NoMemoryCache.
func (k *Cache) GetMany(ctx context.Context, keys []string, opts ...Option) ([]CacheItem, error) {
	o, err := k.c.collect(opts, optConsistency|optNoMemory)
	if err != nil {
		return nil, err
	}
	body := struct {
		Operation   string   `json:"operation"`
		MemoryCache *bool    `json:"memory_cache,omitempty"`
		Keys        []string `json:"keys"`
	}{Operation: "get", Keys: keys}
	if o.noMemory {
		body.MemoryCache = new(bool)
	}
	r, err := k.request(ctx, "POST", "/batch", "", body)
	if err != nil {
		return nil, err
	}
	r.Consistency = o.consistency
	return readCall(ctx, k.c, r, func(w struct {
		Items []cacheOutcome `json:"items"`
	}) ([]CacheItem, error) {
		items := make([]CacheItem, len(w.Items))
		for i, out := range w.Items {
			items[i] = CacheItem{Key: out.Key, Err: out.err("")}
			if out.Entry != nil && out.Error == nil {
				items[i].Entry = out.Entry.entry(out.Key)
			}
		}
		return items, nil
	})
}

// CachePut is one item of PutMany. PutMany fills an empty RequestID and turns
// TTL into ExpiresAt in place, so the same slice can be sent again to retry
// the items that failed.
type CachePut struct {
	Key       string
	Value     []byte
	TTL       time.Duration
	ExpiresAt time.Time
	IfAbsent  bool
	Version   string
	RequestID string
}

// CacheWrite is one result of a batch write.
type CacheWrite struct {
	Key    string
	Result *WriteResult
	Err    error
}

// PutMany writes up to 64 distinct keys. It is not a transaction: check each
// item's Err; successful items stay committed when others fail.
func (k *Cache) PutMany(ctx context.Context, items []CachePut) ([]CacheWrite, error) {
	type item struct {
		Key string `json:"key"`
		cacheMutation
	}
	wire := make([]item, len(items))
	ids := make([]string, len(items))
	for i := range items {
		p := &items[i]
		if p.RequestID == "" {
			p.RequestID = k.c.requestID()
		}
		if p.TTL > 0 && p.ExpiresAt.IsZero() {
			p.ExpiresAt, p.TTL = time.Now().Add(p.TTL), 0
		}
		if !ValidRequestID(p.RequestID) || p.IfAbsent && p.Version != "" {
			return nil, invalid("item " + strconv.Itoa(i) + " has an invalid request ID or conditions")
		}
		expires := int64(0)
		if !p.ExpiresAt.IsZero() {
			expires = p.ExpiresAt.UnixMilli()
		}
		ids[i] = p.RequestID
		wire[i] = item{Key: p.Key, cacheMutation: cacheMutation{RequestID: p.RequestID, Value: p.Value, Version: p.Version, IfAbsent: p.IfAbsent, ExpiresAt: expires}}
	}
	return k.batchWrite(ctx, "put", wire, ids)
}

// CacheDelete is one item of DeleteMany; RequestID is filled in place.
type CacheDelete struct {
	Key       string
	Version   string
	RequestID string
}

// DeleteMany deletes up to 64 distinct keys, item by item like PutMany.
func (k *Cache) DeleteMany(ctx context.Context, items []CacheDelete) ([]CacheWrite, error) {
	type item struct {
		Key       string `json:"key"`
		RequestID string `json:"request_id"`
		Version   string `json:"version,omitempty"`
	}
	wire := make([]item, len(items))
	ids := make([]string, len(items))
	for i := range items {
		if items[i].RequestID == "" {
			items[i].RequestID = k.c.requestID()
		}
		if !ValidRequestID(items[i].RequestID) {
			return nil, invalid("item " + strconv.Itoa(i) + " has an invalid request ID")
		}
		ids[i] = items[i].RequestID
		wire[i] = item{Key: items[i].Key, RequestID: items[i].RequestID, Version: items[i].Version}
	}
	return k.batchWrite(ctx, "delete", wire, ids)
}

func (k *Cache) batchWrite(ctx context.Context, operation string, items any, ids []string) ([]CacheWrite, error) {
	r, err := k.request(ctx, "POST", "/batch", "", struct {
		Operation string `json:"operation"`
		Items     any    `json:"items"`
	}{operation, items})
	if err != nil {
		return nil, err
	}
	// The batch has no single identity; items carry their own request IDs,
	// so it is retried and resent as a whole with the same bytes.
	r.batch = true
	type wire struct {
		Items []cacheOutcome `json:"items"`
	}
	return writeCall(ctx, k.c, r, func(w wire) ([]CacheWrite, error) {
		if len(w.Items) != len(ids) {
			return nil, &Error{Code: CodeUnavailable, Message: "batch result has the wrong number of items", Uncertain: true}
		}
		out := make([]CacheWrite, len(w.Items))
		for i, item := range w.Items {
			out[i] = CacheWrite{Key: item.Key, Result: item.Result, Err: item.err(ids[i])}
		}
		return out, nil
	})
}

// CacheKey describes a stored key without its value.
type CacheKey struct {
	Key       string    `json:"key"`
	Version   string    `json:"version"`
	Size      *uint64   `json:"value_bytes"`
	ExpiresAt time.Time `json:"-"`
	Expires   int64     `json:"expires_at"`
}

// ListOptions pages through a listing. Limit 0 uses the server default.
type ListOptions struct {
	Prefix string
	Query  string
	Limit  int
	Cursor string
}

// CacheKeyPage is one page of keys. An empty Next ends the listing; a page
// may be empty while Next is not.
type CacheKeyPage struct {
	Items []CacheKey
	Next  string
}

// List pages through keys, newest first. Pages are not a snapshot.
func (k *Cache) List(ctx context.Context, o ListOptions) (CacheKeyPage, error) {
	r, err := k.request(ctx, "GET", "", "", nil)
	if err != nil {
		return CacheKeyPage{}, err
	}
	setList(r.Query, o)
	if o.Query != "" {
		r.Query.Set("q", o.Query)
	}
	return readCall(ctx, k.c, r, func(w struct {
		Items      []CacheKey `json:"items"`
		NextCursor string     `json:"next_cursor"`
	}) (CacheKeyPage, error) {
		for i := range w.Items {
			if w.Items[i].Expires != 0 {
				w.Items[i].ExpiresAt = time.UnixMilli(w.Items[i].Expires)
			}
		}
		return CacheKeyPage{Items: w.Items, Next: w.NextCursor}, nil
	})
}

func setList(q url.Values, o ListOptions) {
	if o.Prefix != "" {
		q.Set("prefix", o.Prefix)
	}
	if o.Limit > 0 {
		q.Set("limit", strconv.Itoa(o.Limit))
	}
	if o.Cursor != "" {
		q.Set("cursor", o.Cursor)
	}
}

func (k *Cache) write(ctx context.Context, method, op, key, requestID string, body any) (WriteResult, error) {
	r, err := k.request(ctx, method, op, key, body)
	if err != nil {
		return WriteResult{}, err
	}
	r.RequestID = requestID
	return writeCall(ctx, k.c, r, same[WriteResult])
}

// request builds a Cache data request, resolving a named Cachebase.
func (k *Cache) request(ctx context.Context, method, op, key string, body any) (Request, error) {
	q := url.Values{}
	if key != "" {
		q.Set("key", key)
	}
	if k.key != "" {
		id, err := k.c.cachebaseID(ctx, k.key)
		if err != nil {
			return Request{}, err
		}
		q.Set("cachebase_id", id)
	}
	return Request{Method: method, Path: cachePath + op, Query: q, Body: body}, nil
}

// Cachebase management.

// CachebaseInfo describes a Cachebase.
type CachebaseInfo struct {
	ID          string `json:"id"`
	Key         string `json:"key"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Version     string `json:"version"`
	Default     bool   `json:"default"`
	MaxKeyBytes int    `json:"max_key_bytes"`
}

// CachebaseResult is the outcome of a Cachebase change.
type CachebaseResult struct {
	CachebaseInfo
	RequestID string `json:"request_id"`
	Replayed  bool   `json:"replayed"`
	Deleted   bool   `json:"deleted"`
}

// CreateCachebase creates a named Cachebase. Options: WithRequestID.
func (c *Client) CreateCachebase(ctx context.Context, key, name string, opts ...Option) (CachebaseResult, error) {
	o, err := c.collect(opts, optRequestID)
	if err != nil {
		return CachebaseResult{}, err
	}
	r := Request{Method: "POST", Path: cachePath + "/cachebases", RequestID: o.requestID, Body: struct {
		RequestID string `json:"request_id"`
		Key       string `json:"key"`
		Name      string `json:"name"`
	}{o.requestID, key, name}}
	return writeCall(ctx, c, r, func(w CachebaseResult) (CachebaseResult, error) {
		c.mu.Lock()
		c.cachebases[w.Key] = w.ID
		c.mu.Unlock()
		return w, nil
	})
}

// CachebasePage is one page of Cachebases.
type CachebasePage struct {
	Items []CachebaseInfo `json:"items"`
	Next  string          `json:"next_cursor"`
}

// Cachebases pages through the Tenant's Cachebases, default first.
func (c *Client) Cachebases(ctx context.Context, o ListOptions) (CachebasePage, error) {
	q := url.Values{}
	setList(q, o)
	return readCall(ctx, c, Request{Method: "GET", Path: cachePath + "/cachebases", Query: q}, same[CachebasePage])
}

// Info returns this Cachebase.
func (k *Cache) Info(ctx context.Context) (CachebaseInfo, error) {
	r, err := k.request(ctx, "GET", "/cachebase", "", nil)
	if err != nil {
		return CachebaseInfo{}, err
	}
	return readCall(ctx, k.c, r, same[CachebaseInfo])
}

// Clear removes every key, keeping the Cachebase. version is from Info.
func (k *Cache) Clear(ctx context.Context, version string, opts ...Option) (CachebaseResult, error) {
	return k.manage(ctx, "POST", "/cachebase/clear", version, opts)
}

// Drop deletes a named Cachebase and its data. version is from Info.
func (k *Cache) Drop(ctx context.Context, version string, opts ...Option) (CachebaseResult, error) {
	res, err := k.manage(ctx, "DELETE", "/cachebase", version, opts)
	if err == nil {
		k.c.mu.Lock()
		delete(k.c.cachebases, k.key)
		k.c.mu.Unlock()
	}
	return res, err
}

func (k *Cache) manage(ctx context.Context, method, op, version string, opts []Option) (CachebaseResult, error) {
	o, err := k.c.collect(opts, optRequestID)
	if err != nil {
		return CachebaseResult{}, err
	}
	r, err := k.request(ctx, method, op, "", struct {
		RequestID string `json:"request_id"`
		Version   string `json:"version"`
	}{o.requestID, version})
	if err != nil {
		return CachebaseResult{}, err
	}
	if k.key == "" {
		// Management calls name the Cachebase explicitly, the default too.
		info, err := k.Info(ctx)
		if err != nil {
			return CachebaseResult{}, err
		}
		r.Query.Set("cachebase_id", info.ID)
	}
	r.RequestID = o.requestID
	return writeCall(ctx, k.c, r, same[CachebaseResult])
}

// cachebaseID resolves a Cachebase key once per Client.
func (c *Client) cachebaseID(ctx context.Context, key string) (string, error) {
	c.mu.Lock()
	id, ok := c.cachebases[key]
	c.mu.Unlock()
	if ok {
		return id, nil
	}
	cursor := ""
	for {
		page, err := c.Cachebases(ctx, ListOptions{Limit: 64, Cursor: cursor})
		if err != nil {
			return "", err
		}
		for _, item := range page.Items {
			if item.Key == key {
				c.mu.Lock()
				c.cachebases[key] = item.ID
				c.mu.Unlock()
				return item.ID, nil
			}
		}
		if page.Next == "" {
			return "", &Error{Status: 404, Code: "cachebase_not_found", Message: "no Cachebase with key " + strconv.Quote(key)}
		}
		cursor = page.Next
	}
}
