// Package web provides the HTTP entry module for dubi-go.
package web

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"mime"
	"mime/multipart"
	"net"
	stdhttp "net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	dubi "github.com/dubi-project/dubi-go"
	. "github.com/dubi-project/dubi-go/base"
)

// Module is the process-level HTTP module. It owns one set of configuration
// and registrations for the process.
type Module struct {
	mu sync.RWMutex

	enabled  bool
	config   Config
	sites    map[string]Site
	routers  map[string]Router
	filters  map[string]Filter
	handlers map[string]Handler
	server   *serverState
}

var (
	module = &Module{
		config:   Config{Options: defaultOptions()},
		sites:    make(map[string]Site),
		routers:  make(map[string]Router),
		filters:  make(map[string]Filter),
		handlers: make(map[string]Handler),
	}
	host dubi.Host
)

func init() {
	host = dubi.Mount(module)
}

var _ dubi.Module = (*Module)(nil)

func (i *Module) initMaps() {
	if i.sites == nil {
		i.sites = make(map[string]Site)
	}
	if i.routers == nil {
		i.routers = make(map[string]Router)
	}
	if i.filters == nil {
		i.filters = make(map[string]Filter)
	}
	if i.handlers == nil {
		i.handlers = make(map[string]Handler)
	}
}

// Reset clears process module state for the deprecated test constructor.
func (i *Module) Reset() {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.server != nil {
		_ = i.server.close(context.Background())
	}
	i.enabled = false
	i.config = Config{Options: defaultOptions()}
	i.sites = make(map[string]Site)
	i.routers = make(map[string]Router)
	i.filters = make(map[string]Filter)
	i.handlers = make(map[string]Handler)
	i.server = nil
}

// Config loads the HTTP section before registrations are delivered.
func (i *Module) Config(global Map) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.initMaps()
	value, ok := global["web"]
	if !ok {
		return nil
	}
	section, ok := asMap(value)
	if !ok {
		return fmt.Errorf("web config must be an object")
	}
	config, err := parseConfig(section)
	if err != nil {
		return err
	}
	i.enabled = i.enabled || config.Require || config.Static != ""
	i.config = config
	return nil
}

// Register receives the selected dynamic components from the process registry.
func (i *Module) Register(name string, value any) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.initMaps()
	switch item := value.(type) {
	case Site:
		i.registerSite(name, item)
	case *Site:
		if item != nil {
			i.registerSite(name, *item)
		}
	case Router:
		i.routers[name] = item
		i.enabled = true
	case *Router:
		if item != nil {
			i.routers[name] = *item
			i.enabled = true
		}
	case Filter:
		i.filters[name] = item
		i.enabled = true
	case *Filter:
		if item != nil {
			i.filters[name] = *item
			i.enabled = true
		}
	case ServeFilter:
		i.filters[name] = Filter{Name: item.Name, Desc: item.Desc, Serve: item.Action}
		i.enabled = true
	case *ServeFilter:
		if item != nil {
			i.filters[name] = Filter{Name: item.Name, Desc: item.Desc, Serve: item.Action}
			i.enabled = true
		}
	case RequestFilter:
		i.filters[name] = Filter{Name: item.Name, Desc: item.Desc, Request: item.Action}
		i.enabled = true
	case *RequestFilter:
		if item != nil {
			i.filters[name] = Filter{Name: item.Name, Desc: item.Desc, Request: item.Action}
			i.enabled = true
		}
	case ExecuteFilter:
		i.filters[name] = Filter{Name: item.Name, Desc: item.Desc, Execute: item.Action}
		i.enabled = true
	case *ExecuteFilter:
		if item != nil {
			i.filters[name] = Filter{Name: item.Name, Desc: item.Desc, Execute: item.Action}
			i.enabled = true
		}
	case ResponseFilter:
		i.filters[name] = Filter{Name: item.Name, Desc: item.Desc, Response: item.Action}
		i.enabled = true
	case *ResponseFilter:
		if item != nil {
			i.filters[name] = Filter{Name: item.Name, Desc: item.Desc, Response: item.Action}
			i.enabled = true
		}
	case Handler:
		i.handlers[name] = item
		i.enabled = true
	case *Handler:
		if item != nil {
			i.handlers[name] = *item
			i.enabled = true
		}
	case NotFoundHandler:
		i.handlers[name] = Handler{Name: item.Name, Desc: item.Desc, NotFound: item.Action}
		i.enabled = true
	case *NotFoundHandler:
		if item != nil {
			i.handlers[name] = Handler{Name: item.Name, Desc: item.Desc, NotFound: item.Action}
			i.enabled = true
		}
	case ErrorHandler:
		i.handlers[name] = Handler{Name: item.Name, Desc: item.Desc, Error: item.Action}
		i.enabled = true
	case *ErrorHandler:
		if item != nil {
			i.handlers[name] = Handler{Name: item.Name, Desc: item.Desc, Error: item.Action}
			i.enabled = true
		}
	case FailedHandler:
		i.handlers[name] = Handler{Name: item.Name, Desc: item.Desc, Failed: item.Action}
		i.enabled = true
	case *FailedHandler:
		if item != nil {
			i.handlers[name] = Handler{Name: item.Name, Desc: item.Desc, Failed: item.Action}
			i.enabled = true
		}
	case UnsignedHandler:
		i.handlers[name] = Handler{Name: item.Name, Desc: item.Desc, Unsigned: item.Action}
		i.enabled = true
	case *UnsignedHandler:
		if item != nil {
			i.handlers[name] = Handler{Name: item.Name, Desc: item.Desc, Unsigned: item.Action}
			i.enabled = true
		}
	case UnauthedHandler:
		i.handlers[name] = Handler{Name: item.Name, Desc: item.Desc, Unauthed: item.Action}
		i.enabled = true
	case *UnauthedHandler:
		if item != nil {
			i.handlers[name] = Handler{Name: item.Name, Desc: item.Desc, Unauthed: item.Action}
			i.enabled = true
		}
	case DeniedHandler:
		i.handlers[name] = Handler{Name: item.Name, Desc: item.Desc, Denied: item.Action}
		i.enabled = true
	case *DeniedHandler:
		if item != nil {
			i.handlers[name] = Handler{Name: item.Name, Desc: item.Desc, Denied: item.Action}
			i.enabled = true
		}
	}
}

