# dubi-go Web

`web` 是 Dubi 的标准 HTTP 请求入口模块。它负责监听 HTTP、按域名选择 Site、匹配 Router、执行 Filter 和 Handler，并把请求参数转换成 `base.Map`。

启动成功后会通过 Go 标准 logger 输出实际监听地址和 Site 数量。
所有模块启动完成后，Runtime 输出一条 `dubi: ready` 摘要，包含模块数、选中注册数、
启动耗时及节点身份；启动失败不会输出就绪摘要。可以用 `log.SetOutput` 统一重定向日志。

## 注册路由

```go
dubi.Register("user.show", web.Router{
	Uri: "/users/{id}",
	Args: base.Vars{
		"id": {Type: "string", Required: true},
	},
	Action: func(ctx *web.Context) {
		ctx.Answer(dubi.OK, base.Map{"id": ctx.Args["id"]})
	},
})
```

Router 是 HTTP 入口逻辑。业务操作仍然通过 `ctx.Invoke` 或 `ctx.Execute` 调用 `Method`/`Service`。

## 配置

### 模板页面

```go
ctx.Data["user"] = user
ctx.View("order/detail", Map{"order": order})
```

`ctx.View` 使用内置 [View 模块](../view/README.md)，默认读取 `asset/views`，
支持布局、局部模板、多 Site、多语言、Helper 和 AssetFS。
Response Filter 修改完数据后再渲染，渲染错误进入 Error Handler。
参见 [`examples/view`](../examples/view) 中可直接运行的内嵌页面示例。

### 静态文件与内嵌资源

`static` 指定静态文件根目录，可在 `web` 配置和 `web.Site` 上设置；Site 未设置时使用 `web.static`。
配置静态文件即可启动 Web，无需额外注册 Router。

```yaml
web:
  port: 8080
  static: public
```

默认读取磁盘文件。要把资源编进程序，在业务项目中添加 `assets.go`：

```go
package main

import (
    "embed"

    dubi "github.com/dubi-project/dubi-go"
)

//go:embed public
var assets embed.FS

func init() {
    dubi.AssetFS(assets)
}
```

Web 根据 `static` 路径优先读取 AssetFS，未命中时回退到磁盘。`/` 对应根目录的
`index.html`；已匹配的路由优先于静态文件。内嵌文件支持 MIME、HEAD、Range、ETag
和条件请求，并沿用静态响应的 Filter、Handler 和 `settings.cache_control`。
`ctx.File` 继续读取磁盘文件。

`dubi.AssetFS` 是进程级资源，不受 Profile 影响。`AssetFile`、`AssetDir`、`AssetStat`
也可供业务代码直接使用；参数使用相对资源路径和 `/` 分隔符。未设置文件系统时返回错误。
使用 `fs.Sub(assets, "public")` 去掉目录前缀时，应同时把 `static` 配为 `"."`。

完整示例位于 [`examples/assets`](../examples/assets)。从该目录执行 `go run .`，
访问 `http://localhost:18781/`。也可编译后通过命令行参数指定静态路径，无需携带配置文件：

```sh
go build -o /tmp/dubi-assets ./examples/assets
/tmp/dubi-assets --config.web.port=18781 --config.web.static=public
```

### 监听

一个进程只监听一个端口，默认 `8080`，不配置也能运行：

```yaml
web:
  port: 8080
```

`host` 是监听绑定地址，默认 `0.0.0.0`。端口不必写配置文件，用命令行参数
`--web-port 9000` 或环境变量 `DUBI_WEB_PORT=9000` 指定，它们优先于配置里的
`web.port`（命令行参数优先于环境变量）。

只有加载了 Web 注册项（Site、Router、Filter、Handler）、配置了 `static`
或 `require: true` 的进程才会监听。不跑 Web 的节点用 Profile 排除这些注册项即可。

需要第二个端口（例如只在内网开放的后台）时，再起一个进程，用 Profile 只加载那部分站点，
不在一个进程里开多个监听。

域名和 HTTPS 不在框架里配置，由前面的反向代理（例如 Nginx）负责。框架接受任何请求域名，
再按域名标签选择站点。旧的 `servers`、`sites`、`domains`、`tls` 配置项会在启动时报错并说明替代方式。

### 反向代理

Nginx 默认不会把客户端请求的 Host 传给上游，必须显式传递，否则所有请求都会落到默认站点：

```nginx
location / {
    proxy_pass http://127.0.0.1:8080;
    proxy_set_header Host $host;
    proxy_set_header X-Real-IP $remote_addr;
    proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
    proxy_set_header X-Forwarded-Proto $scheme;
}
```

