package web

import (
	"fmt"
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
	copyOf.Loading = cloneLoading(config.Loading)
	copyOf.Uris = append([]string(nil), config.Uris...)
	copyOf.Routing = nil
	return copyOf
}

func mergeRouter(target *Router, override Router) {
	if override.Uri != "" {
		target.Uri = override.Uri
	}
	if override.Uris != nil {
		target.Uris = append([]string(nil), override.Uris...)
	}
	if override.Name != "" {
		target.Name = override.Name
	}
	if override.Desc != "" {
		target.Desc = override.Desc
	}
	if override.Kind != "" {
		target.Kind = override.Kind
	}
	if override.Sign {
		target.Sign = true
	}
	if override.Auth {
		target.Auth = true
	}
	if override.Args != nil {
		if target.Args == nil {
			target.Args = Vars{}
		}
		for key, value := range override.Args {
			target.Args[key] = value.Clone()
		}
	}
	if override.Data != nil {
		if target.Data == nil {
			target.Data = Vars{}
		}
		for key, value := range override.Data {
			target.Data[key] = value.Clone()
		}
	}
	if override.Settings != nil {
		if target.Settings == nil {
			target.Settings = Map{}
		}
		for key, value := range override.Settings {
			target.Settings[key] = value
		}
	}
	if override.Loading != nil {
		if target.Loading == nil {
			target.Loading = Loading{}
		}
		for key, value := range override.Loading {
			target.Loading[key] = value
		}
	}
	target.Nullable = override.Nullable
	if override.Action != nil {
		target.Action = override.Action
	}
	if override.Actions != nil {
		target.Actions = append([]func(*Context){}, override.Actions...)
	}
	if override.NotFound != nil {
		target.NotFound = override.NotFound
	}
	if override.Error != nil {
		target.Error = override.Error
	}
	if override.Failed != nil {
		target.Failed = override.Failed
	}
	if override.Unsigned != nil {
		target.Unsigned = override.Unsigned
	}
	if override.Unauthed != nil {
		target.Unauthed = override.Unauthed
	}
	if override.Denied != nil {
		target.Denied = override.Denied
	}
}

func cloneLoading(values Loading) Loading {
	if values == nil {
		return nil
	}
	copyOf := make(Loading, len(values))
	for key, value := range values {
		copyOf[key] = value
	}
	return copyOf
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