func (i *Module) registerSite(name string, site Site) {
	name = strings.TrimSpace(name)
	if site.Name == "" {
		site.Name = name
	}
	i.sites[name] = site
	i.enabled = true
}

func (i *Module) Setup(hostContext *dubi.Context) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	if !i.enabled {
		return nil
	}
	if err := validateConfig(i.config); err != nil {
		return err
	}
	if _, err := compileSiteHosts(i.sites); err != nil {
		return err
	}
	server := newServerState(i.config, i.sites)
	if err := server.register(i.routers, i.filters, i.handlers); err != nil {
		return err
	}
	i.server = server
	return nil
}

// Open binds the listener.
func (i *Module) Open(*dubi.Context) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.server == nil {
		return nil
	}
	return i.server.open()
}

// Start serves the listener in its own goroutine.
func (i *Module) Start(*dubi.Context) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.server != nil {
		i.server.start()
	}
	return nil
}

func (i *Module) Stop(*dubi.Context) error { return nil }

func (i *Module) Close(hostContext *dubi.Context) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	var shutdownContext context.Context = context.Background()
	if hostContext != nil {
		shutdownContext = hostContext
	}
	if i.server == nil {
		return nil
	}
	return i.server.close(shutdownContext)
}

// Configured returns a copy of the HTTP configuration and registered Sites.
func (i *Module) Configured() (Config, map[string]Site) {
	i.mu.RLock()
	defer i.mu.RUnlock()
	sites := make(map[string]Site, len(i.sites))
	for name, site := range i.sites {
		sites[name] = site
	}
	return i.config.Clone(), sites
}

type serverState struct {
	config       Config
	sites        map[string]Site
	hosts        siteHosts
	listener     net.Listener
	server       *stdhttp.Server
	started      bool
	muxes        map[string]*stdhttp.ServeMux
	pathMuxes    map[string]*stdhttp.ServeMux
	pathPatterns map[string]map[string]struct{}
	filters      map[string][]Filter
	handlers     map[string][]Handler
	hasRoutes    bool
	hasStatic    bool
	pipelines    map[string]*sitePipeline
	routes       *routeRegistry
	cors         map[string]corsPolicy
	concurrency  chan struct{}
}

type corsPolicy struct {
	origins     []string
	methods     []string
	headers     []string
	allow       bool
	credentials bool
	maxAge      int
}

type sitePipeline struct {
	mux           *stdhttp.ServeMux
	pathMux       *stdhttp.ServeMux
	staticRoot    string
	staticRootAbs string
	staticPrefix  string
	settings      Map
	handlers      []Handler
	chain         []func(*Context)
	requestChain  []func(*Context)
	response      []func(*Context)
	outcomes      map[string][]func(*Context)
}

// newServerState prepares the listener for config and the registered Sites.
// Setup validates the Sites first; an invalid set compiles to no host labels.
func newServerState(config Config, sites map[string]Site) *serverState {
	muxes := make(map[string]*stdhttp.ServeMux)
	pathMuxes := make(map[string]*stdhttp.ServeMux)
	pathPatterns := make(map[string]map[string]struct{})
	names := []string{""}
	if len(sites) > 0 {
		names = sortedKeys(sites)
	}
	for _, name := range names {
		muxes[name] = stdhttp.NewServeMux()
		pathMuxes[name] = stdhttp.NewServeMux()
		pathPatterns[name] = make(map[string]struct{})
	}
	hosts, _ := compileSiteHosts(sites)
	cors := make(map[string]corsPolicy, len(sites)+1)
	cors[""] = compileCORSPolicy(config.Cross)
	for name, site := range sites {
		cors[name] = compileCORSPolicy(mergeMap(config.Cross, site.Cross))
	}
	return &serverState{
		config: config, sites: sites, hosts: hosts, muxes: muxes,
		pathMuxes: pathMuxes, pathPatterns: pathPatterns,
		filters: make(map[string][]Filter), handlers: make(map[string][]Handler),
		hasStatic:   config.Static != "" || sitesHaveStatic(sites),
		pipelines:   make(map[string]*sitePipeline),
		routes:      newRouteRegistry(config, hosts),
		cors:        cors,
		concurrency: newConcurrencyGate(config.Options.MaxConcurrency),
	}
}

