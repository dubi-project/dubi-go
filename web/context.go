package web

import (
	"fmt"
	"io"
	"maps"
	"mime/multipart"
	"net"
	stdhttp "net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	dubi "github.com/dubi-project/dubi-go"
	. "github.com/dubi-project/dubi-go/base"
)

var (
	resultNotFound = dubi.Result(1, "notfound", stdhttp.StatusText(stdhttp.StatusNotFound))
	resultError    = dubi.Result(1, "error", stdhttp.StatusText(stdhttp.StatusInternalServerError))
	resultFailed   = dubi.Result(1, "failed", stdhttp.StatusText(stdhttp.StatusBadRequest))
	resultUnsigned = dubi.Result(1, "unsigned", "Signature Required")
	resultUnauthed = dubi.Result(1, "unauthed", "Authentication Required")
	resultDenied   = dubi.Result(1, "denied", stdhttp.StatusText(stdhttp.StatusForbidden))
)

var contextPool = sync.Pool{
	New: func() any { return &Context{} },
}

// HTTP exposes the native HTTP request and response writer without shadowing
// Context.Request, the BUS service call.
type HTTP struct {
	Request  *stdhttp.Request
	Response stdhttp.ResponseWriter
}

// Context is the HTTP request context. Router actions write responses through
// this object and may explicitly invoke Dubi business operations when useful.
type Context struct {
	*dubi.Context
	base      dubi.Context
	HTTP      HTTP
	StartedAt time.Time
	Name      string

	Method   string
	Host     string
	Site     string
	Ajax     bool
	Path     string
	Uri      string
	Params   Map
	Query    Map
	Form     Map
	Input    Map
	Args     Map
	Files    map[string][]*multipart.FileHeader
	RemoteIP string

	Code     int
	Body     any
	Data     Map
	Settings Map
	Config   Router
	Locals   Map

	nexts       []func(*Context)
	index       int
	handling    string
	responseRan bool
	wrote       bool
	output      *responseWriter
	route       *route // the matched route
	streams     []io.Closer
	routes      *routeRegistry
	// secure is true when the client used HTTPS, directly or through a
	// trusted reverse proxy.
	secure bool
}

func (ctx *Context) Header(name string, values ...string) string {
	if len(values) > 0 {
		ctx.HTTP.Response.Header().Set(name, values[0])
		return values[0]
	}
	return ctx.HTTP.Request.Header.Get(name)
}

func (ctx *Context) setResponseHeader(name, value string) {
	if ctx == nil || ctx.HTTP.Response == nil {
		return
	}
	ctx.HTTP.Response.Header()[name] = []string{value}
}

// ContentType returns the media type without parameters.
func (ctx *Context) ContentType() string {
	if ctx == nil || ctx.HTTP.Request == nil {
		return ""
	}
	return mediaType(ctx.HTTP.Request)
}

// Accepts reports whether the request accepts one of the supplied media types.
// A wildcard in either side is treated as a match.
func (ctx *Context) Accepts(types ...string) bool {
	if ctx == nil || ctx.HTTP.Request == nil {
		return false
	}
	accept := ctx.HTTP.Request.Header.Get("Accept")
	if strings.TrimSpace(accept) == "" || len(types) == 0 {
		return true
	}
	for item := range strings.SplitSeq(accept, ",") {
		item, quality := acceptItem(item)
		if quality <= 0 {
			continue
		}
		if item == "" || item == "*/*" {
			return true
		}
		family, wildcard := strings.CutSuffix(item, "*")
		wildcard = wildcard && strings.HasSuffix(family, "/")
		for _, want := range types {
			want = strings.TrimSpace(strings.ToLower(want))
			if item == want || wildcard && strings.HasPrefix(want, family) {
				return true
			}
		}
	}
	return false
}