`X-Forwarded-For`、`X-Real-IP`、`X-Forwarded-Proto` 只在请求来自可信代理时才采用，
默认只信任本机（`127.0.0.1`、`::1`）。代理在其他机器上时配置 `options.trusted_proxies`。
`X-Forwarded-Proto: https` 会让 URL 生成使用 `https`。

### 选项

```yaml
web:
  port: 8080
  settings:
    cache_control: public, max-age=60
  cross:
    origins: ["https://app.example.com"]
  options:
    request_timeout: 10s
    read_timeout: 5s
    read_header_timeout: 2s
    write_timeout: 30s
    idle_timeout: 60s
    shutdown_timeout: 5s
    max_header_bytes: 1048576
    max_body_bytes: 10485760
    max_concurrency: 256
    compress: true
    trusted_proxies: ["127.0.0.1", "10.0.0.0/8"]
```

`cross` 的字段是 `allow`、`origins`、`methods`、`headers`、`credentials`、`maxage`（秒）；
出现其他字段时启动报错，站点的 `Cross` 同样检查。

`request_timeout` 会绑定到业务调用使用的 Context。`read_header_timeout` 限制读取请求头的最长时间，
防止慢连接长期占用连接。`max_body_bytes` 超限返回 413。`max_concurrency` 限制同时处理的请求数，
超限立即返回 503 并带 `Retry-After: 1`。

配置键只有 `options` 和 `settings`。旧写法（`option`、`setting`、`trusted_proxy`，以及直接写在 `web`
下的超时和限制）不再支持，启动时会报错。Go 字段为 `Config.Options`（`ServerOptions`）、`Config.Settings`。

## 站点

站点在代码里注册，不写在配置里：

```go
dubi.Register("www", web.Site{Default: true})
dubi.Register("admin", web.Site{Aliases: []string{"manage"}})
dubi.Register("api", web.Site{Settings: Map{"format": "json"}})
```

没有注册任何站点时，进程只有一个默认站点，任何域名都由它处理。

注册了站点后，请求按域名选择站点：从左往右找第一个等于站点名或别名的域名标签。

| 请求域名 | 站点 |
| --- | --- |
| `admin.example.com`、`admin.example.com.cn`、`x.admin.example.com` | `admin` |
| `manage.example.com` | `admin`（别名） |
| `api.admin.example.com` | `api`（最左边的匹配优先） |
| `example.com`、`other.example.com`、IP 地址 | 默认站点（`Default: true`）；没有默认站点时返回 404 |
| `admin.localhost:8080` | `admin`，本地开发不用改 hosts |

进程只加载了一个站点时，它就是默认站点，任何域名都由它处理。
站点名和别名必须是单个域名标签（不能含 `.`），不能重复；默认站点最多一个。

`Static`、`Settings`、`Cross` 可以按站点设置，覆盖 `web` 下的同名配置；
`Settings` 再与 Router 的 `Settings` 合并后提供给 `ctx.Settings`。

URL 生成以当前请求域名为准。跳到其他站点时，替换选中当前站点的那个标签，
保留其余部分和端口：从 `admin.example.com:8443` 生成 `www.example.com:8443`；
当前是默认站点（如 `example.com`）时在前面加站点名，生成 `admin.example.com`。

### 用 Profile 拆分进程

同一个程序可以按 Profile 只跑部分站点，第二个端口就是第二个进程：

```go
// public：除 admin 以外的全部；admin：只有 admin 站点和它的路由、过滤器、处理器
dubi.Register("public", dubi.Profile{Exclude: []string{"web:site:admin", "web:*:admin.*"}})
dubi.Register("admin", dubi.Profile{Include: []string{"web:site:admin", "web:*:admin.*"}})
```