func newConcurrencyGate(limit int) chan struct{} {
	if limit <= 0 {
		return nil
	}
	return make(chan struct{}, limit)
}

func (s *serverState) settingsForSite(site string) Map {
	settings := s.config.Settings.Clone()
	if s.config.Options.Compress {
		if settings == nil {
			settings = Map{}
		}
		settings["compress"] = true
	}
	if site != "" {
		settings = mergeMap(settings, s.sites[site].Settings)
	}
	return settings
}

func (s *serverState) resolveClientIP(request *stdhttp.Request) string {
	if request == nil {
		return ""
	}
	peer := requestPeerIP(request.RemoteAddr)
	if len(s.config.Options.TrustedProxies) == 0 {
		return peer
	}
	if !s.isTrustedProxy(peer) {
		return peer
	}
	var chain []string
	for _, value := range strings.Split(request.Header.Get("X-Forwarded-For"), ",") {
		if value = strings.TrimSpace(value); value != "" {
			chain = append(chain, requestPeerIP(value))
		}
	}
	if real := strings.TrimSpace(request.Header.Get("X-Real-IP")); real != "" {
		chain = append(chain, requestPeerIP(real))
	}
	for index := len(chain) - 1; index >= 0; index-- {
		if !s.isTrustedProxy(chain[index]) {
			return chain[index]
		}
	}
	if len(chain) > 0 {
		return chain[0]
	}
	return peer
}

func (s *serverState) isTrustedProxy(address string) bool {
	address = strings.TrimSpace(address)
	parsed := net.ParseIP(address)
	for _, pattern := range s.config.Options.TrustedProxies {
		pattern = strings.TrimSpace(pattern)
		if pattern == "*" {
			return true
		}
		if ip := net.ParseIP(pattern); ip != nil && parsed != nil && ip.Equal(parsed) {
			return true
		}
		if _, network, err := net.ParseCIDR(pattern); err == nil && parsed != nil && network.Contains(parsed) {
			return true
		}
	}
	return false
}

func (s *serverState) register(routers map[string]Router, filters map[string]Filter, handlers map[string]Handler) error {
	registeredRoutes := make(map[string][]*routeHandler)
	for _, name := range sortedKeys(routers) {
		router := routers[name]
		compiledRouters := expandRouters(name, router)
		for _, compiledName := range sortedKeys(compiledRouters) {
			compiled := compiledRouters[compiledName]
			sites, route, err := s.routeSites(compiledName, true)
			if err != nil {
				return err
			}
			uris := append([]string(nil), compiled.Uris...)
			if compiled.Uri != "" {
				uris = append(uris, compiled.Uri)
			}
			if len(uris) == 0 {
				uris = []string{"/"}
			}
			for _, uri := range uris {
				pattern := uri
				if compiled.Method != "" {
					pattern = compiled.Method + " " + pattern
				}
				for _, site := range sites {
					mux, exists := s.muxes[site]
					if !exists {
						continue
					}
					baseSettings := s.settingsForSite(site)
					s.routes.add(name, compiledName, route, uri, site)
					handler := compiled
					routeSettings := mergeMap(baseSettings, handler.Settings)
					var argumentPlan *dubi.MappingPlan
					if len(handler.Args) > 0 {
						argumentPlan = dubi.PrepareMapping(handler.Args)
					}
					var responsePlan *dubi.MappingPlan
					if len(handler.Data) > 0 {
						responsePlan = dubi.PrepareMapping(handler.Data)
					}
					actions := append([]func(*Context){}, handler.Actions...)
					if handler.Action != nil {
						actions = append(actions, handler.Action)
					}
					registeredPattern := pattern
					pathParameters := compilePathParameters(uri)
					registered := &routeHandler{actions: actions}
					registered.bind = func(ctx *Context, writer stdhttp.ResponseWriter, request *stdhttp.Request) {
						request.Pattern = registeredPattern
						ctx.HTTP.Request = request
						ctx.HTTP.Response = writer
						ctx.Name = route
						ctx.Config = handler
						ctx.Settings = assignMap(ctx.Settings, routeSettings)
						ctx.routeHandler = registered
						ctx.responseVars = handler.Data
						ctx.responsePlan = responsePlan
						ctx.Params = resetMap(ctx.Params)
						pathParamsInto(ctx.Params, request, pathParameters)
					}
					registered.serve = func(ctx *Context, writer stdhttp.ResponseWriter, request *stdhttp.Request) {
						ctx.Query = resetMap(ctx.Query)
						queryValuesInto(ctx.Query, request)
						values := assignMap(ctx.Input, ctx.Params)
						for key, value := range ctx.Query {
							values[key] = value
						}
						form, files, err := requestFormValuesInto(request, ctx.Form)
						if err != nil {
							ctx.Failed(dubi.ErrorResult(err))
							var tooLarge *stdhttp.MaxBytesError
							if errors.As(err, &tooLarge) {
								ctx.Code = stdhttp.StatusRequestEntityTooLarge
							}
							return
						}
						ctx.Form = form
						ctx.Files = assignFiles(ctx.Files, files)
						for key, value := range form {
							values[key] = value
						}
						ctx.Input = values
						if !authorizeRouter(ctx, handler) {
							return
						}
						ctx.Args = assignMap(ctx.Args, values)
						if len(handler.Args) > 0 {
							args, result := dubi.ApplyMapping(argumentPlan, values)
							if result != nil && result.Fail() {
								ctx.Failed(result)
								return
							}
							ctx.Args = args
						}
						if !runLoading(ctx, handler.Loading) {
							return
						}
						registered.execute(ctx)
					}
					if err := registerHandler(mux, registeredPattern, registered); err != nil {
						return fmt.Errorf("web route %q: %w", compiledName, err)
					}
					registeredRoutes[site] = append(registeredRoutes[site], registered)
					// Keep a methodless path index for fast 404/405 detection.
					// Path conflicts are harmless here: any matching path is
					// enough to distinguish a method mismatch from a 404.
					if patterns := s.pathPatterns[site]; patterns != nil {
						if _, exists := patterns[uri]; !exists {
							patterns[uri] = struct{}{}
							_ = registerHandler(s.pathMuxes[site], uri, stdhttp.NotFoundHandler())
						}
					}
					s.hasRoutes = true
				}
			}
		}
	}
	for _, name := range sortedKeys(filters) {
		filter := filters[name]
		sites, _, _ := s.routeSites(name, false)
		for _, site := range sites {
			s.filters[site] = append(s.filters[site], filter)
		}
	}
	for _, name := range sortedKeys(handlers) {
		handler := handlers[name]
		sites, _, _ := s.routeSites(name, false)
		for _, site := range sites {
			s.handlers[site] = append(s.handlers[site], handler)
		}
	}
	s.compilePipelines(registeredRoutes)
	return nil
}

