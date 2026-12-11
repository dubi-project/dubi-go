package dubi

import (
	"context"
	"errors"
	"strings"
	"sync"

	. "github.com/dubi-project/dubi-go/base"
	"github.com/dubi-project/dubi-go/internal/client"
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
}

// Connect sets the process connection explicitly and verifies it. It is the
// in-code equivalent of DUBI_ENDPOINT and DUBI_TOKEN.
func Connect(endpoint, token string) error {
	rt := DefaultRuntime()
	rt.mu.Lock()
	rt.bootstrap.Endpoints = cleanEndpoints([]string{endpoint})
	rt.bootstrap.Token = strings.TrimSpace(token)
	rt.mu.Unlock()
	rt.link.mu.Lock()
	rt.link.conn = nil
	rt.link.mu.Unlock()
	if _, res := rt.connect(context.Background()); res.Fail() {
		return res
	}
	return nil
}

// Connected reports whether this process has an endpoint and Token to use.
func (rt *Runtime) Connected() bool {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return len(rt.bootstrap.Endpoints) > 0 && rt.bootstrap.Token != ""
}

// connect returns the verified connection, creating it on first use. A failed
// attempt is not cached, so the next call tries again.
func (rt *Runtime) connect(ctx context.Context) (*connection, Res) {
	rt.link.mu.Lock()
	defer rt.link.mu.Unlock()
	if rt.link.conn != nil {
		return rt.link.conn, OK
	}
	rt.mu.Lock()
	b := rt.bootstrap
	rt.mu.Unlock()
	if len(b.Endpoints) == 0 && b.Token == "" {
		return nil, resNotConnected
	}
	if len(b.Endpoints) == 0 || b.Token == "" {
		return nil, resConnectInvalid
	}
	if b.caErr != nil {
		return nil, resConnectInvalid.With(b.caErr.Error())
	}
	c, err := client.New(client.Options{Endpoints: b.Endpoints, Token: b.Token, CA: b.CA})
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
	rt.mu.Lock()
	rt.identity.Tenant = me.TenantID
	rt.mu.Unlock()
	return conn, OK
}

func (rt *Runtime) resetConnection() {
	rt.link.mu.Lock()
	rt.link.conn = nil
	rt.link.mu.Unlock()
}
