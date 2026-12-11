package web

// ctx.Cache must not be shadowed by a Web Context field or method.
var _ = (*Context).Cache