也可以不在代码里定义，写在配置中心的 `/{project}/{profile}` 里（`profile.include`、
`profile.exclude`），配置优先于代码，见[主文档](../README.md#configuration-and-profiles)。

```bash
./app --profile public --web-port 8080
./app --profile admin --web-port 9000
```

## 路由归属

路由、过滤器、处理器的注册名用站点名做前缀：

```go
dubi.Register("www.index", web.Router{Uri: "/"})
dubi.Register("api.user", web.Router{Uri: "/users/{id}"})
dubi.Register("*.health", web.Router{Uri: "/health"}) // 每个站点都有
```

- `<站点>.<名字>` 属于该站点；`*.<名字>` 复制到每个站点。
- 没有注册站点时，注册名只是名字，全部属于唯一的默认站点。
- 注册了站点后，前缀不是站点名的路由属于默认站点；没有默认站点时启动报错。
  前缀不是站点名的过滤器、处理器对所有站点生效。

`Routing` 用于按 HTTP 方法覆盖同一个路由的默认配置：

```go
web.Router{
	Uri: "/users/{id}",
	Routing: web.Routing{
		"GET":  {Action: getUser},
		"POST": {Action: createUser},
	},
}
```

## 参数、Loading 和响应

- `Args` 校验并转换路径、查询、表单和 JSON Body 参数。
- Query 和 Form 支持 `user.name`、`users[0].id`、`tags[]` 这样的嵌套键。Query 和 Form 各自的数组里，没有赋值的空位
  最多约 1000 个，一个键最多 100 层，超出返回 400。
- Multipart 文件可通过 `ctx.Upload(name)` 或 `ctx.Uploads(name)` 读取。
- `Loading` 在路由 Action 前调用 Method/Service，并把结果放入 `ctx.Locals`。
- `Data` 在 `Answer` 输出前映射响应数据。
- `ctx.Answer(result, data)` 使用 Dubi 的 `Res` 生成统一 JSON 结果。
- `data` 为 nil 或空 Map 时省略该字段；未传 data 时使用 `ctx.Data`，响应过滤器仍可修改。
- `ctx.Answer(nil, Map{})` 表示成功，只返回 `code: 0` 和 `time`，省略 `text`、`data`。
  显式传入 `dubi.OK` 时保留成功状态的多语言文本。

```go
web.Router{
	Uri: "/users/{id}",
	Loading: web.Loading{
		"user": {Invoke: "user.get", Required: true},
	},
	Action: func(ctx *web.Context) {
		ctx.Answer(dubi.OK, ctx.Locals["user"].(base.Map))
	},
}
```

HTTP 状态码和 Dubi 业务结果码是两套值。`NotFound`、`Error`、`Failed`、`Unsigned`、`Unauthed`、`Denied` 会设置对应的 HTTP 状态和默认 `Res`；传入自定义 `Res` 时优先使用业务结果。

## 认证

`Router.Sign` 要求请求携带有效 Token，`Router.Auth` 要求 Token 已认证，`Router.Kind` 可进一步限制身份类型。登录路由可以只设置 `Kind`，然后在 Action 中调用 `ctx.Auth`；它会使用当前 Router 的 Kind 生成 Token，并写入 Auth Cookie。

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

Token 可以通过 `Authorization: Bearer <token>` 或默认 Cookie 发送。`ctx.Kind()`、`ctx.Authed()` 和 `ctx.Payload()` 只能读取通过验证的 Token。

## 当前请求能力

`web.Context` 内嵌 `*dubi.Context`，本身也是 `context.Context`，可以直接调用当前进程的 Dubi 能力：

```go
ctx.String("user.created")
ctx.Marshal("json", value)
ctx.Mapping(args, values)
ctx.Invoke("user.get", values)
ctx.ContentType()
ctx.Accepts("application/json")
ctx.ClientIP()
ctx.Elapsed()
ctx.CacheControl("public, max-age=60")
ctx.ETag("user-1-v2")
```

文件响应自动生成 ETag 并支持 `If-None-Match`。文本和 JSON 响应在配置开启压缩且请求声明支持 gzip 时自动压缩。Filter 的 `Response` 阶段可作为访问日志和指标的统一出口；可以通过 `ctx.Id()`、`ctx.StatusCode()` 和 `ctx.Elapsed()` 记录请求标识、响应状态和耗时。`ctx.Id()` 是当前请求的唯一 ID，并通过 `X-Request-ID` 返回给客户端。

## 原生 HTTP 与服务调用

原生 HTTP 对象放在 `ctx.HTTP` 中：

```go
value := ctx.HTTP.Request.URL.Query().Get("id")
ctx.HTTP.Response.Header().Set("X-App", "example")
user := ctx.Request("user.get", Map{"id": value})
ctx.Answer(ctx.Result(), user)
```

`ctx.HTTP.Response` 的类型是 `http.ResponseWriter`。原来的顶级
`ctx.Request`、`ctx.Writer` 字段已移除。`ctx.Request(...)` 通过 BUS 调用 Service；
`ctx.Broadcast`、`ctx.Dispatch`、`ctx.Enqueue`、`ctx.Notify` 也由 `dubi.Context` 提供。
原生 HTTP 对象只在当前请求期间有效，不应传给后台任务。
