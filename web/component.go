package web

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	. "github.com/dubi-project/dubi-go/base"
)

// Router is an HTTP route. Its Action writes the HTTP response directly.
type Router struct {
	Method   string
	Uri      string
	Uris     []string
	Name     string
	Desc     string
	Kind     string
	Sign     bool
	Auth     bool
	Args     Vars
	Data     Vars
	Settings Map
	Loading  Loading
	Routing  Routing
	Action   func(*Context)
	Actions  []func(*Context)
	Nullable bool
	NotFound func(*Context)
	Error    func(*Context)
	Failed   func(*Context)
	Unsigned func(*Context)
	Unauthed func(*Context)
	Denied   func(*Context)
}

func (Router) Scope() string { return "web:router" }

// Site is one website served by the process. It is registered under its name:
//
//	dubi.Register("admin", web.Site{})
//	dubi.Register("admin.index", web.Router{Uri: "/"})
//
// Routes, filters and handlers named "<site>.<name>" belong to the Site;
// "*.<name>" belongs to every Site. Without any registered Site the process
// serves one default site for every host.
//
// Hosts are not configured: the reverse proxy in front decides which hosts
// reach the process. A request selects the Site named by the first label of
// its host that equals a Site name or alias, so admin.example.com and
// admin.example.com.cn both select "admin". A host naming no Site, such as
// example.com or an IP address, selects the Default Site, or gets 404 when
// there is none. When the process loads only one Site, that Site is the
// default: a profile can run "admin" alone on its own port.
type Site struct {
	Name     string
	Desc     string
	Default  bool
	Aliases  []string
	Static   string
	Settings Map
	Cross    Map
}

func (Site) Scope() string { return "web:site" }

// Routing contains method-specific overrides for one Router. Its keys are
// HTTP methods such as GET, POST, and DELETE.
type Routing map[string]Router

// Loading invokes a Method or Service before a route action and stores the
// returned data in Context.Locals.
type Loading map[string]Loader

// Loader describes one named business value loaded for a route.
type Loader struct {
	Required bool
	Invoke   string
	Value    string
	Args     string
	Empty    Res
	Error    Res
}

// expandRouters compiles one inherited Router into concrete method routes.
// Without Routing, the original route remains method-agnostic. With Routing,
// every method receives the parent defaults and then its own overrides.
func expandRouters(name string, config Router) map[string]Router {
	result := make(map[string]Router)
	if len(config.Routing) > 0 {
		for method, override := range config.Routing {
			method = strings.ToUpper(strings.TrimSpace(method))
			if method == "" {
				continue
			}
			compiled := inheritRouter(config)
			compiled.Method = method
			compiled.Routing = nil
			compiled.Action = nil
			compiled.Actions = nil
			mergeRouter(&compiled, override)
			compiled.Method = method
			result[fmt.Sprintf("%s.%s", name, strings.ToLower(method))] = compiled
		}
		if config.Action != nil || len(config.Actions) > 0 {
			fallback := config
			fallback.Routing = nil
			result[name+".*"] = fallback
		}
		return result
	}
	config.Routing = nil
	config.Method = strings.ToUpper(strings.TrimSpace(config.Method))
	result[name] = config
	return result
}

func inheritRouter(config Router) Router {
	copyOf := config
	copyOf.Args = config.Args.Clone()
	copyOf.Data = config.Data.Clone()
	copyOf.Settings = config.Settings.Clone()
	copyOf.Loading = maps.Clone(config.Loading)
	copyOf.Uris = append([]string(nil), config.Uris...)
	copyOf.Routing = nil
	return copyOf
}

