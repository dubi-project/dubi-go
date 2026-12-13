package dubi

import (
	"context"
	"errors"
	"strings"
	"testing"

	. "github.com/dubi-project/dubi-go/base"
	"github.com/dubi-project/dubi-go/client"
)

func TestParseBootstrapZeroConfiguration(t *testing.T) {
	env := map[string]string{"DUBI_ENDPOINT": "a:7714, b:7714", "DUBI_TOKEN": " env-token "}
	getenv := func(name string) string { return env[name] }
	noFile := func(string) ([]byte, error) { return nil, errors.New("missing") }
	b := parseBootstrap(nil, getenv, noFile)
	if len(b.Endpoints) != 2 || b.Endpoints[1] != "b:7714" || b.Token != "env-token" || b.caErr != nil {
		t.Fatalf("environment bootstrap = %+v", b)
	}
	b = parseBootstrap([]string{"--dubi-endpoint=c:7714", "--dubi-token", "cli-token"}, getenv, noFile)
	if len(b.Endpoints) != 1 || b.Endpoints[0] != "c:7714" || b.Token != "cli-token" {
		t.Fatalf("command line bootstrap = %+v", b)
	}
	env["DUBI_CA"] = "/missing/ca.pem"
	if b = parseBootstrap(nil, getenv, noFile); b.caErr == nil {
		t.Fatal("unreadable DUBI_CA was ignored")
	}
}

func TestConnectLearnsTenantFromToken(t *testing.T) {
	f := newFakeDubi(t)
	rt := f.connect(t)
	if err := rt.Run(); err != nil {
		t.Fatal(err)
	}
	if got := rt.Identity().Tenant; got != "tenant_fake" {
		t.Fatalf("tenant = %q", got)
	}
}

func TestConnectFailsFast(t *testing.T) {
	f := newFakeDubi(t)
	rt := testRuntime(WithEndpoint(f.server.URL))
	t.Cleanup(Reset)
	if err := rt.Run(); err == nil || !strings.Contains(err.Error(), "dubi.connect_invalid") && !strings.Contains(err.Error(), "连接设置无效") {
		t.Fatalf("endpoint without Token = %v", err)
	}
	rt = testRuntime(WithEndpoint(f.server.URL), WithToken("revoked"))
	rt.mu.Lock()
	rt.bootstrap.CA = f.ca
	rt.mu.Unlock()
	err := rt.Run()
	var res Res
	if !errors.As(err, &res) || res.Status() != "dubi.unauthorized" {
		t.Fatalf("revoked Token = %v", err)
	}
}

func TestCacheWithoutConnection(t *testing.T) {
	testRuntime()
	t.Cleanup(Reset)
	_, err := NewContext(context.Background()).Cache.Put("k", []byte("1"))
	var res Res
	if !errors.As(err, &res) || res.Status() != "dubi.not_connected" {
		t.Fatalf("offline write = %v", err)
	}
}

func TestCacheReadWriteRoundTrip(t *testing.T) {
	f := newFakeDubi(t)
	f.connect(t)
	cache := NewContext(context.Background()).Cache
	if _, err := cache.Put("user:1", []byte(`{"name":"alice"}`)); err != nil {
		t.Fatal(err)
	}
	entry, err := cache.Get("user:1")
	if err != nil || string(entry.Value) != `{"name":"alice"}` || entry.TTL != -1 {
		t.Fatalf("get = %+v, %v", entry, err)
	}
	if _, err := cache.Get("missing"); !errors.Is(err, client.ErrNotFound) {
		t.Fatalf("miss = %v", err)
	}
	if r, err := cache.Delete("user:1"); err != nil || !r.Deleted {
		t.Fatalf("delete = %+v, %v", r, err)
	}
	if _, err := cache.Get("user:1"); !errors.Is(err, client.ErrNotFound) {
		t.Fatalf("deleted key = %v", err)
	}
	if n, err := cache.Increment("hits", 1); err != nil || n.Value != 1 {
		t.Fatalf("increment = %+v, %v", n, err)
	}
	if n, err := cache.Increment("hits", 41); err != nil || n.Value != 42 {
		t.Fatalf("increment = %+v, %v", n, err)
	}
	page, err := cache.List(client.ListOptions{Prefix: "hi"})
	if err != nil || len(page.Items) != 1 || page.Items[0].Key != "hits" {
		t.Fatalf("list = %+v, %v", page, err)
	}
}