func registerHandler(mux *stdhttp.ServeMux, pattern string, handler stdhttp.Handler) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("invalid or conflicting pattern %q: %v", pattern, recovered)
		}
	}()
	mux.Handle(pattern, handler)
	return nil
}

// routeHandler is the internal route implementation registered in ServeMux.
// ServeHTTP keeps direct net/http compatibility, while ServeContext lets the
// Web pipeline pass its already-acquired Context without a request context
// allocation on every request.
type routeHandler struct {
	bind         func(*Context, stdhttp.ResponseWriter, *stdhttp.Request)
	serve        func(*Context, stdhttp.ResponseWriter, *stdhttp.Request)
	actions      []func(*Context)
	executeChain []func(*Context)
}

func (h *routeHandler) execute(ctx *Context) {
	runChain(ctx, h.executeChain)
}

func (h *routeHandler) ServeHTTP(writer stdhttp.ResponseWriter, request *stdhttp.Request) {
	ctx, _ := request.Context().Value(httpContextKey{}).(*Context)
	if ctx == nil {
		ctx = NewContext(writer, request)
	}
	h.ServeContext(ctx, writer, request)
}

func (h *routeHandler) ServeContext(ctx *Context, writer stdhttp.ResponseWriter, request *stdhttp.Request) {
	if h == nil || h.serve == nil {
		return
	}
	if h.bind != nil {
		h.bind(ctx, writer, request)
	}
	h.serve(ctx, writer, request)
}

