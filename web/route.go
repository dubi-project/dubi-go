package web

import (
	"errors"
	"fmt"
	"maps"
	stdhttp "net/http"
	"slices"
	"strings"

	dubi "github.com/dubi-project/dubi-go"
	. "github.com/dubi-project/dubi-go/base"
)

// route is one Router bound to one method, URI and Site.
type route struct {
	name       string
	pattern    string // the ServeMux pattern: method and URI
	router     Router
	settings   Map // the Site's, overlaid by the Router's
	parameters []pathParameter
	args, data *dubi.MappingPlan // nil without a definition
	actions    []func(*Context)  // Execute filters, then the Router's actions
}

// ServeHTTP only makes route a ServeMux entry. The mux finds the route;
// sitePipeline.dispatch runs it.
func (*route) ServeHTTP(stdhttp.ResponseWriter, *stdhttp.Request) {}

// register compiles the registrations into the Sites' pipelines.
func (s *serverState) register(routers map[string]Router, filters map[string]Filter, handlers map[string]Handler) error {
	for _, name := range sortedKeys(routers) {
		expanded := expandRouters(name, routers[name])
		for _, fullName := range sortedKeys(expanded) {
			if err := s.addRoutes(name, fullName, expanded[fullName]); err != nil {
				return err
			}
		}
	}
	siteFilters, siteHandlers := bySite(s, filters), bySite(s, handlers)
	s.hooked = len(siteFilters) > 0 || len(siteHandlers) > 0
	for site, p := range s.pipelines {
		p.hooked = s.hooked
		p.compile(forSite(siteFilters, site), forSite(siteHandlers, site))
	}
	return nil
}

// bySite groups filters or handlers by the Site their name selects, in name
// order; "" holds those of every Site.
func bySite[T any](s *serverState, items map[string]T) map[string][]T {
	result := make(map[string][]T)
	for _, name := range sortedKeys(items) {
		sites, _, _ := s.routeSites(name, false)
		for _, site := range sites {
			result[site] = append(result[site], items[name])
		}
	}
	return result
}

// forSite returns the global items followed by the Site's own.
func forSite[T any](items map[string][]T, site string) []T {
	if site == "" {
		return items[""]
	}
	return slices.Concat(items[""], items[site])
}

// addRoutes adds a Router to every Site its name selects, once per URI.
func (s *serverState) addRoutes(original, name string, router Router) error {
	sites, routeName, err := s.routeSites(name, true)
	if err != nil {
		return err
	}
	uris := slices.Clone(router.Uris)
	if router.Uri != "" {
		uris = append(uris, router.Uri)
	}
	if len(uris) == 0 {
		uris = []string{"/"}
	}
	actions := slices.Clone(router.Actions)
	if router.Action != nil {
		actions = append(actions, router.Action)
	}
	if len(actions) == 0 {
		actions = []func(*Context){(*Context).NotFound}
	}
	args, data := host.PrepareMapping(router.Args), host.PrepareMapping(router.Data)
	for _, uri := range uris {
		pattern := uri
		if router.Method != "" {
			pattern = router.Method + " " + uri
		}
		for _, site := range sites {
			s.routes.add(original, name, routeName, uri, site)
			p := s.pipelines[site]
			item := &route{
				name: routeName, pattern: pattern, router: router,
				settings:   mergeMap(p.settings, router.Settings),
				parameters: compilePathParameters(uri),
				args:       args, data: data, actions: actions,
			}
			if err := registerHandler(p.mux, pattern, item); err != nil {
				return fmt.Errorf("web route %q: %w", name, err)
			}
			p.routes = append(p.routes, item)
			// Conflicts are harmless here: any matching path is enough to tell
			// a method mismatch (405) from a missing path (404).
			_ = registerHandler(p.paths, uri, stdhttp.NotFoundHandler())
			s.hasRoutes = true
		}
	}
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

// bind publishes the matched route on ctx, before the Request filters.
func (r *route) bind(ctx *Context) {
	request := ctx.HTTP.Request
	request.Pattern = r.pattern
	ctx.Name = r.name
	ctx.Config = r.router
	ctx.Settings = assignMap(ctx.Settings, r.settings)
	ctx.route = r
	ctx.Params = resetMap(ctx.Params)
	pathParamsInto(ctx.Params, request, r.parameters)
}

// serve reads the request's values, checks access, and runs the actions.
func (r *route) serve(ctx *Context) {
	request := ctx.HTTP.Request
	ctx.Query = resetMap(ctx.Query)
	if err := queryValuesInto(ctx.Query, request); err != nil {
		ctx.Failed(dubi.ErrorResult(err))
		return
	}
	values := assignMap(ctx.Input, ctx.Params)
	maps.Copy(values, ctx.Query)
	form, files, err := requestFormValues(request, ctx.Form)
	if err != nil {
		ctx.Failed(dubi.ErrorResult(err))
		if _, ok := errors.AsType[*stdhttp.MaxBytesError](err); ok {
			ctx.Code = stdhttp.StatusRequestEntityTooLarge
		}
		return
	}
	ctx.Form = form
	clear(ctx.Files)
	maps.Copy(ctx.Files, files)
	maps.Copy(values, form)
	ctx.Input = values
	if !authorizeRouter(ctx, &r.router) {
		return
	}
	ctx.Args = assignMap(ctx.Args, values)
	if r.args != nil {
		args, result := host.ApplyMapping(r.args, values)
		if result != nil && result.Fail() {
			ctx.Failed(result)
			return
		}
		ctx.Args = args
	}
	if runLoading(ctx, r.router.Loading) {
		runChain(ctx, r.actions)
	}
}

func authorizeRouter(ctx *Context, router *Router) bool {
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
	if cookie, err := ctx.HTTP.Request.Cookie(host.AuthCookieName()); err == nil {
		return strings.TrimSpace(cookie.Value)
	}
	return ""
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