func TestCacheConditionalWrites(t *testing.T) {
	f := newFakeDubi(t)
	f.connect(t)
	cache := NewContext(context.Background()).Cache
	if _, err := cache.Put("lock", []byte("a"), client.IfAbsent()); err != nil {
		t.Fatal(err)
	}
	if _, err := cache.Put("lock", []byte("b"), client.IfAbsent()); !errors.Is(err, client.ErrVersionConflict) {
		t.Fatalf("second create = %v", err)
	}
	entry, err := cache.Get("lock")
	if err != nil || string(entry.Value) != "a" {
		t.Fatalf("entry = %+v, %v", entry, err)
	}
	if _, err := cache.Put("lock", []byte("c"), client.IfVersion(entry.Version)); err != nil {
		t.Fatal(err)
	}
	if _, err := cache.Put("lock", []byte("d"), client.IfVersion(entry.Version)); !errors.Is(err, client.ErrVersionConflict) {
		t.Fatalf("stale update = %v", err)
	}
}

func TestCacheOutcomeUnknownResendsSameRequest(t *testing.T) {
	f := newFakeDubi(t)
	f.connect(t)
	ctx := NewContext(context.Background())
	f.mu.Lock()
	f.failNext = 3 // every automatic attempt answers outcome_unknown
	f.mu.Unlock()
	_, err := ctx.Cache.Increment("counter", 5)
	if !errors.Is(err, client.ErrUncertain) {
		t.Fatalf("uncertain increment = %v", err)
	}
	// The resend replays the original receipt: applied exactly once.
	n, err := client.Resend[client.CounterResult](ctx, err)
	if err != nil || n.Value != 5 {
		t.Fatalf("resend = %+v, %v", n, err)
	}
	f.mu.Lock()
	ids := append([]string(nil), f.requestIDs...)
	f.mu.Unlock()
	for _, id := range ids {
		if id != ids[0] || !strings.HasPrefix(id, ctx.Id()) {
			t.Fatalf("request IDs changed across retries or lost the request ID: %v", ids)
		}
	}
}

func TestCacheWriteIDsAreDistinctAcrossBusCopies(t *testing.T) {
	f := newFakeDubi(t)
	f.connect(t)
	parent := NewContext(context.Background())
	child := copyBusContext(parent, context.Background(), false)
	_, _ = parent.Cache.Put("a", []byte("1"))
	_, _ = child.Cache.Put("b", []byte("2"))
	_, _ = parent.Cache.Put("c", []byte("3"))
	f.mu.Lock()
	ids := append([]string(nil), f.requestIDs...)
	f.mu.Unlock()
	if len(ids) != 3 || ids[0] == ids[1] || ids[1] == ids[2] || ids[0] == ids[2] {
		t.Fatalf("write IDs collided: %v", ids)
	}
	for _, id := range ids {
		if !strings.HasPrefix(id, parent.Id()) {
			t.Fatalf("write ID %q lost its request ID %q", id, parent.Id())
		}
	}
}

func TestCacheCallerRequestIDWins(t *testing.T) {
	f := newFakeDubi(t)
	f.connect(t)
	if _, err := NewContext(context.Background()).Cache.Put("k", []byte("v"), client.WithRequestID("mine-1")); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.requestIDs) != 1 || f.requestIDs[0] != "mine-1" {
		t.Fatalf("request IDs = %v", f.requestIDs)
	}
}

func TestNamedCachebase(t *testing.T) {
	f := newFakeDubi(t)
	f.connect(t)
	ctx := NewContext(context.Background())
	sessions := ctx.Cache.Base("sessions")
	if _, err := sessions.Put("s1", []byte("x")); err != nil {
		t.Fatalf("named Cachebase write = %v", err)
	}
	if _, err := ctx.Cache.Get("s1"); !errors.Is(err, client.ErrNotFound) {
		t.Fatalf("named Cachebase leaked into default: %v", err)
	}
	if entry, err := sessions.Get("s1"); err != nil || string(entry.Value) != "x" {
		t.Fatalf("named Cachebase read = %+v, %v", entry, err)
	}
	var failure *client.Error
	if _, err := ctx.Cache.Base("nope").Put("k", []byte("1")); !errors.As(err, &failure) || failure.Code != "cachebase_not_found" {
		t.Fatalf("unknown Cachebase = %v", err)
	}
}