// sortedKeys gives component registration a stable order after the dynamic
// registry has been copied into maps. Registry entries are already sorted by
// name, so using the same order here keeps Filter and Handler chains
// reproducible across processes.
func sortedKeys[T any](values map[string]T) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// compilePipelines moves the stable part of request dispatch out of the hot
// path. The process module is configured once, while its request Context is
// created for each request.
func (s *serverState) compilePipelines(registeredRoutes map[string][]*routeHandler) {
	for site, mux := range s.muxes {
		items := append([]Filter{}, s.filters[""]...)
		if site != "" {
			items = append(items, s.filters[site]...)
		}
		staticRoot := s.config.Static
		if site != "" && s.sites[site].Static != "" {
			staticRoot = s.sites[site].Static
		}
		staticRootAbs := ""
		staticPrefix := ""
		if staticRoot != "" {
			staticRootAbs, _ = filepath.Abs(staticRoot)
			staticPrefix = staticRootAbs + string(filepath.Separator)
		}
		p := &sitePipeline{
			mux:           mux,
			pathMux:       s.pathMuxes[site],
			staticRoot:    staticRoot,
			staticRootAbs: staticRootAbs,
			staticPrefix:  staticPrefix,
			settings:      s.settingsForSite(site),
			handlers:      append([]Handler{}, s.handlers[""]...),
			outcomes:      make(map[string][]func(*Context)),
		}
		if site != "" {
			p.handlers = append(p.handlers, s.handlers[site]...)
		}
		for _, item := range p.handlers {
			if item.NotFound != nil {
				p.outcomes["notfound"] = append(p.outcomes["notfound"], item.NotFound)
			}
			if item.Error != nil {
				p.outcomes["error"] = append(p.outcomes["error"], item.Error)
			}
			if item.Failed != nil {
				p.outcomes["failed"] = append(p.outcomes["failed"], item.Failed)
			}
			if item.Unsigned != nil {
				p.outcomes["unsigned"] = append(p.outcomes["unsigned"], item.Unsigned)
			}
			if item.Unauthed != nil {
				p.outcomes["unauthed"] = append(p.outcomes["unauthed"], item.Unauthed)
			}
			if item.Denied != nil {
				p.outcomes["denied"] = append(p.outcomes["denied"], item.Denied)
			}
		}
		var executeFilters []func(*Context)
		for _, item := range items {
			if item.Serve != nil {
				p.chain = append(p.chain, item.Serve)
			}
			if item.Request != nil {
				p.requestChain = append(p.requestChain, item.Request)
			}
			if item.Execute != nil {
				executeFilters = append(executeFilters, item.Execute)
			}
			if item.Response != nil {
				p.response = append(p.response, item.Response)
			}
		}
		for _, route := range registeredRoutes[site] {
			route.executeChain = append([]func(*Context){}, executeFilters...)
			route.executeChain = append(route.executeChain, route.actions...)
			if len(route.actions) == 0 {
				route.executeChain = append(route.executeChain, func(ctx *Context) { ctx.NotFound() })
			}
		}
		p.requestChain = append(p.requestChain, func(ctx *Context) {
			if selected, ok := ctx.routeHandler.(*routeHandler); ok {
				selected.serve(ctx, ctx.HTTP.Response, ctx.HTTP.Request)
			}
		})
		p.response = append(p.response, func(ctx *Context) { p.finish(ctx) })
		p.chain = append(p.chain, func(ctx *Context) {
			if s.applyCORS(ctx.HTTP.Response, ctx.HTTP.Request, site) {
				p.respond(ctx)
				return
			}
			ctx.routeHandler = nil
			matched, pattern := p.mux.Handler(ctx.HTTP.Request)
			ctx.routePattern = pattern
			if pattern == "" && !p.hasPathRoute(ctx.HTTP.Request) {
				if !p.serveStatic(ctx) {
					ctx.NotFound()
				}
				p.respond(ctx)
				return
			}
			// Keep the selected handler for both a normal match and a method
			// mismatch. The latter is the native ServeMux 405 handler, including
			// its Allow header; invoking it directly avoids a second tree lookup.
			ctx.routeHandler = matched
			if selected, ok := matched.(*routeHandler); ok {
				selected.bind(ctx, ctx.HTTP.Response, ctx.HTTP.Request)
				runChain(ctx, p.requestChain)
			} else {
				ctx.HTTP.Request.Pattern = pattern
				matched.ServeHTTP(ctx.HTTP.Response, ctx.HTTP.Request)
			}
			p.respond(ctx)
		})

		s.pipelines[site] = p
	}
}

func (p *sitePipeline) hasPathRoute(request *stdhttp.Request) bool {
	if p == nil || p.pathMux == nil {
		return false
	}
	_, pattern := p.pathMux.Handler(request)
	return pattern != ""
}

func (p *sitePipeline) serveStatic(ctx *Context) bool {
	root := p.staticRootAbs
	if root == "" {
		return false
	}
	clean := filepath.Clean("/" + ctx.HTTP.Request.URL.Path)
	if clean == "/" {
		clean = "/index.html"
	}
	if fsys := dubi.AssetFS(); fsys != nil {
		name := path.Join(filepath.ToSlash(p.staticRoot), strings.TrimPrefix(filepath.ToSlash(clean), "/"))
		if fs.ValidPath(name) {
			if info, err := fs.Stat(fsys, name); err == nil && info.Mode().IsRegular() {
				p.staticCacheControl(ctx)
				ctx.Body = assetBody{fsys: fsys, path: name, info: info}
				return true
			}
		}
	}
	fileAbs := filepath.Join(root, clean)
	if root != string(filepath.Separator) && fileAbs != root && !strings.HasPrefix(fileAbs, p.staticPrefix) {
		return false
	}
	info, err := os.Stat(fileAbs)
	if err != nil || info.IsDir() {
		return false
	}
	p.staticCacheControl(ctx)
	ctx.fileWithInfo(fileAbs, info)
	return true
}

func (p *sitePipeline) staticCacheControl(ctx *Context) {
	if cache, ok := p.settings["cache_control"].(string); ok && strings.TrimSpace(cache) != "" {
		ctx.CacheControl(cache)
	}
}

func requestFormValues(request *stdhttp.Request) (Map, map[string][]*multipart.FileHeader, error) {
	return requestFormValuesInto(request, Map{})
}

