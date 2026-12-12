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
```

Flags `--dubi-endpoint` / `--dubi-token` and `dubi.Connect(endpoint, token)`
do the same. A configured but unusable connection stops startup instead of
running without DUBI. `DUBI_CA` (PEM file) temporarily pins a private cluster
API CA until Tokens carry its fingerprint.

## Capabilities on ctx

`dubi.Context` is the request context: request ID, trace, caller Token,
language, and every capability. Method and Service actions receive one, and
`web.Context` embeds it; outside the framework, `dubi.NewContext(parent)` starts
one. It implements `context.Context`, so ctx goes straight into any Go API, and
its deadline and cancellation reach every DUBI call.

In an action, `ctx.Input` is the raw input and `ctx.Args` the input after the
Method's `Args` definition.

```go
cache := ctx.Cache()            // the Tenant's default Cachebase
cache.Write("user:1", Map{"name": "alice"}, time.Hour)
user := cache.Read("user:1")     // nil when missing
if !cache.Create("lock", ctx.Id()) && cache.Result().Status() == "dubi.version_conflict" {
	// someone else holds it
}
if cache.Result().Status() == "dubi.outcome_unknown" {
	cache.Resend() // same request ID: takes effect at most once
}
```

DUBI error codes are statuses named `dubi.<code>`. `dubi.outcome_unknown` means
a write may have committed; it is retriable only through `Resend`, never by
issuing a new write.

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
A mounted module implementing `BusHook` takes over delivery; Notify registration
and argument checks remain in the main package. See the [BUS documentation](docs/bus.md)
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
