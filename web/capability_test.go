package web

import "github.com/dubi-project/dubi-go"

// ctx.Cache and ctx.Log must not be shadowed by a Web Context field or method.
var _ = func(ctx *Context) (dubi.Cache, dubi.Log) { return ctx.Cache, ctx.Log }