// mergeRouter applies the fields override sets to target, which owns its maps.
func mergeRouter(target *Router, override Router) {
	setIf(&target.Uri, override.Uri)
	setIf(&target.Name, override.Name)
	setIf(&target.Desc, override.Desc)
	setIf(&target.Kind, override.Kind)
	setIf(&target.Sign, override.Sign)
	setIf(&target.Auth, override.Auth)
	if override.Uris != nil {
		target.Uris = slices.Clone(override.Uris)
	}
	target.Args = mergeInto(target.Args, override.Args.Clone())
	target.Data = mergeInto(target.Data, override.Data.Clone())
	target.Settings = mergeInto(target.Settings, override.Settings)
	target.Loading = mergeInto(target.Loading, override.Loading)
	target.Nullable = override.Nullable
	if override.Actions != nil {
		target.Actions = slices.Clone(override.Actions)
	}
	setAction(&target.Action, override.Action)
	setAction(&target.NotFound, override.NotFound)
	setAction(&target.Error, override.Error)
	setAction(&target.Failed, override.Failed)
	setAction(&target.Unsigned, override.Unsigned)
	setAction(&target.Unauthed, override.Unauthed)
	setAction(&target.Denied, override.Denied)
}

// setIf sets target unless value is the zero value.
func setIf[T comparable](target *T, value T) {
	var zero T
	if value != zero {
		*target = value
	}
}

func setAction(target *func(*Context), action func(*Context)) {
	if action != nil {
		*target = action
	}
}

// mergeInto copies values into target, creating it when only values is set.
func mergeInto[M ~map[string]V, V any](target, values M) M {
	if target == nil && values != nil {
		target = make(M, len(values))
	}
	maps.Copy(target, values)
	return target
}

// Filter contains request pipeline hooks. A hook may call Context.Next.
type Filter struct {
	Name     string         `json:"name"`
	Desc     string         `json:"desc"`
	Serve    func(*Context) `json:"-"`
	Request  func(*Context) `json:"-"`
	Execute  func(*Context) `json:"-"`
	Response func(*Context) `json:"-"`
}

func (Filter) Scope() string    { return "web:filter" }
func (f Filter) filter() Filter { return f }

// filterValue and handlerValue are the registrable Filter and Handler forms.
type filterValue interface{ filter() Filter }
type handlerValue interface{ handler() Handler }

// ServeFilter runs at the outermost request stage, before route lookup.
// Action may call Context.Next to continue the request pipeline.
type ServeFilter struct {
	Name   string         `json:"name"`
	Desc   string         `json:"desc"`
	Action func(*Context) `json:"-"`
}

func (ServeFilter) Scope() string    { return "web:filter" }
func (f ServeFilter) filter() Filter { return Filter{Name: f.Name, Desc: f.Desc, Serve: f.Action} }

// RequestFilter runs after route matching and before parsing request values,
// route authorization, argument mapping, and Loading. Route metadata is ready.
// Action may call Context.Next to continue processing the request.
type RequestFilter struct {
	Name   string         `json:"name"`
	Desc   string         `json:"desc"`
	Action func(*Context) `json:"-"`
}

func (RequestFilter) Scope() string    { return "web:filter" }
func (f RequestFilter) filter() Filter { return Filter{Name: f.Name, Desc: f.Desc, Request: f.Action} }

// ExecuteFilter runs after route matching, authentication, argument mapping,
// and Loading, around the route's Actions. Route metadata and Locals are ready.
// Action may call Context.Next to continue to the next filter or route Action.
type ExecuteFilter struct {
	Name   string         `json:"name"`
	Desc   string         `json:"desc"`
	Action func(*Context) `json:"-"`
}

func (ExecuteFilter) Scope() string    { return "web:filter" }
func (f ExecuteFilter) filter() Filter { return Filter{Name: f.Name, Desc: f.Desc, Execute: f.Action} }

// ResponseFilter runs after route execution and outcome handling. Action may
// call Context.Next to continue the response pipeline.
type ResponseFilter struct {
	Name   string         `json:"name"`
	Desc   string         `json:"desc"`
	Action func(*Context) `json:"-"`
}

func (ResponseFilter) Scope() string { return "web:filter" }
func (f ResponseFilter) filter() Filter {
	return Filter{Name: f.Name, Desc: f.Desc, Response: f.Action}
}