func requestFormValuesInto(request *stdhttp.Request, result Map) (Map, map[string][]*multipart.FileHeader, error) {
	result = resetMap(result)
	if request.Body == nil || request.Body == stdhttp.NoBody || request.ContentLength == 0 || request.Method == stdhttp.MethodGet || request.Method == stdhttp.MethodHead {
		return result, nil, nil
	}
	files := map[string][]*multipart.FileHeader{}
	contentType, _, err := mime.ParseMediaType(request.Header.Get("Content-Type"))
	if err != nil {
		contentType = strings.TrimSpace(strings.SplitN(request.Header.Get("Content-Type"), ";", 2)[0])
	}
	contentType = strings.ToLower(contentType)
	if contentType == "application/json" || strings.HasSuffix(contentType, "+json") {
		body, err := io.ReadAll(request.Body)
		if err != nil {
			return nil, nil, err
		}
		request.Body.Close()
		request.Body = io.NopCloser(bytes.NewReader(body))
		if len(bytes.TrimSpace(body)) == 0 {
			return result, files, nil
		}
		value, err := dubi.Decode("json", body, nil)
		if err != nil {
			return nil, nil, err
		}
		decoded, ok := value.(Map)
		if !ok {
			return nil, nil, fmt.Errorf("json request body must be an object")
		}
		return assignMap(result, decoded), files, nil
	}
	if contentType != "application/x-www-form-urlencoded" && contentType != "multipart/form-data" {
		return result, files, nil
	}
	if contentType == "application/x-www-form-urlencoded" {
		if err := request.ParseForm(); err != nil {
			return nil, nil, err
		}
	} else if err := request.ParseMultipartForm(32 << 20); err != nil {
		return nil, nil, err
	}
	for key, values := range request.PostForm {
		if len(values) == 1 {
			assignInputValue(result, key, values[0])
		} else if len(values) > 1 {
			assignInputValue(result, key, append([]string(nil), values...))
		}
	}
	if request.MultipartForm != nil {
		for key, values := range request.MultipartForm.File {
			files[key] = append([]*multipart.FileHeader(nil), values...)
		}
	}
	return result, files, nil
}

func assignFiles(target, source map[string][]*multipart.FileHeader) map[string][]*multipart.FileHeader {
	if target == nil {
		target = make(map[string][]*multipart.FileHeader)
	}
	clear(target)
	for key, values := range source {
		target[key] = values
	}
	return target
}

func sitesHaveStatic(sites map[string]Site) bool {
	for _, site := range sites {
		if site.Static != "" {
			return true
		}
	}
	return false
}

func (s *serverState) open() error {
	host := s.config.Host
	if host == "" {
		host = "0.0.0.0"
	}
	port := s.config.Port
	if port == 0 {
		port = DefaultPort
	}
	listener, err := net.Listen("tcp", net.JoinHostPort(host, fmt.Sprint(port)))
	if err != nil {
		return err
	}
	s.listener = listener
	s.server = &stdhttp.Server{
		Handler:           stdhttp.HandlerFunc(s.serveHTTP),
		ReadTimeout:       s.config.Options.ReadTimeout,
		ReadHeaderTimeout: s.config.Options.ReadHeaderTimeout,
		WriteTimeout:      s.config.Options.WriteTimeout,
		IdleTimeout:       s.config.Options.IdleTimeout,
		MaxHeaderBytes:    s.config.Options.MaxHeaderBytes,
	}
	return nil
}

func (s *serverState) serveHTTP(writer stdhttp.ResponseWriter, request *stdhttp.Request) {
	var ctx *Context
	defer func() {
		if recovered := recover(); recovered != nil {
			s.recoverPanic(writer, ctx, recovered)
		}
		if ctx != nil {
			releaseContext(ctx)
		}
	}()
	if s.config.Options.RequestTimeout > 0 {
		requestContext, cancel := context.WithTimeout(request.Context(), s.config.Options.RequestTimeout)
		defer cancel()
		request = request.WithContext(requestContext)
	}
	if s.config.Options.MaxBodyBytes > 0 && request.Body != nil {
		request.Body = stdhttp.MaxBytesReader(writer, request.Body, s.config.Options.MaxBodyBytes)
	}
	site, ok := s.siteForHost(request.Host)
	if !ok {
		stdhttp.NotFound(writer, request)
		return
	}
	p := s.pipelines[site]
	if p == nil {
		stdhttp.NotFound(writer, request)
		return
	}
	noPipeline := len(s.filters) == 0 && len(s.handlers) == 0
	if noPipeline && s.applyCORS(writer, request, site) {
		return
	}
	if s.concurrency != nil {
		select {
		case s.concurrency <- struct{}{}:
			defer func() { <-s.concurrency }()
		default:
			writer.Header().Set("Retry-After", "1")
			stdhttp.Error(writer, stdhttp.StatusText(stdhttp.StatusServiceUnavailable), stdhttp.StatusServiceUnavailable)
			return
		}
	}
	if !s.hasRoutes && !s.hasStatic && len(s.filters) == 0 && len(s.handlers) == 0 {
		stdhttp.NotFound(writer, request)
		return
	}
	var matchedHandler stdhttp.Handler
	var matchedPattern string
	if noPipeline && p.staticRoot != "" {
		var pattern string
		matchedHandler, pattern = p.mux.Handler(request)
		matchedPattern = pattern
		if pattern == "" && !p.hasPathRoute(request) {
			if s.hasStatic {
				ctx = acquireContext(writer, request)
				ctx.Site = site
				ctx.Settings = assignMap(ctx.Settings, p.settings)
				ctx.routes = s.routes
				if p.serveStatic(ctx) {
					p.finish(ctx)
					return
				}
			}
			stdhttp.NotFound(writer, request)
			return
		}
	}
	if noPipeline && matchedHandler == nil {
		matchedHandler, matchedPattern = p.mux.Handler(request)
	}
	ctx = acquireContext(writer, request)
	ctx.Site = site
	ctx.RemoteIP = s.resolveClientIP(request)
	ctx.secure = s.isSecure(request)
	ctx.Settings = assignMap(ctx.Settings, p.settings)
	ctx.routes = s.routes
	ctx.HTTP.Request = request
	if noPipeline {
		if selected, ok := matchedHandler.(*routeHandler); ok {
			selected.ServeContext(ctx, ctx.HTTP.Response, request)
		} else if matchedHandler != nil {
			request.Pattern = matchedPattern
			matchedHandler.ServeHTTP(ctx.HTTP.Response, request)
		} else {
			p.mux.ServeHTTP(ctx.HTTP.Response, request)
		}
	} else {
		runChain(ctx, p.chain)
	}
	if !ctx.responseRan {
		p.respond(ctx)
	}
}

