package dubi

import (
	"context"
	"errors"
	"strings"
	"testing"

	. "github.com/dubi-project/dubi-go/base"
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
	cache := NewContext(context.Background()).Cache()
	if cache.Write("k", 1) || cache.Result().Status() != "dubi.not_connected" {
		t.Fatalf("offline write = %v", cache.Result().Status())
	}
}

func TestCacheReadWriteRoundTrip(t *testing.T) {
	f := newFakeDubi(t)
	f.connect(t)
	cache := NewContext(context.Background()).Cache()
	value := Map{"id": int64(9007199254740993), "name": "alice", "tags": []any{"a", int64(2)}, "ratio": 0.5}
	if !cache.Write("user:1", value) {
		t.Fatal(cache.Result())
	}
	got, ok := cache.Read("user:1").(Map)
	if !ok || got["id"] != int64(9007199254740993) || got["name"] != "alice" || got["ratio"] != 0.5 || got["tags"].([]any)[1] != int64(2) {
		t.Fatalf("read = %#v", cache.Read("user:1"))
	}
	if cache.Read("missing") != nil || cache.Result().Fail() || cache.Exists("missing") {
		t.Fatalf("miss must be nil and not a failure: %v", cache.Result())
	}
	if !cache.Delete("user:1") || cache.Exists("user:1") {
		t.Fatal("delete failed")
	}
	if n := cache.Increment("hits"); n != 1 {
		t.Fatalf("increment = %d", n)
	}
	if n := cache.Increment("hits", 41); n != 42 || cache.Read("hits") != int64(42) {
		t.Fatalf("increment = %d, read = %v", n, cache.Read("hits"))
	}
	if keys := cache.Keys("hi"); len(keys) != 1 || keys[0] != "hits" {
		t.Fatalf("keys = %v", keys)
	}
}

func TestCacheConditionalWrites(t *testing.T) {
	f := newFakeDubi(t)
	f.connect(t)
	cache := NewContext(context.Background()).Cache()
	if !cache.Create("lock", "a") {
		t.Fatal(cache.Result())
	}
	if cache.Create("lock", "b") || cache.Result().Status() != "dubi.version_conflict" || cache.Result().Retriable() {
		t.Fatalf("second create = %v retriable=%v", cache.Result().Status(), cache.Result().Retriable())
	}
	entry := cache.Entry("lock")
	if entry == nil || entry.Value != "a" || entry.TTL != -1 {
		t.Fatalf("entry = %#v", entry)
	}
	if !cache.Update("lock", "c", entry.Version) {
		t.Fatal(cache.Result())
	}
	if cache.Update("lock", "d", entry.Version) || cache.Result().Status() != "dubi.version_conflict" {
		t.Fatalf("stale update = %v", cache.Result().Status())
	}
}

func TestCacheOutcomeUnknownResendsSameRequest(t *testing.T) {
	f := newFakeDubi(t)
	f.connect(t)
	cache := NewContext(context.Background()).Cache()
	f.mu.Lock()
	f.failNext = 3 // every automatic attempt answers outcome_unknown
	f.mu.Unlock()
	if cache.Increment("counter", 5) != 0 {
		t.Fatal("uncertain increment reported a value")
	}
	res := cache.Result()
	if res.Status() != "dubi.outcome_unknown" || !res.Retriable() {
		t.Fatalf("result = %v retriable=%v", res.Status(), res.Retriable())
	}
	if !cache.Resend() {
		t.Fatal(cache.Result())
	}
	// The resend replays the original receipt: applied exactly once.
	if got := cache.Read("counter"); got != int64(5) {
		t.Fatalf("counter = %v", got)
	}
	f.mu.Lock()
	ids := append([]string(nil), f.requestIDs...)
	f.mu.Unlock()
	for _, id := range ids {
		if id != ids[0] {
			t.Fatalf("request IDs changed across retries: %v", ids)
		}
	}
	if cache.Resend() || cache.Result().Status() != "dubi.nothing_to_resend" {
		t.Fatal("resend after success repeated the write")
	}
}

func TestCacheWriteIDsAreDistinctAcrossBusCopies(t *testing.T) {
	f := newFakeDubi(t)
	f.connect(t)
	parent := NewContext(context.Background())
	child := copyBusContext(parent, context.Background(), false)
	parent.Cache().Write("a", 1)
	child.Cache().Write("b", 2)
	parent.Cache().Write("c", 3)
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

func TestNamedCachebase(t *testing.T) {
	f := newFakeDubi(t)
	f.connect(t)
	meta := NewContext(context.Background())
	if !meta.Cache("sessions").Write("s1", "x") {
		t.Fatal("named Cachebase write failed")
	}
	if meta.Cache().Exists("s1") {
		t.Fatal("named Cachebase leaked into default")
	}
	if meta.Cache("sessions").Read("s1") != "x" {
		t.Fatal("named Cachebase read failed")
	}
	missing := meta.Cache("nope")
	if missing.Write("k", 1) || missing.Result().Status() != "dubi.cachebase_not_found" {
		t.Fatalf("unknown Cachebase = %v", missing.Result().Status())
	}
}

// Capabilities must stay reachable from every ctx that embeds Context.
var _ = (*Context).Cache
