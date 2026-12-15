package dubi

import (
	"context"
	"testing"

	. "github.com/dubi-project/dubi-go/base"
)

func benchmarkInvoke(b *testing.B, method Method) {
	Reset()
	b.Cleanup(Reset)
	Register("bench.call", method)
	if err := Setup(context.Background()); err != nil {
		b.Fatal(err)
	}
	ctx := NewContext(context.Background())
	input := Map{"name": "Ada", "age": "36"}
	b.ReportAllocs()
	for b.Loop() {
		if data := ctx.Invoke("bench.call", input); data == nil || ctx.Result().Fail() {
			b.Fatal(ctx.Result())
		}
	}
}

func BenchmarkInvokePlain(b *testing.B) {
	benchmarkInvoke(b, Method{Action: func(ctx *Context) Map { return ctx.Args }})
}

func BenchmarkInvokeMapped(b *testing.B) {
	vars := Vars{"name": {Type: "string", Required: true}, "age": {Type: "int"}, "note": {Type: "string"}}
	benchmarkInvoke(b, Method{Args: vars, Data: vars, Action: func(ctx *Context) Map { return ctx.Args }})
}

func BenchmarkInvokeService(b *testing.B) {
	Reset()
	b.Cleanup(Reset)
	Register("bench.call", Service{Action: func(ctx *Context) Map { return ctx.Args }})
	if err := Setup(context.Background()); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		ctx := NewContext(context.Background())
		for pb.Next() {
			ctx.Invoke("bench.call", Map{"name": "Ada"})
		}
	})
}
