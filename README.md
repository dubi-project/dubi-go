# dubi-go

The Go SDK and development framework for DUBI applications.

> Branch `next` reimplements dubi-go per ADR-0020 in the DUBI server repository
> (`docs/adr/0020-dubi-dev.md`): DUBI only, zero configuration, every platform
> capability on ctx. `main` stays as is for existing users.

## SDK

[`client`](client/README.md) is the standalone DUBI SDK for Go: Config, Cache,
File and Log over the public API, usable without the framework. It follows the
language-neutral DUBI SDK standard (`dubi-spec/docs/api/sdk.md`). The framework
below builds on it.

## Zero configuration

An endpoint and a Token are all a process needs. The Tenant is the one bound to
the Token; resources and settings come from DUBI.

```bash
DUBI_ENDPOINT=https://dubi.example.com:7714 DUBI_TOKEN=... ./app
DUBI_TOKEN=... ./app    # a development node on this machine: http://127.0.0.1:7714
```

Without an endpoint the process connects to `dubi.DefaultEndpoint`, the API
Gateway of `dubi dev` on this machine. Flags `--dubi-endpoint` /
`--dubi-token` and `dubi.Connect(endpoint, token)` do the same. A configured but unusable connection stops startup instead of
running without DUBI. `DUBI_CA` (PEM file) temporarily pins a private cluster
API CA until Tokens carry its fingerprint.

Everything else is optional:

| | Set by | Default | Used for |
|---|---|---|---|
| Project | `--project`, `DUBI_PROJECT`, `dubi.project` | `default` | the default Logbase and Cachebase, the default BUS group |
| Profile | `--profile`, `DUBI_PROFILE`, else `dubi.Run("web")` | all | which registrations load |
| Node | `--node`, `DUBI_NODE` | Profile + random suffix, e.g. `web-k3x9q2` (`node-…` without a Profile) | telling processes apart in log records and traces |

The Project `default` uses the Tenant's built-in default Cachebase.

### Configuration and Profiles

A connected process reads its settings from DUBI Config at startup: the key
`/{project}`, overlaid by `/{project}/{profile}`. Objects merge, lists and
other values are replaced, and neither key has to exist.

```yaml
# /orders: every process of the Project
auth:
  secret: replace-with-a-stable-secret
log:
  level: info
```

```yaml
# /orders/web: processes started with --profile web
profile:
  include: ["web:*"]
  exclude: ["web:*:admin.*"]
web:
  port: 9000
```

Flags and environment variables win over DUBI Config, which wins over a local
configuration file. Changes apply at the next start.

Without a Profile a process loads every registration. With one, `profile` above
selects them by `include` and `exclude`; without that section, the Profile
registered in code under the name does (`dubi.Register("web", dubi.Profile{...})`).
A Profile with a Config key but neither of the two loads everything, and a name
found nowhere stops startup. A `profile` section in `/{project}` alone does not
define a Profile.

## Capabilities on ctx

`dubi.Context` is the request context: request ID, trace, caller Token,
language, and every capability. Method and Service actions receive one, and
`web.Context` embeds it; outside the framework, `dubi.NewContext(parent)` starts
one. It implements `context.Context`, so ctx goes straight into any Go API, and
its deadline and cancellation reach every DUBI call.

In an action, `ctx.Input` is the raw input and `ctx.Args` the input after the
Method's `Args` definition.

Capabilities are grouped by module: `ctx.Cache`, `ctx.Log`. A module's
methods work on the Project's base; `Base(name)` picks another. The methods
are the `client` SDK's, without the context argument: each call runs under
the request, and a write gets a request ID derived from it, so a retried BUS
task repeats the same writes and the server applies each once.

```go
_, err := ctx.Cache.Put("user:1", data, client.TTL(time.Hour)) // the Project's Cachebase
entry, err := ctx.Cache.Get("user:1")      // errors.Is(err, client.ErrNotFound) when missing
_, err = ctx.Cache.Base("sessions").Put("lock", owner, client.IfAbsent())
if errors.Is(err, client.ErrVersionConflict) {
	// someone else holds it
}
r, err := ctx.Cache.Increment("pv", 1)
if errors.Is(err, client.ErrUncertain) {
	r, err = client.Resend[client.CounterResult](ctx, err) // same request ID: applied at most once
}
```

Values are bytes; encoding them is the caller's choice. `client.ErrUncertain`
means a write may have committed: resolve it with `client.Resend`, never by
issuing a new write.

## Logging

```go
ctx.Log.Info("order paid", "order", id, "amount", 99)
ctx.Log.Warn("payment slow", Map{"order": id, "ms": 1800})
ctx.Log.Error("payment failed", "err", err)
ctx.Log.Debug("cart", "items", n)                  // skipped unless log.level is debug
ctx.Log.Logger().With("user", uid).Info("login")   // the same output as a *slog.Logger
ctx.Log.Base("audit").Info("refund", "order", id)  // another Logbase
page, err := ctx.Log.Query(client.LogQuery{Query: "level:error"})
dubi.Info("cache warmed", "keys", n)               // a process record, outside any request
```

