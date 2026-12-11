package dubi

import (
	"bytes"
	"encoding/json"
	"net/url"
	"strconv"
	"time"

	. "github.com/dubi-project/dubi-go/base"
	"github.com/dubi-project/dubi-go/internal/client"
)

const (
	cachePath      = "/v1/cache"
	cacheKeysLimit = 10000
)

var resCacheNoEntry = Result(1, "dubi.cache.miss", "缓存键不存在或已过期")

// Cache is a DUBI Cache handle bound to one Meta: every call carries that
// Meta's context, deadline and request identity. Values are stored as JSON.
// The handle records the result of its latest call in Result(); a cache miss
// is not a failure.
type Cache struct {
	meta   *Meta
	name   string
	result Res
	last   *pendingWrite
}

// CacheEntry is a stored value with its version, for conditional updates.
// TTL is -1 for a persistent entry.
type CacheEntry struct {
	Value     Any
	Version   string
	ExpiresAt time.Time
	TTL       time.Duration
}

type pendingWrite struct {
	request client.Request
	out     any
	after   func()
}

// Cache returns a handle on a Cachebase. Without a name, or with "default",
// it uses the Tenant's protected default Cachebase; no setup is needed.
func (m *Meta) Cache(name ...string) *Cache {
	c := &Cache{meta: m, result: OK}
	if len(name) > 0 && name[0] != "default" {
		c.name = name[0]
	}
	return c
}

// Result is the outcome of the latest call on this handle. Reading it does not
// clear it; the next call replaces it.
func (c *Cache) Result() Res { return c.result }

// Read returns the value, or nil when the key is missing or expired.
func (c *Cache) Read(key string) Any {
	if entry := c.Entry(key); entry != nil {
		return entry.Value
	}
	return nil
}

// Exists reports whether the key currently holds a value.
func (c *Cache) Exists(key string) bool { return c.Entry(key) != nil }

// Entry returns the value with its version, or nil when missing.
func (c *Cache) Entry(key string) *CacheEntry {
	var out struct {
		Version   string `json:"version"`
		Value     []byte `json:"value"`
		ExpiresAt int64  `json:"expires_at"`
		TTLMillis int64  `json:"ttl_ms"`
	}
	if !c.call(client.Request{Method: "GET", Path: cachePath + "/entry"}, key, &out) {
		if c.result.Status() == "dubi.not_found" {
			c.result = OK
		}
		return nil
	}
	entry := &CacheEntry{Value: decodeCacheValue(out.Value), Version: out.Version, TTL: -1}
	if out.ExpiresAt != 0 {
		entry.ExpiresAt = time.UnixMilli(out.ExpiresAt)
		entry.TTL = time.Duration(out.TTLMillis) * time.Millisecond
	}
	return entry
}

// Write stores value unconditionally. An optional expire sets the TTL;
// without it the entry is persistent.
func (c *Cache) Write(key string, value Any, expire ...time.Duration) bool {
	return c.put(key, value, "", false, expire)
}

// Create stores value only if the key is absent. It fails with
// dubi.version_conflict when the key already exists.
func (c *Cache) Create(key string, value Any, expire ...time.Duration) bool {
	return c.put(key, value, "", true, expire)
}

// Update stores value only if the entry still has version. It fails with
// dubi.version_conflict when the entry changed in the meantime.
func (c *Cache) Update(key string, value Any, version string, expire ...time.Duration) bool {
	if version == "" {
		c.result = dubiStatuses["invalid_request"]
		return false
	}
	return c.put(key, value, version, false, expire)
}

func (c *Cache) put(key string, value Any, version string, ifAbsent bool, expire []time.Duration) bool {
	data, err := json.Marshal(value)
	if err != nil {
		c.result = dubiStatuses["invalid_request"]
		return false
	}
	body := struct {
		Value     []byte `json:"value"`
		Version   string `json:"version,omitempty"`
		IfAbsent  bool   `json:"if_absent,omitempty"`
		ExpiresAt int64  `json:"expires_at,omitempty"`
	}{Value: data, Version: version, IfAbsent: ifAbsent, ExpiresAt: expiresAt(expire)}
	return c.write(client.Request{Method: "PUT", Path: cachePath + "/entry", Body: body}, key, nil)
}

// Delete removes the key. Deleting a missing key succeeds.
func (c *Cache) Delete(key string) bool {
	return c.write(client.Request{Method: "DELETE", Path: cachePath + "/entry", Body: struct{}{}}, key, nil)
}

// Expire sets a new TTL; zero or negative makes the entry persistent.
func (c *Cache) Expire(key string, ttl time.Duration) bool {
	at := expiresAt([]time.Duration{ttl})
	body := struct {
		ExpiresAt *int64 `json:"expires_at"`
	}{&at}
	return c.write(client.Request{Method: "PUT", Path: cachePath + "/ttl", Body: body}, key, nil)
}

// TTL returns the remaining lifetime, -1 for persistent. A missing key returns
// 0 with dubi.cache.miss.
func (c *Cache) TTL(key string) time.Duration {
	var out struct {
		TTL int64 `json:"ttl_ms"`
	}
	if !c.call(client.Request{Method: "GET", Path: cachePath + "/ttl"}, key, &out) {
		if c.result.Status() == "dubi.not_found" {
			c.result = resCacheNoEntry
		}
		return 0
	}
	if out.TTL < 0 {
		return -1
	}
	return time.Duration(out.TTL) * time.Millisecond
}

