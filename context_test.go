package dubi

import (
	"context"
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
