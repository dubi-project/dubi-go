package dubi

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	. "github.com/dubi-project/dubi-go/base"
	"github.com/dubi-project/dubi-go/client"
	"github.com/dubi-project/dubi-go/internal/config"
)

// connection is the process's verified link to DUBI. The Tenant comes from the
// Token through /v1/me; it is never configured.
type connection struct {
	client *client.Client
	tenant string

	mu         sync.Mutex
	cachebases map[string]string // Cachebase key -> ID
}

type connectionState struct {
	mu   sync.Mutex
	conn *connection
	// ready mirrors conn for hot paths that must not wait for a connection.
	ready atomic.Pointer[connection]
}

// Connect sets the process connection explicitly and verifies it. It is the
// in-code equivalent of DUBI_ENDPOINT and DUBI_TOKEN.
func Connect(endpoint, token string) error {
	rt := proc()
	rt.mu.Lock()
	rt.bootstrap.Endpoints = config.SplitList([]string{endpoint})
	rt.bootstrap.Token = strings.TrimSpace(token)
	rt.mu.Unlock()
	rt.resetConnection()
	if _, res := rt.connect(context.Background()); res.Fail() {
		return res
	}
	return nil
}

// Connected reports whether the process has a Token to use; the endpoint
// defaults to DefaultEndpoint.
func Connected() bool { return proc().Connected() }

func (rt *process) Connected() bool {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.bootstrap.Token != ""
}

// connect returns the verified connection, creating it on first use. A failed
// attempt is not cached, so the next call tries again.
func (rt *process) connect(ctx context.Context) (*connection, Res) {
	rt.link.mu.Lock()
	defer rt.link.mu.Unlock()
	if rt.link.conn != nil {
		return rt.link.conn, OK
	}
	rt.mu.Lock()
	b := rt.bootstrap
	rt.mu.Unlock()
	if b.Token == "" {
		if len(b.Endpoints) == 0 {
			return nil, resNotConnected
		}
		return nil, resConnectInvalid
	}
	if b.caErr != nil {
		return nil, resConnectInvalid.With(b.caErr.Error())
	}
	c, err := client.New(client.Options{Endpoints: b.endpoints(), Token: b.Token, CA: b.CA})
	if err != nil {
		return nil, resConnectInvalid.With(err.Error())
	}
	var me struct {
		TenantID string `json:"tenant_id"`
	}
	if err := c.Do(ctx, client.Request{Method: "GET", Path: "/v1/me"}, &me); err != nil {
		return nil, dubiResult(err)
	}
	if me.TenantID == "" {
		return nil, dubiResult(errors.New("identity response has no tenant"))
	}
	conn := &connection{client: c, tenant: me.TenantID, cachebases: map[string]string{}}
	rt.link.conn = conn
	rt.link.ready.Store(conn)
	rt.mu.Lock()
	rt.identity.Tenant = me.TenantID
	rt.mu.Unlock()
	return conn, OK
}

func (rt *process) resetConnection() {
	rt.link.mu.Lock()
	rt.link.conn = nil
	rt.link.ready.Store(nil)
	rt.link.mu.Unlock()
}

// NextID returns a cluster Snowflake ID, unique across the DUBI cluster. Use
// it for business identifiers instead of random ones. IDs are leased in
// blocks, so a call rarely goes to the network. It fails when the process is
// not connected to DUBI.
func NextID(ctx context.Context) (int64, error) {
	conn, res := proc().connect(ctx)
	if res.Fail() {
		return 0, res
	}
	id, err := conn.client.NextID(ctx)
	if err != nil {
		return 0, dubiResult(err)
	}
	return id, nil
}

// NextID16 returns NextID as 16 lowercase hex digits, the form DUBI uses for IDs.
func NextID16(ctx context.Context) (string, error) {
	id, err := NextID(ctx)
	if err != nil {
		return "", err
	}
	return client.FormatID(id), nil
}

// NextID36 returns NextID in lowercase base 36, for callers that want the
// shorter form. DUBI's own IDs use NextID16.
func NextID36(ctx context.Context) (string, error) {
	id, err := NextID(ctx)
	if err != nil {
		return "", err
	}
	return strconv.FormatInt(id, 36), nil
}

// leasedID returns a cluster ID already at hand, without waiting.
func leasedID() (string, bool) {
	if conn := proc().link.ready.Load(); conn != nil {
		if id, ok := conn.client.TryNextID(); ok {
			return client.FormatID(id), true
		}
	}
	return "", false
}
