package client

import (
	"context"
	"fmt"
	"strconv"
	"sync"
	"time"
)

// Cluster IDs are DUBI's Snowflake IDs: positive 63-bit integers, unique
// across the cluster, written as 16 lowercase hex digits where a string is needed.
// The client leases blocks of them and hands them out locally, so an ID
// normally costs no request. IDs are opaque: they increase within one lease
// but are not timestamps and carry no order across processes.

const idsPath = "/v1/ids"

const (
	idWorkerBits   = 11
	idSequenceBits = 10
	idMaxTick      = 1<<(42+idSequenceBits) - 1
	idMaxLease     = 2048
	idFirstLease   = 256
)

// NextID returns a cluster Snowflake ID. It waits for a lease only when the
// local block is used up.
func (c *Client) NextID(ctx context.Context) (int64, error) {
	return c.ids.next(ctx, c)
}

// NextID16 returns a cluster Snowflake ID as 16 lowercase hex digits, zero
// padded: the form DUBI uses for IDs in its API.
func (c *Client) NextID16(ctx context.Context) (string, error) {
	id, err := c.NextID(ctx)
	if err != nil {
		return "", err
	}
	return FormatID(id), nil
}

// FormatID writes a Snowflake ID the way DUBI does: 16 lowercase hex digits.
func FormatID(id int64) string { return fmt.Sprintf("%016x", uint64(id)) }

// NextID36 returns a cluster Snowflake ID in lowercase base 36, for callers
// that want the shorter form. DUBI's own IDs use NextID16.
func (c *Client) NextID36(ctx context.Context) (string, error) {
	id, err := c.NextID(ctx)
	if err != nil {
		return "", err
	}
	return strconv.FormatInt(id, 36), nil
}

// TryNextID returns a cluster ID already leased, without waiting. It reports
// false when none is at hand; a lease then starts in the background. Use it
// on paths that must not block, with a fallback of their own.
func (c *Client) TryNextID() (int64, bool) {
	return c.ids.tryNext(c)
}

// requestID returns a write request ID: a cluster ID when one is at hand,
// otherwise a random one. It never waits.
func (c *Client) requestID() string {
	if !c.randomIDs {
		if id, ok := c.TryNextID(); ok {
			return FormatID(id)
		}
	}
	return NewRequestID()
}

// idBlock is an interval of a Node's logical Snowflake sequence. The worker
// bits sit between time and sequence, so the IDs are not consecutive integers.
type idBlock struct {
	first      int64
	count, pos uint32
}

func (b idBlock) left() uint32 { return b.count - b.pos }

func (b idBlock) value(index uint32) int64 {
	n := uint64(b.first)
	tick := n>>(idWorkerBits+idSequenceBits)<<idSequenceBits | n&(1<<idSequenceBits-1)
	tick += uint64(index)
	worker := n >> idSequenceBits & (1<<idWorkerBits - 1)
	return int64(tick>>idSequenceBits<<(idWorkerBits+idSequenceBits) | worker<<idSequenceBits | tick&(1<<idSequenceBits-1))
}

func (b idBlock) valid() bool {
	if b.first <= 0 || b.count == 0 || b.count > idMaxLease {
		return false
	}
	n := uint64(b.first)
	tick := n>>(idWorkerBits+idSequenceBits)<<idSequenceBits | n&(1<<idSequenceBits-1)
	return tick <= idMaxTick-uint64(b.count-1) && n>>idSequenceBits&(1<<idWorkerBits-1) != 0
}

// idPool holds the current block and one prefetched spare. One lease runs at
// a time; it starts when the current block is half used, so a steady caller
// never waits.
type idPool struct {
	mu      sync.Mutex
	cur     idBlock
	spare   idBlock
	size    uint32
	leasing chan struct{} // closed when the running lease ends; nil when idle
	err     error         // the last lease failure, until a lease succeeds
	retryAt time.Time     // background leases pause after a failure
	last    time.Time     // when the previous lease started
}

func (p *idPool) next(ctx context.Context, c *Client) (int64, error) {
	for {
		p.mu.Lock()
		if id, ok := p.take(c, false); ok {
			p.mu.Unlock()
			return id, nil
		}
		wait := p.lease(c)
		p.mu.Unlock()
		select {
		case <-wait:
		case <-ctx.Done():
			return 0, ctx.Err()
		}
		p.mu.Lock()
		err := p.err
		empty := p.cur.left() == 0 && p.spare.left() == 0
		p.mu.Unlock()
		if empty && err != nil {
			return 0, err
		}
	}
}

func (p *idPool) tryNext(c *Client) (int64, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.take(c, true)
}

// take hands out the next ID and keeps a spare coming. background leases are
// paused for a moment after a failure so an unreachable cluster is not asked
// on every call. Called with p.mu held.
func (p *idPool) take(c *Client, background bool) (int64, bool) {
	if p.cur.left() == 0 && p.spare.left() > 0 {
		p.cur, p.spare = p.spare, idBlock{}
	}
	ready := p.cur.left() > 0
	var id int64
	if ready {
		id = p.cur.value(p.cur.pos)
		p.cur.pos++
	}
	if p.spare.left() == 0 && p.cur.left() <= p.cur.count/2 && p.leasing == nil && (!background || time.Now().After(p.retryAt)) {
		p.lease(c)
	}
	return id, ready
}

// lease starts a lease unless one is running, and returns its completion
// channel. Called with p.mu held.
func (p *idPool) lease(c *Client) <-chan struct{} {
	if p.leasing != nil {
		return p.leasing
	}
	if p.size == 0 {
		p.size = idFirstLease
	} else if time.Since(p.last) < time.Second {
		p.size = min(p.size*2, idMaxLease) // IDs go fast: lease more at once
	}
	p.last = time.Now()
	done := make(chan struct{})
	p.leasing = done
	size := p.size
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		block, err := c.leaseIDs(ctx, size)
		cancel()
		p.mu.Lock()
		defer p.mu.Unlock()
		p.leasing = nil
		p.err = err
		if err != nil {
			p.retryAt = time.Now().Add(time.Second)
		} else if p.cur.left() == 0 {
			p.cur = block
		} else {
			p.spare = block
		}
		close(done)
	}()
	return done
}

// leaseIDs books count IDs. A lost answer only wastes its block, so the call
// retries like a read.
func (c *Client) leaseIDs(ctx context.Context, count uint32) (idBlock, error) {
	var out struct {
		First string `json:"first"`
		Count uint32 `json:"count"`
	}
	body := struct {
		Count uint32 `json:"count"`
	}{count}
	if err := c.Do(ctx, Request{Method: "POST", Path: idsPath, Body: body}, &out); err != nil {
		return idBlock{}, err
	}
	first, err := strconv.ParseUint(out.First, 16, 63)
	block := idBlock{first: int64(first), count: out.Count}
	if err != nil || len(out.First) != 16 || out.Count != count || !block.valid() {
		return idBlock{}, &Error{Code: CodeUnavailable, Message: "malformed ID lease"}
	}
	return block, nil
}
