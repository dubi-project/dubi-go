package dubi

import (
	"context"
	"time"

	"github.com/dubi-project/dubi-go/client"
)

// Cache is ctx.Cache: the Project's Cachebase, and Base for any other.
//
//	entry, err := ctx.Cache.Get("user:1")            // errors.Is(err, client.ErrNotFound) on a miss
//	_, err = ctx.Cache.Put("user:1", data, client.TTL(time.Hour))
//	_, err = ctx.Cache.Base("sessions").Put("s1", token, client.IfAbsent())
//
// The methods are client.Cache's, without the context argument: each call
// runs under the request's context, and a write without WithRequestID gets
// an ID derived from the request, so a retried BUS task repeats the same
// writes and the server applies each once. Values are bytes; encoding them
// is the caller's choice.
type Cache struct {
	CacheBase // the Project's Cachebase
}

// CacheBase is one Cachebase, bound to the request.
type CacheBase struct {
	m     *Context
	name  string
	named bool // false: the Project's
}

// Base returns a Cachebase by key: the Project's without one. "default" is
// the Tenant's built-in Cachebase, which needs no setup.
func (c Cache) Base(name ...string) CacheBase {
	if len(name) == 0 {
		return CacheBase{m: c.m}
	}
	return CacheBase{m: c.m, name: name[0], named: true}
}

// Get reads a key. Options: client.Consistency, client.NoMemoryCache.
func (b CacheBase) Get(key string, opts ...client.Option) (*client.CacheEntry, error) {
	k, ctx, err := b.open()
	if err != nil {
		return nil, err
	}
	return k.Get(ctx, key, opts...)
}

// Put stores value. Options: client.TTL, client.ExpiresAt, client.IfAbsent,
// client.IfVersion, client.WithRequestID.
func (b CacheBase) Put(key string, value []byte, opts ...client.Option) (client.WriteResult, error) {
	k, ctx, err := b.open()
	if err != nil {
		return client.WriteResult{}, err
	}
	return k.Put(ctx, key, value, b.writeOpts(opts)...)
}

// Delete removes a key. Options: client.IfVersion, client.WithRequestID.
func (b CacheBase) Delete(key string, opts ...client.Option) (client.WriteResult, error) {
	k, ctx, err := b.open()
	if err != nil {
		return client.WriteResult{}, err
	}
	return k.Delete(ctx, key, b.writeOpts(opts)...)
}

// ExpireAt sets an absolute expiry; the zero time removes it.
func (b CacheBase) ExpireAt(key string, at time.Time, opts ...client.Option) (client.WriteResult, error) {
	k, ctx, err := b.open()
	if err != nil {
		return client.WriteResult{}, err
	}
	return k.ExpireAt(ctx, key, at, b.writeOpts(opts)...)
}

// Expire sets the expiry to ttl from now; ttl <= 0 removes it.
func (b CacheBase) Expire(key string, ttl time.Duration, opts ...client.Option) (client.WriteResult, error) {
	k, ctx, err := b.open()
	if err != nil {
		return client.WriteResult{}, err
	}
	return k.Expire(ctx, key, ttl, b.writeOpts(opts)...)
}

// TTL returns the remaining lifetime, -1 for no expiry.
func (b CacheBase) TTL(key string, opts ...client.Option) (time.Duration, error) {
	k, ctx, err := b.open()
	if err != nil {
		return 0, err
	}
	return k.TTL(ctx, key, opts...)
}

// Increment adds delta to a counter; a missing key starts from zero.
func (b CacheBase) Increment(key string, delta int64, opts ...client.Option) (client.CounterResult, error) {
	k, ctx, err := b.open()
	if err != nil {
		return client.CounterResult{}, err
	}
	return k.Increment(ctx, key, delta, b.writeOpts(opts)...)
}

// GetMany reads several keys; each item carries its own error.
func (b CacheBase) GetMany(keys []string, opts ...client.Option) ([]client.CacheItem, error) {
	k, ctx, err := b.open()
	if err != nil {
		return nil, err
	}
	return k.GetMany(ctx, keys, opts...)
}

// PutMany writes several keys. It is not a transaction. An item without a
// RequestID gets one derived from the request.
func (b CacheBase) PutMany(items []client.CachePut) ([]client.CacheWrite, error) {
	k, ctx, err := b.open()
	if err != nil {
		return nil, err
	}
	items = append([]client.CachePut(nil), items...)
	for i := range items {
		if items[i].RequestID == "" {
			items[i].RequestID = b.writeID()
		}
	}
	return k.PutMany(ctx, items)
}

// DeleteMany removes several keys. An item without a RequestID gets one
// derived from the request.
func (b CacheBase) DeleteMany(items []client.CacheDelete) ([]client.CacheWrite, error) {
	k, ctx, err := b.open()
	if err != nil {
		return nil, err
	}
	items = append([]client.CacheDelete(nil), items...)
	for i := range items {
		if items[i].RequestID == "" {
			items[i].RequestID = b.writeID()
		}
	}
	return k.DeleteMany(ctx, items)
}

// List reads one page of keys.
func (b CacheBase) List(o client.ListOptions) (client.CacheKeyPage, error) {
	k, ctx, err := b.open()
	if err != nil {
		return client.CacheKeyPage{}, err
	}
	return k.List(ctx, o)
}

// Info describes the Cachebase.
func (b CacheBase) Info() (client.CachebaseInfo, error) {
	k, ctx, err := b.open()
	if err != nil {
		return client.CachebaseInfo{}, err
	}
	return k.Info(ctx)
}

// Clear removes every key, keeping the Cachebase. version is from Info.
func (b CacheBase) Clear(version string, opts ...client.Option) (client.CachebaseResult, error) {
	k, ctx, err := b.open()
	if err != nil {
		return client.CachebaseResult{}, err
	}
	return k.Clear(ctx, version, b.writeOpts(opts)...)
}

// open returns the client handle and the context the call runs under.
func (b CacheBase) open() (*client.Cache, context.Context, error) {
	ctx := b.m.std()
	conn, res := proc().connect(ctx)
	if res.Fail() {
		return nil, ctx, res
	}
	return conn.client.Cachebase(b.baseName()), ctx, nil
}

// baseName is the Cachebase key: the Project's unless one was named.
func (b CacheBase) baseName() string {
	if b.named {
		return b.name
	}
	return proc().Identity().Project
}

// writeOpts puts the request's write ID first, so a caller's WithRequestID
// still wins.
func (b CacheBase) writeOpts(opts []client.Option) []client.Option {
	return append([]client.Option{client.WithRequestID(b.writeID())}, opts...)
}

func (b CacheBase) writeID() string { return writeIDFor(b.m) }
