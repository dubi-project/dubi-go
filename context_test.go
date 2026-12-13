package dubi

import (
	"context"
	"errors"
	"testing"
	"time"

	. "github.com/dubi-project/dubi-go/base"
)

var _ context.Context = (*Context)(nil)

type contextKey struct{}

func TestContextIsAGoContext(t *testing.T) {
	Reset()
	t.Cleanup(Reset)
	parent, cancel := context.WithCancel(context.WithValue(context.Background(), contextKey{}, "v"))
	ctx := NewContext(parent)
	if ctx.Value(contextKey{}) != "v" || ctx.Err() != nil {
		t.Fatal("Context does not carry its parent")
	}
	var inner *Context
	Register("probe", Method{Action: func(call *Context) Map {
		inner = call
		return Map{"input": call.Input["x"], "args": call.Args["x"]}
	}})
	if err := Launch(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = End() })
	data := ctx.Invoke("probe", Map{"x": 1})
	if data["input"] != 1 || data["args"] != 1 || inner == ctx || inner.Id() != ctx.Id() || inner.Name != "probe" {
		t.Fatalf("call = %v, %+v", data, inner)
	}
	// A call shares the request: its outcome and cancellation are the caller's.
	inner.Result(Result(1, "probe.failed", "x"))
	if ctx.Result().OK() {
		t.Fatal("call did not share the request outcome")
	}
	cancel()
	select {
	case <-inner.Done():
	case <-time.After(time.Second):
		t.Fatal("cancellation did not reach the call")
	}
	var zero *Context
	if zero.Err() != nil || zero.Value(contextKey{}) != nil {
		t.Fatal("a nil Context must behave as context.Background")
	}
}

func TestRegisteredBasicsReachTheProcess(t *testing.T) {
	rt := testRuntime()
	Register("positive", Type{Value: func(value Any, _ Var) Any { return int64(value.(int)) }})
	Register("zh-CN", Language{Accepts: []string{"zh"}, Strings: Map{"hello_world": "你好，%s"}})
	invalid := Result(91, "test.invalid.email", "无效电子邮箱: %s")
	if err := rt.Setup(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer rt.Close(context.Background())
	if result, res := rt.Mapping(Vars{"score": {Type: "positive"}}, Map{"score": 3}); res != nil || result["score"] != int64(3) {
		t.Fatalf("registered type = %#v, %v", result, res)
	}
	if _, res := Mapping(Vars{"name": {Required: true}}, nil); res == nil || res.Code() != 400 || res.Status() != "missing argument: name" {
		t.Fatalf("mapping failure = %#v", res)
	}
	if got := invalid.With("email").Error(); got != "无效电子邮箱: email" || rt.StatusCode("test.invalid.email") != 91 {
		t.Fatalf("result text = %q", got)
	}
	meta := NewContext(context.Background())
	meta.Language(rt.DetectLanguage("zh-CN"))
	if got := meta.String("hello.world", "Dubi"); got != "你好，Dubi" {
		t.Fatalf("meta translation = %q", got)
	}
}

func TestRuntimeCodecUsesProcessRegistry(t *testing.T) {
	rt := testRuntime()
	Register("label", Codec{
		Encode: func(value Any) (Any, error) { return []byte("first:" + value.(string)), nil },
	})
	if err := rt.Setup(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer rt.Close(context.Background())
	value, err := NewContext(context.Background()).Marshal("label", "value")
	if err != nil || string(value) != "first:value" {
		t.Fatalf("process codec = %q, %v", value, err)
	}
}

func TestAuthMetaUsesProcessAndTracksIdentity(t *testing.T) {
	rt := testRuntime()
	if err := rt.Setup(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer rt.Close(context.Background())

	meta := NewContext(context.Background())
	raw := meta.Auth(Map{"id": "u-2"})
	if raw == "" || !meta.Signed() || !meta.Authed() || meta.Kind() != "" {
		t.Fatalf("meta auth state: token=%q signed=%v authed=%v kind=%q", raw, meta.Signed(), meta.Authed(), meta.Kind())
	}
	if got := meta.Payload()["id"]; got != "u-2" {
		t.Fatalf("payload id = %#v", got)
	}
	if err := meta.RevokeCurrentToken(); err != nil {
		t.Fatal(err)
	}
	if _, err := meta.VerifyToken(raw); !errors.Is(err, ErrTokenRevoked) {
		t.Fatalf("verify revoked token = %v", err)
	}
}