// acceptItem splits one item of an Accept or Accept-Encoding header into its
// lower-case value and quality.
func acceptItem(item string) (value string, quality float64) {
	value, parameters, _ := strings.Cut(item, ";")
	quality = 1
	for parameter := range strings.SplitSeq(parameters, ";") {
		name, text, ok := strings.Cut(parameter, "=")
		if ok && strings.EqualFold(strings.TrimSpace(name), "q") {
			quality, _ = strconv.ParseFloat(strings.TrimSpace(text), 64)
		}
	}
	return strings.ToLower(strings.TrimSpace(value)), quality
}

// ClientIP returns the address resolved by the Web server's trusted proxy
// policy. It is empty only when the underlying request has no peer address.
func (ctx *Context) ClientIP() string { return ctx.RemoteIP }

// IP follows infrago's header precedence: the last X-Forwarded-For address,
// X-Real-IP, then the connection address. ClientIP applies the trusted proxy
// policy instead of reading forwarding headers directly.
func (ctx *Context) IP() string {
	if ctx == nil || ctx.HTTP.Request == nil {
		return ""
	}
	for _, value := range []string{
		ctx.HTTP.Request.Header.Get("X-Forwarded-For"),
		ctx.HTTP.Request.Header.Get("X-Real-IP"),
		ctx.HTTP.Request.RemoteAddr,
	} {
		addresses := strings.Split(value, ",")
		for _, address := range slices.Backward(addresses) {
			if address = strings.TrimSpace(address); address != "" {
				return requestPeerIP(address)
			}
		}
	}
	return ""
}

// Ip is an alias for IP.
func (ctx *Context) Ip() string { return ctx.IP() }

// Agent returns the request's User-Agent header.
func (ctx *Context) Agent() string {
	if ctx == nil || ctx.HTTP.Request == nil {
		return ""
	}
	return ctx.HTTP.Request.UserAgent()
}

// Elapsed returns the time since this request Context was acquired.
func (ctx *Context) Elapsed() time.Duration {
	if ctx == nil || ctx.StartedAt.IsZero() {
		return 0
	}
	return time.Since(ctx.StartedAt)
}

// Upload returns the first uploaded file for a form field.
func (ctx *Context) Upload(name string) (*multipart.FileHeader, bool) {
	files := ctx.Uploads(name)
	if len(files) == 0 {
		return nil, false
	}
	return files[0], true
}

// Uploads returns all uploaded files for a form field.
func (ctx *Context) Uploads(name string) []*multipart.FileHeader {
	if ctx == nil || ctx.Files == nil {
		return nil
	}
	return append([]*multipart.FileHeader(nil), ctx.Files[name]...)
}

// Cookie reads a request cookie or writes one when a value is supplied.
// This keeps the common infrago-style getter/setter call in one method.
func (ctx *Context) Cookie(name string, values ...any) string {
	if len(values) > 0 {
		switch cookie := values[0].(type) {
		case stdhttp.Cookie:
			ctx.SetCookie(&cookie)
			return cookie.Value
		case *stdhttp.Cookie:
			ctx.SetCookie(cookie)
			if cookie != nil {
				return cookie.Value
			}
			return ""
		}
		value := fmt.Sprint(values[0])
		ctx.SetCookieValue(name, value)
		return value
	}
	cookie, err := ctx.HTTP.Request.Cookie(name)
	if err != nil {
		return ""
	}
	return cookie.Value
}

// CookieObject returns the complete request cookie.
func (ctx *Context) CookieObject(name string) (*stdhttp.Cookie, error) {
	return ctx.HTTP.Request.Cookie(name)
}

// SetCookie adds a response cookie.
func (ctx *Context) SetCookie(cookie *stdhttp.Cookie) {
	if cookie != nil {
		stdhttp.SetCookie(ctx.HTTP.Response, cookie)
	}
}

// CookieValue returns a cookie value or an empty string when it is absent.
func (ctx *Context) CookieValue(name string) string {
	return ctx.Cookie(name)
}