// Increment atomically adds delta (default 1) and returns the new value. A
// missing key starts from zero.
func (c *Cache) Increment(key string, delta ...int64) int64 {
	step := int64(1)
	if len(delta) > 0 {
		step = delta[0]
	}
	var out struct {
		Value string `json:"value"`
	}
	body := struct {
		Delta string `json:"delta"`
	}{strconv.FormatInt(step, 10)}
	if !c.write(client.Request{Method: "POST", Path: cachePath + "/increment", Body: body}, key, &out) {
		return 0
	}
	value, err := strconv.ParseInt(out.Value, 10, 64)
	if err != nil {
		c.result = resDubiError.With("malformed counter value")
		return 0
	}
	return value
}

// Keys lists keys with the prefix, at most 10000. A larger set is truncated
// and reported as a failure carrying the first 10000 keys.
func (c *Cache) Keys(prefix string) []string {
	keys := []string{}
	cursor := ""
	for {
		var page struct {
			Items []struct {
				Key string `json:"key"`
			} `json:"items"`
			NextCursor string `json:"next_cursor"`
		}
		query := url.Values{"limit": {"100"}}
		if prefix != "" {
			query.Set("prefix", prefix)
		}
		if cursor != "" {
			query.Set("cursor", cursor)
		}
		if !c.call(client.Request{Method: "GET", Path: cachePath, Query: query}, "", &page) {
			return keys
		}
		for _, item := range page.Items {
			keys = append(keys, item.Key)
		}
		if page.NextCursor == "" {
			return keys
		}
		if len(keys) >= cacheKeysLimit {
			c.result = dubiStatuses["too_large"]
			return keys[:cacheKeysLimit]
		}
		cursor = page.NextCursor
	}
}

// Resend repeats the latest write that ended in dubi.outcome_unknown, with the
// same request ID and body, so it takes effect at most once.
func (c *Cache) Resend() bool {
	if c.last == nil {
		c.result = resNothingToSend
		return false
	}
	return c.send(c.last)
}

func (c *Cache) write(r client.Request, key string, out any) bool {
	r.RequestID = c.meta.nextWriteID()
	if c.prepare(&r, key) == nil {
		return false
	}
	return c.send(&pendingWrite{request: r, out: out})
}

func (c *Cache) send(p *pendingWrite) bool {
	conn, res := DefaultRuntime().connect(c.meta.Context())
	if res.Fail() {
		c.result = res
		return false
	}
	err := conn.client.Do(c.meta.Context(), p.request, p.out)
	c.result = dubiResult(err)
	if c.result.Status() == resOutcomeUnknown.Status() {
		c.last = p
	} else {
		c.last = nil
	}
	return c.result.OK()
}

func (c *Cache) call(r client.Request, key string, out any) bool {
	conn := c.prepare(&r, key)
	if conn == nil {
		return false
	}
	err := conn.client.Do(c.meta.Context(), r, out)
	c.result = dubiResult(err)
	return c.result.OK()
}

// prepare connects, resolves the Cachebase and sets the key query. It
// returns nil, with the failure recorded, when the call cannot proceed.
func (c *Cache) prepare(r *client.Request, key string) *connection {
	conn, res := DefaultRuntime().connect(c.meta.Context())
	if res.Fail() {
		c.result = res
		return nil
	}
	if r.Query == nil {
		r.Query = url.Values{}
	}
	if key != "" {
		r.Query.Set("key", key)
	}
	if c.name != "" {
		id, res := c.cachebaseID(conn)
		if res.Fail() {
			c.result = res
			return nil
		}
		r.Query.Set("cachebase_id", id)
	}
	return conn
}

// cachebaseID resolves a Cachebase key to its ID once per connection.
func (c *Cache) cachebaseID(conn *connection) (string, Res) {
	conn.mu.Lock()
	id, ok := conn.cachebases[c.name]
	conn.mu.Unlock()
	if ok {
		return id, OK
	}
	cursor := ""
	for {
		var page struct {
			Items []struct {
				ID  string `json:"id"`
				Key string `json:"key"`
			} `json:"items"`
			NextCursor string `json:"next_cursor"`
		}
		query := url.Values{"limit": {"100"}}
		if cursor != "" {
			query.Set("cursor", cursor)
		}
		if err := conn.client.Do(c.meta.Context(), client.Request{Method: "GET", Path: cachePath + "/cachebases", Query: query}, &page); err != nil {
			return "", dubiResult(err)
		}
		for _, item := range page.Items {
			if item.Key == c.name {
				conn.mu.Lock()
				conn.cachebases[c.name] = item.ID
				conn.mu.Unlock()
				return item.ID, OK
			}
		}
		if page.NextCursor == "" {
			return "", dubiStatuses["cachebase_not_found"]
		}
		cursor = page.NextCursor
	}
}

func expiresAt(expire []time.Duration) int64 {
	if len(expire) == 0 || expire[0] <= 0 {
		return 0
	}
	return time.Now().Add(expire[0]).UnixMilli()
}

// decodeCacheValue reads JSON with integers kept as int64. Bytes written by a
// non-JSON client come back unchanged as []byte.
func decodeCacheValue(data []byte) Any {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil || decoder.More() {
		return data
	}
	return normalizeJSONNumbers(value)
}

func normalizeJSONNumbers(value any) any {
	switch v := value.(type) {
	case json.Number:
		if i, err := v.Int64(); err == nil {
			return i
		}
		f, _ := v.Float64()
		return f
	case map[string]any:
		out := Map{}
		for key, item := range v {
			out[key] = normalizeJSONNumbers(item)
		}
		return out
	case []any:
		for i, item := range v {
			v[i] = normalizeJSONNumbers(item)
		}
		return v
	}
	return value
}