// Handler handles common HTTP outcomes such as not found and errors.
type Handler struct {
	Name     string         `json:"name"`
	Desc     string         `json:"desc"`
	NotFound func(*Context) `json:"-"`
	Error    func(*Context) `json:"-"`
	Failed   func(*Context) `json:"-"`
	Unsigned func(*Context) `json:"-"`
	Unauthed func(*Context) `json:"-"`
	Denied   func(*Context) `json:"-"`
}

func (Handler) Scope() string      { return "web:handler" }
func (h Handler) handler() Handler { return h }

// outcomeKinds are the Context.handling values, in the order Handler lists
// them.
var outcomeKinds = []string{"notfound", "error", "failed", "unsigned", "unauthed", "denied"}

// outcome returns the action for one outcome kind, or nil.
func (h Handler) outcome(kind string) func(*Context) {
	switch kind {
	case "notfound":
		return h.NotFound
	case "error":
		return h.Error
	case "failed":
		return h.Failed
	case "unsigned":
		return h.Unsigned
	case "unauthed":
		return h.Unauthed
	case "denied":
		return h.Denied
	}
	return nil
}

// outcome returns the Router's own action for one outcome kind, or nil.
func (r *Router) outcome(kind string) func(*Context) {
	return Handler{NotFound: r.NotFound, Error: r.Error, Failed: r.Failed,
		Unsigned: r.Unsigned, Unauthed: r.Unauthed, Denied: r.Denied}.outcome(kind)
}

// NotFoundHandler handles a route that could not be found.
type NotFoundHandler struct {
	Name   string         `json:"name"`
	Desc   string         `json:"desc"`
	Action func(*Context) `json:"-"`
}

func (NotFoundHandler) Scope() string { return "web:handler" }
func (h NotFoundHandler) handler() Handler {
	return Handler{Name: h.Name, Desc: h.Desc, NotFound: h.Action}
}

// ErrorHandler handles an internal request error.
type ErrorHandler struct {
	Name   string         `json:"name"`
	Desc   string         `json:"desc"`
	Action func(*Context) `json:"-"`
}

func (ErrorHandler) Scope() string      { return "web:handler" }
func (h ErrorHandler) handler() Handler { return Handler{Name: h.Name, Desc: h.Desc, Error: h.Action} }

// FailedHandler handles a request that failed validation or processing.
type FailedHandler struct {
	Name   string         `json:"name"`
	Desc   string         `json:"desc"`
	Action func(*Context) `json:"-"`
}

func (FailedHandler) Scope() string { return "web:handler" }
func (h FailedHandler) handler() Handler {
	return Handler{Name: h.Name, Desc: h.Desc, Failed: h.Action}
}

// UnsignedHandler handles a request that requires a valid signature.
type UnsignedHandler struct {
	Name   string         `json:"name"`
	Desc   string         `json:"desc"`
	Action func(*Context) `json:"-"`
}

func (UnsignedHandler) Scope() string { return "web:handler" }
func (h UnsignedHandler) handler() Handler {
	return Handler{Name: h.Name, Desc: h.Desc, Unsigned: h.Action}
}

// UnauthedHandler handles a request that requires authentication.
type UnauthedHandler struct {
	Name   string         `json:"name"`
	Desc   string         `json:"desc"`
	Action func(*Context) `json:"-"`
}

func (UnauthedHandler) Scope() string { return "web:handler" }
func (h UnauthedHandler) handler() Handler {
	return Handler{Name: h.Name, Desc: h.Desc, Unauthed: h.Action}
}

// DeniedHandler handles an authenticated request that lacks permission.
type DeniedHandler struct {
	Name   string         `json:"name"`
	Desc   string         `json:"desc"`
	Action func(*Context) `json:"-"`
}

func (DeniedHandler) Scope() string { return "web:handler" }
func (h DeniedHandler) handler() Handler {
	return Handler{Name: h.Name, Desc: h.Desc, Denied: h.Action}
}