// SetCookieValue writes a convenient session cookie with an optional lifetime.
func (ctx *Context) SetCookieValue(name, value string, maxAge ...time.Duration) {
	seconds := 0
	if len(maxAge) > 0 {
		seconds = int(maxAge[0] / time.Second)
	}
	ctx.SetCookie(&stdhttp.Cookie{Name: name, Value: value, Path: "/", MaxAge: seconds})
}

// Auth issues an authenticated Token using the current Router.Kind and writes
// it to the process module's configured auth cookie. The token is also returned for
// clients that prefer an Authorization header or a response body.
func (ctx *Context) Auth(payload ...Map) string {
	token := ctx.issue(true, payload)
	if token != "" && ctx.HTTP.Request != nil && ctx.HTTP.Response != nil {
		ctx.SetCookie(&stdhttp.Cookie{
			Name:     host.AuthCookieName(),
			Value:    token,
			Path:     "/",
			HttpOnly: true,
			SameSite: stdhttp.SameSiteLaxMode,
			MaxAge:   int(host.AuthTTL() / time.Second),
			Secure:   ctx.HTTP.Request.TLS != nil,
		})
	}
	return token
}

// Sign issues a signed but unauthenticated Token using the current
// Router.Kind. It is useful for callbacks and other routes that require
// integrity without a logged-in identity.
func (ctx *Context) Sign(payload ...Map) string { return ctx.issue(false, payload) }

func (ctx *Context) issue(auth bool, payload []Map) string {
	var value Map
	if len(payload) > 0 {
		value = payload[0]
	}
	token, err := ctx.SignToken(dubi.Token{Auth: auth, Kind: ctx.Config.Kind, Payload: value})
	if err != nil {
		ctx.Error(dubi.ErrorResult(err))
		return ""
	}
	return token
}

// String resolves a translation using the request language.
func (ctx *Context) String(key string, args ...any) string {
	return dubi.String(ctx.Language(), key, args...)
}

func (ctx *Context) Status(code int) {
	ctx.Code = code
}

// StatusCode returns the response status visible to the current pipeline.
// Before the response is committed it predicts net/http's default status so
// Response filters can emit consistent access logs and metrics.
func (ctx *Context) StatusCode() int {
	if ctx == nil {
		return 0
	}
	if ctx.output != nil && ctx.output.code != 0 {
		return ctx.output.code
	}
	if ctx.Code != 0 {
		return ctx.Code
	}
	if ctx.Body == nil {
		return stdhttp.StatusNoContent
	}
	return stdhttp.StatusOK
}

// RouteUri builds a relative URI from a registered route name.
func (ctx *Context) RouteUri(name string, values ...Map) string {
	if ctx.routes == nil {
		return name
	}
	return ctx.routes.uri(ctx, name, values...)
}

// RouteUrl builds an absolute URL from a registered route name.
func (ctx *Context) RouteUrl(name string, values ...Map) string {
	if ctx.routes == nil {
		return name
	}
	return ctx.routes.url(ctx, name, values...)
}

// SiteUrl builds an absolute URL for a site and path.
func (ctx *Context) SiteUrl(site, path string, options ...Map) string {
	if ctx.routes == nil {
		return path
	}
	return ctx.routes.siteURL(ctx, site, path, options...)
}

// Next continues the current HTTP filter/action chain.
func (ctx *Context) Next() {
	if ctx.index >= len(ctx.nexts) {
		return
	}
	next := ctx.nexts[ctx.index]
	ctx.index++
	if next != nil {
		next(ctx)
	}
}

// Abort stops the current HTTP filter/action chain.
func (ctx *Context) Abort() { ctx.index = len(ctx.nexts) }

// Error answers with the error handler (500).
func (ctx *Context) Error(results ...Res) {
	ctx.outcome("error", stdhttp.StatusInternalServerError, resultError, results)
}

func (ctx *Context) NotFound() {
	ctx.outcome("notfound", stdhttp.StatusNotFound, resultNotFound, nil)
}