// respond runs after request/execute unwind and before Serve filters unwind.
// The outer server also uses it when a Serve filter terminates the pipeline.
func (p *sitePipeline) respond(ctx *Context) {
	if ctx.handling != "" {
		p.handleOutcome(ctx)
	}
	if !ctx.responseRan {
		ctx.responseRan = true
		runChain(ctx, p.response)
	}
	if ctx.handling != "" {
		p.handleOutcome(ctx)
	}
	p.finish(ctx)
}

func (s *serverState) recoverPanic(writer stdhttp.ResponseWriter, ctx *Context, recovered any) {
	log.Printf("web: recovered panic: %v", recovered)
	if ctx == nil {
		stdhttp.Error(writer, stdhttp.StatusText(stdhttp.StatusInternalServerError), stdhttp.StatusInternalServerError)
		return
	}
	if ctx.output != nil && ctx.output.code != 0 {
		return
	}
	ctx.Error()
	p := s.pipelines[ctx.Site]
	if p != nil {
		func() {
			defer func() { _ = recover() }()
			p.handleOutcome(ctx)
		}()
		if !ctx.responseRan {
			ctx.responseRan = true
			func() {
				defer func() { _ = recover() }()
				runChain(ctx, p.response)
			}()
		}
		if ctx.output == nil || ctx.output.code == 0 {
			func() {
				defer func() { _ = recover() }()
				p.finish(ctx)
			}()
		}
	}
}

func (s *serverState) applyCORS(writer stdhttp.ResponseWriter, request *stdhttp.Request, site string) bool {
	policy, ok := s.cors[site]
	if !ok || !policy.allow {
		return false
	}
	origin := strings.TrimSpace(request.Header.Get("Origin"))
	if origin == "" {
		return false
	}
	allowed := len(policy.origins) == 0 || corsOriginAllowed(origin, policy.origins)
	if !allowed {
		return false
	}
	writer.Header().Add("Vary", "Origin")
	if policy.credentials || len(policy.origins) > 0 {
		writer.Header().Set("Access-Control-Allow-Origin", origin)
	} else {
		writer.Header().Set("Access-Control-Allow-Origin", "*")
	}
	if policy.credentials {
		writer.Header().Set("Access-Control-Allow-Credentials", "true")
	}
	methods := policy.methods
	if len(methods) == 0 {
		methods = defaultCORMethods
	}
	writer.Header().Set("Access-Control-Allow-Methods", strings.Join(methods, ", "))
	headers := policy.headers
	if len(headers) == 0 {
		headers = stringList(request.Header.Get("Access-Control-Request-Headers"))
	}
	if len(headers) > 0 {
		writer.Header().Set("Access-Control-Allow-Headers", strings.Join(headers, ", "))
	}
	if policy.maxAge > 0 {
		writer.Header().Set("Access-Control-Max-Age", fmt.Sprint(policy.maxAge))
	}
	if request.Method == stdhttp.MethodOptions {
		writer.WriteHeader(stdhttp.StatusNoContent)
		return true
	}
	return false
}

var defaultCORMethods = []string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"}

func compileCORSPolicy(cross Map) corsPolicy {
	if len(cross) == 0 {
		return corsPolicy{}
	}
	policy := corsPolicy{
		origins:     stringList(firstPresent(cross, "origins", "origin")),
		methods:     stringList(firstPresent(cross, "methods", "method")),
		headers:     stringList(firstPresent(cross, "headers", "header")),
		credentials: boolValue(firstPresent(cross, "credentials", "credential")),
		maxAge:      intValue(firstPresent(cross, "maxage", "max_age")),
	}
	policy.allow = boolValue(cross["allow"]) || len(policy.origins) > 0 || len(policy.methods) > 0 || len(policy.headers) > 0
	return policy
}

func corsOriginAllowed(origin string, patterns []string) bool {
	for _, pattern := range patterns {
		pattern = strings.TrimSpace(pattern)
		if pattern == "*" || strings.EqualFold(pattern, origin) {
			return true
		}
		if strings.HasPrefix(pattern, "*.") && strings.HasSuffix(strings.ToLower(origin), strings.ToLower(pattern[1:])) {
			return true
		}
	}
	return false
}

func (p *sitePipeline) handleOutcome(ctx *Context) {
	runRouterOutcome(ctx, ctx.Config)
	kind := ctx.handling
	ctx.handling = ""
	hooks := p.outcomes[kind]
	if len(hooks) > 0 {
		runChain(ctx, hooks)
	}
}

