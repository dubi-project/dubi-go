package web

import (
	"io/fs"
	stdhttp "net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	dubi "github.com/dubi-project/dubi-go"
	. "github.com/dubi-project/dubi-go/base"
)

// sitePipeline is the request path of one Site, compiled once by register.
//
// With filters or handlers a request runs chain: the Serve filters around
// CORS, dispatch and respond. Without any, the server calls those directly.
type sitePipeline struct {
	mux      *stdhttp.ServeMux // the routes
	paths    *stdhttp.ServeMux // their paths without methods
	routes   []*route
	settings Map
	cors     *corsPolicy // nil: no CORS headers
	hooked   bool        // the process has filters or handlers

	staticRoot    string
	staticRootAbs string
	staticPrefix  string

	chain    []func(*Context)
	request  []func(*Context)            // Request filters, then the route
	response []func(*Context)            // Response filters, then finish
	outcomes map[string][]func(*Context) // by Context.handling
}

func (s *serverState) newPipeline(name string) *sitePipeline {
	site := s.sites[name]
	p := &sitePipeline{
		mux: stdhttp.NewServeMux(), paths: stdhttp.NewServeMux(),
		settings:   s.settingsForSite(name),
		cors:       compileCORSPolicy(mergeMap(s.config.Cross, site.Cross)),
		staticRoot: s.config.Static,
	}
	if site.Static != "" {
		p.staticRoot = site.Static
	}
	if p.staticRoot != "" {
		p.staticRootAbs, _ = filepath.Abs(p.staticRoot)
		p.staticPrefix = p.staticRootAbs + string(filepath.Separator)
	}
	p.compile(nil, nil)
	return p
}

// compile builds the chains from the filters and handlers that apply to the
// Site, and puts the Execute filters in front of every route's actions.
func (p *sitePipeline) compile(filters []Filter, handlers []Handler) {
	p.chain, p.request, p.response = nil, nil, nil
	p.outcomes = make(map[string][]func(*Context))
	var execute []func(*Context)
	add := func(chain *[]func(*Context), action func(*Context)) {
		if action != nil {
			*chain = append(*chain, action)
		}
	}
	for _, filter := range filters {
		add(&p.chain, filter.Serve)
		add(&p.request, filter.Request)
		add(&execute, filter.Execute)
		add(&p.response, filter.Response)
	}
	for _, handler := range handlers {
		for _, kind := range outcomeKinds {
			if action := handler.outcome(kind); action != nil {
				p.outcomes[kind] = append(p.outcomes[kind], action)
			}
		}
	}
	for _, route := range p.routes {
		route.actions = slices.Concat(execute, route.actions)
	}
	p.chain = append(p.chain, func(ctx *Context) {
		if !p.cors.apply(ctx.HTTP.Response, ctx.HTTP.Request) {
			p.dispatch(ctx)
		}
		p.respond(ctx)
	})
	p.request = append(p.request, func(ctx *Context) { ctx.route.serve(ctx) })
	p.response = append(p.response, p.finish)
}

// dispatch runs the matching route, or serves a static file, or answers 404
// or 405.
func (p *sitePipeline) dispatch(ctx *Context) {
	request := ctx.HTTP.Request
	matched, pattern := p.mux.Handler(request)
	if pattern == "" && (p.hooked || p.staticRoot != "") && !p.hasPath(request) {
		if p.serveStatic(ctx) {
			return
		}
		if p.hooked {
			ctx.NotFound()
		} else {
			stdhttp.NotFound(ctx.HTTP.Response, request)
		}
		return
	}
	if selected, ok := matched.(*route); ok {
		selected.bind(ctx)
		runChain(ctx, p.request)
		return
	}
	// The mux's own answer: a redirect, 404, or 405 with its Allow header.
	request.Pattern = pattern
	matched.ServeHTTP(ctx.HTTP.Response, request)
}

// respond runs after request/execute unwind and before Serve filters unwind.
// The outer server also uses it when a Serve filter terminates the pipeline.
func (p *sitePipeline) respond(ctx *Context) {
	p.handleOutcome(ctx)
	if !ctx.responseRan {
		ctx.responseRan = true
		runChain(ctx, p.response)
	}
	p.handleOutcome(ctx)
	p.finish(ctx)
}

// handleOutcome runs the route's own handler for a pending outcome, then the
// registered handlers for what is still pending.
func (p *sitePipeline) handleOutcome(ctx *Context) {
	if ctx.handling == "" {
		return
	}
	if handler := ctx.Config.outcome(ctx.handling); handler != nil {
		ctx.handling = ""
		handler(ctx)
	}
	kind := ctx.handling
	ctx.handling = ""
	if hooks := p.outcomes[kind]; len(hooks) > 0 {
		runChain(ctx, hooks)
	}
}

func runChain(ctx *Context, chain []func(*Context)) {
	previousNexts, previousIndex := ctx.nexts, ctx.index
	ctx.nexts, ctx.index = chain, 0
	ctx.Next()
	ctx.nexts, ctx.index = previousNexts, previousIndex
}

func (p *sitePipeline) hasPath(request *stdhttp.Request) bool {
	_, pattern := p.paths.Handler(request)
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