func (ctx *Context) Failed(results ...Res) {
	ctx.outcome("failed", stdhttp.StatusBadRequest, resultFailed, results)
}

func (ctx *Context) Unauthed(results ...Res) {
	ctx.outcome("unauthed", stdhttp.StatusUnauthorized, resultUnauthed, results)
}

func (ctx *Context) Unsigned(results ...Res) {
	ctx.outcome("unsigned", stdhttp.StatusUnauthorized, resultUnsigned, results)
}

func (ctx *Context) Denied(results ...Res) {
	ctx.outcome("denied", stdhttp.StatusForbidden, resultDenied, results)
}

func (ctx *Context) outcome(kind string, httpCode int, result Res, results []Res) {
	if len(results) > 0 && results[0] != nil {
		result = results[0]
	}
	ctx.Result(result)
	ctx.Code = httpCode
	ctx.Body = ctx.String(result.Status(), result.Args()...)
	ctx.handling = kind
	ctx.Abort()
}

// NewContext creates a Context for an existing HTTP request using the process
// runtime.
func NewContext(writer stdhttp.ResponseWriter, request *stdhttp.Request) *Context {
	return initContext(nil, writer, request)
}

func acquireContext(writer stdhttp.ResponseWriter, request *stdhttp.Request) *Context {
	return initContext(contextPool.Get().(*Context), writer, request)
}

func initContext(ctx *Context, writer stdhttp.ResponseWriter, request *stdhttp.Request) *Context {
	if ctx == nil {
		ctx = &Context{}
	}
	if ctx.Params == nil {
		// A new Context; a pooled one was reset when it was released.
		ctx.reset()
	}
	meta := (&ctx.base).Reset(request.Context())
	meta.Language(host.DetectLanguage(request.Header.Get("Accept-Language")))
	output := responseWriterPool.Get().(*responseWriter)
	output.ResponseWriter = writer
	output.code = 0
	output.Header()["X-Request-ID"] = []string{meta.Id()}
	ctx.Context = meta
	ctx.HTTP = HTTP{Request: request, Response: output}
	ctx.StartedAt = time.Now()
	ctx.output = output
	ctx.Method = request.Method
	ctx.Host = request.Host
	ctx.Ajax = request.Header.Get("X-Requested-With") != "" || request.Header.Get("Ajax") != ""
	ctx.Path = request.URL.Path
	ctx.Uri = request.RequestURI
	ctx.RemoteIP = requestPeerIP(request.RemoteAddr)
	return ctx
}

// reset clears everything a request left in ctx, keeping its maps for reuse.
func (ctx *Context) reset() {
	files := ctx.Files
	if files == nil {
		files = make(map[string][]*multipart.FileHeader)
	} else {
		clear(files)
	}
	*ctx = Context{
		Params: resetMap(ctx.Params), Query: resetMap(ctx.Query), Form: resetMap(ctx.Form),
		Input: resetMap(ctx.Input), Args: resetMap(ctx.Args), Files: files,
		Data: resetMap(ctx.Data), Settings: resetMap(ctx.Settings), Locals: resetMap(ctx.Locals),
	}
}

func resetMap(value Map) Map {
	if value == nil {
		return Map{}
	}
	clear(value)
	return value
}

func assignMap(target, source Map) Map {
	target = resetMap(target)
	maps.Copy(target, source)
	return target
}

func releaseContext(ctx *Context) {
	if ctx == nil {
		return
	}
	ctx.closeStreams()
	if output := ctx.output; output != nil {
		output.ResponseWriter = nil
		output.code = 0
		responseWriterPool.Put(output)
	}
	ctx.reset()
	contextPool.Put(ctx)
}

func requestPeerIP(remote string) string {
	if host, _, err := net.SplitHostPort(strings.TrimSpace(remote)); err == nil {
		return host
	}
	return strings.TrimSpace(remote)
}