func runRouterOutcome(ctx *Context, router Router) {
	if ctx.handling == "" {
		return
	}
	var handler func(*Context)
	switch ctx.handling {
	case "notfound":
		handler = router.NotFound
	case "error":
		handler = router.Error
	case "failed":
		handler = router.Failed
	case "unsigned":
		handler = router.Unsigned
	case "unauthed":
		handler = router.Unauthed
	case "denied":
		handler = router.Denied
	}
	if handler == nil {
		return
	}
	ctx.handling = ""
	handler(ctx)
}

func authorizeRouter(ctx *Context, router Router) bool {
	raw := requestToken(ctx)
	if raw != "" {
		if _, err := ctx.VerifyToken(raw); err != nil {
			if router.Sign {
				ctx.Unsigned()
			} else if router.Auth {
				ctx.Unauthed()
			}
			return !router.Sign && !router.Auth
		}
	}
	if router.Sign && !ctx.Signed() {
		ctx.Unsigned()
		return false
	}
	if router.Auth && !ctx.Authed() {
		ctx.Unauthed()
		return false
	}
	if (router.Sign || router.Auth) && router.Kind != "" && ctx.Kind() != router.Kind {
		ctx.Denied()
		return false
	}
	return true
}

func requestToken(ctx *Context) string {
	if ctx == nil || ctx.HTTP.Request == nil {
		return ""
	}
	if value := strings.TrimSpace(ctx.HTTP.Request.Header.Get("Authorization")); value != "" {
		parts := strings.Fields(value)
		if len(parts) == 2 && strings.EqualFold(parts[0], "bearer") {
			return parts[1]
		}
		return value
	}
	if cookie, err := ctx.HTTP.Request.Cookie(dubi.AuthCookieName()); err == nil {
		return strings.TrimSpace(cookie.Value)
	}
	return ""
}

func runChain(ctx *Context, chain []func(*Context)) {
	previousNexts, previousIndex := ctx.nexts, ctx.index
	ctx.nexts, ctx.index = chain, 0
	ctx.Next()
	ctx.nexts, ctx.index = previousNexts, previousIndex
}

func (s *serverState) start() {
	if s.started || s.listener == nil || s.server == nil {
		return
	}
	s.started = true
	server, listener := s.server, s.listener
	log.Printf("dubi web: listening url=http://%s sites=%d", listener.Addr(), len(s.sites))
	go func() {
		if err := server.Serve(listener); err != nil && !errors.Is(err, stdhttp.ErrServerClosed) {
			log.Printf("dubi web: serve failed error=%v", err)
		}
	}()
}

func (s *serverState) close(parent context.Context) error {
	if s.server != nil {
		var err error
		if s.started {
			shutdownContext := parent
			if shutdownContext == nil {
				shutdownContext = context.Background()
			}
			timeout := s.config.Options.ShutdownTimeout
			if timeout <= 0 {
				timeout = 5 * time.Second
			}
			var cancel context.CancelFunc
			shutdownContext, cancel = context.WithTimeout(shutdownContext, timeout)
			defer cancel()
			err = s.server.Shutdown(shutdownContext)
			if err != nil {
				_ = s.server.Close()
			}
		} else {
			err = s.server.Close()
		}
		s.server = nil
		s.listener = nil
		s.started = false
		return err
	}
	if s.listener != nil {
		err := s.listener.Close()
		s.listener = nil
		return err
	}
	return nil
}

// routeSites maps a registration name to its Sites and route name.
// "<site>.<name>" belongs to that Site and "*.<name>" to every Site. Without
// registered Sites everything belongs to the single default site "". With
// Sites, another name is a global filter or handler (site ""), or a route of
// the Default Site; a route that no Site can take is an error.
func (s *serverState) routeSites(name string, router bool) (sites []string, route string, err error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, "", nil
	}
	if rest, ok := strings.CutPrefix(name, "*."); ok {
		if len(s.sites) == 0 {
			return []string{""}, rest, nil
		}
		return sortedKeys(s.sites), rest, nil
	}
	if len(s.sites) == 0 {
		return []string{""}, name, nil
	}
	if prefix, rest, ok := strings.Cut(name, "."); ok {
		if _, exists := s.sites[prefix]; exists {
			return []string{prefix}, rest, nil
		}
	}
	if !router {
		return []string{""}, name, nil
	}
	if s.hosts.hasDefault {
		return []string{s.hosts.fallback}, name, nil
	}
	return nil, "", fmt.Errorf("web route %q names no registered Site and no Site is Default", name)
}

// isSecure reports whether the client used HTTPS, directly or through a
// trusted reverse proxy that sets X-Forwarded-Proto.
func (s *serverState) isSecure(request *stdhttp.Request) bool {
	if request.TLS != nil {
		return true
	}
	proto := request.Header.Get("X-Forwarded-Proto")
	if proto == "" || !s.isTrustedProxy(requestPeerIP(request.RemoteAddr)) {
		return false
	}
	first, _, _ := strings.Cut(proto, ",")
	return strings.EqualFold(strings.TrimSpace(first), "https")
}

type httpContextKey struct{}