Arguments follow `log/slog` (key-value pairs or `slog.Attr`); a `Map` adds its
entries. Records print to the console and, once connected, go to the DUBI
Logbase in the background: a log call never waits for the network, a full
queue drops and counts records, and `End` flushes. Each record carries
`_msg`, `_time`, `level` (`debug`, `info`, `warn`, `error`), `node`, and in a
request `request_id`, `trace_id`, `span_id` and `call`.

```yaml
log:
  level: info       # debug, info, warn or error
  console: true     # also print to stderr
  logbase: orders   # default: the Project's Logbase
```

## Framework

The framework uses a dynamic registration model:

```go
dubi.Register("user.get", dubi.Service{})
dubi.Register("worker", dubi.Profile{})
```

Services keep their registration names for all four BUS calls and can also listen
to registered notifications:

```go
dubi.Register("user.created", dubi.Notification{
    Name: "User created",
    Args: Vars{"id": {Type: "string", Required: true}},
})
dubi.Register("mail.welcome", dubi.Service{
    Listen: "user.created",
    Group: "mail",
    Action: sendWelcome,
})
dubi.Register("account.initialize", dubi.Service{
    Listens: []string{"user.created"},
    Group: "account",
    Action: initializeAccount,
})
```

`Request`, `Broadcast`, `Dispatch`, and `Enqueue` address Service registration
names. `Notify("user.created", args)` validates the Notification's arguments and
creates one queued task per listener group, reusing Enqueue execution and explicit
retry rules. Retries keep the selected service name and task ID; they never resend
the notification. Listen/Listens are merged and deduplicated
and never act as aliases for the four service calls. `Subject` has been removed.

Notifications have no Action and live in a separate global catalog, outside
Registry entries and Profile selection. `dubi.Notifications()` returns detached
definitions for documentation. Definitions may be replaced even after startup;
`Reset` clears them. `Invoke` remains local-first with BUS Request fallback.

The built-in memory BUS implements all five calls on both `dubi` and `dubi.Context`.
It is not pluggable: a cross-process BUS will be built into dubi-go on DUBI.
See the [BUS documentation](docs/bus.md)
and [runnable example](examples/bus). The memory queue is not persistent.

Shared dynamic values live in [`base`](base): `base.Any`, `base.Map`,
`base.List`, and `base.Res`.

The process owns one registry and one lifecycle. Register components from
`init`, then start the selected profile with `dubi.Run`; it blocks until a
signal or `dubi.End` stops the process:

```go
func init() {
	dubi.Register("user.get", dubi.Method{Action: loadUser})
}

func main() {
	if err := dubi.Run("web"); err != nil {
		log.Fatal(err)
	}
}
```

`dubi.Setup`, `dubi.Open`, `dubi.Start`, `dubi.Stop`, and `dubi.Close` are
available when a test or embedded host needs individual lifecycle phases.

The Web entry module is documented in [`web`](web/README.md).

The built-in [`View module`](view/README.md) renders HTML templates, layouts,
and partials with `ctx.View`. It also exposes `view.Parse` for rendering outside
HTTP, with process-wide Helper registration and request-isolated template caching.

Process-wide resources use `dubi.AssetFS(fsys)`, accepting `embed.FS`,
`os.DirFS`, or any `fs.FS`. `AssetFS()` gets the current filesystem;
`AssetFile`, `AssetDir`, and `AssetStat` read its files and metadata.
Resources do not participate in Registry or Profile selection. See the
[embedded static-file example](examples/assets) and [Web documentation](web/README.md).

Authentication is built into the process runtime. `web.Router` can require a signed
and/or authenticated Token, and `Router.Kind` limits the identity type:

```go
dubi.Register("login", web.Router{
	Uri:  "/login",
	Kind: "user",
	Action: func(ctx *web.Context) {
		ctx.JSON(Map{"token": ctx.Auth(Map{"id": "u-1"})})
	},
})
dubi.Register("profile", web.Router{
	Uri:  "/profile",
	Kind: "user",
	Auth: true,
	Action: func(ctx *web.Context) {
		ctx.JSON(ctx.Payload())
	},
})
```

The local Auth module signs Tokens, checks expiry, and keeps a process-local
revocation table. A persistent `auth.secret` should be configured when Tokens
must survive process restarts:

```yaml
auth:
  secret: replace-with-a-stable-secret
  cookie: dubi_token
  ttl: 24h
```

Logs go through the standalone [DUBI SDK](client/README.md): `c.Logbase(name)`
appends records with safe retries and queries them back.
