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

## Cluster IDs

Use the cluster's Snowflake IDs for business identifiers instead of random
ones. The client leases them in blocks (`POST /v1/ids`) and hands them out
locally, so an ID rarely costs a request.

```go
id, err := c.NextID(ctx)      // int64, unique across the cluster
s, err := c.NextID36(ctx)     // "vi9b5yo8irk", the form DUBI APIs use
n, ok := c.TryNextID()        // never waits; false when no block is at hand
```

Write request IDs come from the same leases when one is at hand, and fall
back to random IDs otherwise; a write never waits for a lease.

## Log

`c.Logbase(name)` covers the whole Log API: append, query, analysis,
background jobs, maintenance and alerts.

```go
lb := c.Logbase("")                                  // "default", created on first append
res, err := lb.Append(ctx, records, client.Gzip())   // ≤1024 records, ≤1 MiB

// Many small records: a background Writer batches them.
w, _ := lb.NewWriter(client.WriterOptions{})
receipt, err := w.Submit(ctx, event)                 // ErrBackpressure when the queue is full
item, err := receipt.Wait(ctx)                       // durable once committed
defer w.Close(ctx)                                   // flushes

// Every page of a query, from one snapshot.
pages := lb.QueryPages(client.LogQuery{Query: `level:="error"`, Start: time.Now().Add(-time.Hour)})
defer pages.Close(ctx)                               // releases an unfinished cursor
for pages.Next(ctx) {
	for _, r := range pages.Page().Records { ... }
}
err = pages.Err()

err = lb.ValidateQuery(ctx, q)                       // *Error.Suggestions may propose a fix
agg, err := lb.Aggregate(ctx, client.LogAggregate{LogQuery: q, GroupBy: []string{"service"},
	Metrics: []client.LogMetric{{Op: "count", As: "n"}}, Interval: time.Minute})
job, err := lb.CreateExport(ctx, q, client.LogJobOptions{})  // then Job, ExportPart
_, err = lb.SetRetention(ctx, 7*24*time.Hour)
_, err = lb.PutAlertRule(ctx, client.LogAlertRule{Name: "errors", Query: `level:="error"`,
	Enabled: true, Window: 5 * time.Minute, Every: time.Minute, Threshold: 10})
```

Reads that advance a cursor (Query, Export, Tail, Aggregate, Backlog, field
discovery) are sent once and never retried automatically; every other read
retries like any idempotent call. Log mutations carry a request ID and can be
resent like any write.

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
