# client — DUBI SDK for Go

A standalone client for the DUBI public API. It does not depend on the dubi
framework; any Go program can use it. Behaviour follows the language-neutral
DUBI SDK standard (`dubi-spec/docs/api/sdk.md`); this package is its reference
implementation.

```go
import "github.com/dubi-project/dubi-go/client"

c, err := client.FromEnv() // DUBI_ENDPOINT, DUBI_TOKEN, optional DUBI_CA
// or: client.New(client.Options{Endpoints: []string{"https://dubi:7714"}, Token: token})

me, err := c.Me(ctx) // verifies the connection; me.TenantID comes from the Token
```

## Config, Cache, File, Log

```go
w, err := c.Config().Put(ctx, "feature/x", []byte(`{"on":true}`), client.IfAbsent())
entry, err := c.Config().Get(ctx, "feature/x")

cache := c.Cache()                       // the Tenant's default Cachebase
cache.Put(ctx, "user:1", data, client.TTL(time.Hour))
e, err := cache.Get(ctx, "user:1")       // errors.Is(err, client.ErrNotFound) when missing
n, err := cache.Increment(ctx, "hits", 1)
sessions := c.Cachebase("sessions")      // a named Cachebase, by key

f, _ := os.Open("report.pdf")
fw, err := c.Bucket("assets").Put(ctx, "docs/report.pdf", f, client.ContentType("application/pdf"))
r, err := c.Bucket("assets").Get(ctx, "docs/report.pdf") // r.Info, io.ReadCloser

res, err := c.Logbase("").Append(ctx, []any{map[string]any{"_msg": "started", "service": "api"}})
page, err := c.Logbase("").Query(ctx, client.LogQuery{Query: `service:="api"`})
```

## Errors and safe retries

Every write has a request ID, generated unless `client.WithRequestID` sets
it. Automatic retries (429, 5xx, transport errors; at most 3 attempts, bounded
by ctx) keep the ID and the exact bytes, so the server applies the write at
most once.

```go
_, err := cache.Put(ctx, "lock", owner, client.IfAbsent())
switch {
case errors.Is(err, client.ErrVersionConflict):
	// someone else holds it: every failed write condition reports this code
case errors.Is(err, client.ErrUncertain):
	// the write may have committed: resend it, never redo it with a new ID
	_, err = client.Resend[client.WriteResult](ctx, err)
}
```

`Resend[T]` takes the result type of the original call (`WriteResult`,
`CounterResult`, `FileWrite`, `AppendResult`, `[]CacheWrite`, ...). Uploads can
be resent only when the body is `[]byte` or an `io.ReadSeeker`.

`Client.Do` sends any `/v1` request with the same authentication, retries and
error model, for routes the SDK does not wrap yet (Data, until DROW lands).

## Tests

```sh
go test ./client/
DUBI_LIVE=1 DUBI_ENDPOINT=https://127.0.0.1:7714 DUBI_TOKEN=... DUBI_CA=ca.crt go test -run TestLive ./client/
```

The live test needs a Tenant with the config, cache, file and log modules.
