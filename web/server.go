package web

import (
	"cmp"
	"context"
	"errors"
	"log"
	"maps"
	"net"
	stdhttp "net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	. "github.com/dubi-project/dubi-go/base"
)

// serverState is the listener and everything compiled from the configuration
// and registrations. Only listener, server and started change after Setup.
type serverState struct {
	config      Config
	sites       map[string]Site
	hosts       siteHosts
	proxies     trustedProxies
	routes      *routeRegistry
	pipelines   map[string]*sitePipeline // by Site; "" without Sites
	hooked      bool                     // any filter or handler is registered
	hasRoutes   bool
	hasStatic   bool
	concurrency chan struct{} // nil: unlimited

	listener net.Listener
	server   *stdhttp.Server
	started  bool
}

// newServerState prepares the listener for config and the registered Sites.
// Setup validates the Sites first; an invalid set compiles to no host labels.
func newServerState(config Config, sites map[string]Site) *serverState {
	hosts, _ := compileSiteHosts(sites)
	s := &serverState{
		config: config, sites: sites, hosts: hosts,
		proxies:   compileTrustedProxies(config.Options.TrustedProxies),
		routes:    newRouteRegistry(config, hosts),
		pipelines: make(map[string]*sitePipeline),
		hasStatic: config.Static != "",
	}
	if limit := config.Options.MaxConcurrency; limit > 0 {
		s.concurrency = make(chan struct{}, limit)
	}
	names := []string{""}
	if len(sites) > 0 {
		names = sortedKeys(sites)
	}
	for _, name := range names {
		s.pipelines[name] = s.newPipeline(name)
		s.hasStatic = s.hasStatic || sites[name].Static != ""
	}
	return s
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

func (s *serverState) open() error {
	host, port := cmp.Or(s.config.Host, "0.0.0.0"), cmp.Or(s.config.Port, DefaultPort)
	listener, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(port)))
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

func (s *serverState) start() {
	if s.started || s.server == nil {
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

// close stops accepting requests and waits for running ones, at most
// ShutdownTimeout.
func (s *serverState) close(parent context.Context) error {
	server, listener, started := s.server, s.listener, s.started
	s.server, s.listener, s.started = nil, nil, false
	if server == nil {
		return nil
	}
	if !started {
		// The server does not know a listener it never served.
		return listener.Close()
	}
	timeout := s.config.Options.ShutdownTimeout
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	err := server.Shutdown(ctx)
	if err != nil {
		_ = server.Close()
	}
	return err
}

func (s *serverState) serveHTTP(writer stdhttp.ResponseWriter, request *stdhttp.Request) {
	var ctx *Context
	defer func() {
		if recovered := recover(); recovered != nil {
			s.recoverPanic(writer, ctx, recovered)
		}
		releaseContext(ctx)
	}()
	if timeout := s.config.Options.RequestTimeout; timeout > 0 {
		requestContext, cancel := context.WithTimeout(request.Context(), timeout)
		defer cancel()
		request = request.WithContext(requestContext)
	}
	if limit := s.config.Options.MaxBodyBytes; limit > 0 && request.Body != nil {
		request.Body = stdhttp.MaxBytesReader(writer, request.Body, limit)
	}
	site, ok := s.siteForHost(request.Host)
	p := s.pipelines[site]
	if !ok || p == nil {
		stdhttp.NotFound(writer, request)
		return
	}
	if !s.hooked && p.cors.apply(writer, request) {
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
	if !s.hasRoutes && !s.hasStatic && !s.hooked {
		stdhttp.NotFound(writer, request)
		return
	}
	ctx = acquireContext(writer, request)
	ctx.Site = site
	ctx.secure = s.proxies.secure(request, ctx.RemoteIP)
	ctx.RemoteIP = s.proxies.clientIP(request, ctx.RemoteIP)
	ctx.Settings = assignMap(ctx.Settings, p.settings)
	ctx.routes = s.routes
	if s.hooked {
		runChain(ctx, p.chain)
	} else {
		p.dispatch(ctx)
	}
	if !ctx.responseRan {
		p.respond(ctx)
	}
}

func (s *serverState) recoverPanic(writer stdhttp.ResponseWriter, ctx *Context, recovered any) {
	log.Printf("web: recovered panic: %v", recovered)
	if ctx == nil {
		stdhttp.Error(writer, stdhttp.StatusText(stdhttp.StatusInternalServerError), stdhttp.StatusInternalServerError)
		return
	}
	if ctx.output.code != 0 {
		return
	}
	ctx.Error()
	p := s.pipelines[ctx.Site]
	if p == nil {
		return
	}
	// Each step runs on its own: a second panic must not skip the rest.
	ignorePanic(func() { p.handleOutcome(ctx) })
	if !ctx.responseRan {
		ctx.responseRan = true
		ignorePanic(func() { runChain(ctx, p.response) })
	}
	ignorePanic(func() { p.finish(ctx) })
}

func ignorePanic(step func()) {
	defer func() { _ = recover() }()
	step()
}

// sortedKeys gives component registration a stable order after the dynamic
// registry has been copied into maps. Registry entries are already sorted by
// name, so using the same order here keeps Filter and Handler chains
// reproducible across processes.
func sortedKeys[T any](values map[string]T) []string {
	return slices.Sorted(maps.Keys(values))
}

// trustedProxies are the peers whose forwarding headers are believed.
type trustedProxies struct {
	all      bool // "*"
	networks []*net.IPNet
}

func compileTrustedProxies(patterns []string) trustedProxies {
	var proxies trustedProxies
	for _, pattern := range patterns {
		pattern = strings.TrimSpace(pattern)
		if pattern == "*" {
			proxies.all = true
		} else if ip := net.ParseIP(pattern); ip != nil {
			if short := ip.To4(); short != nil {
				ip = short
			}
			proxies.networks = append(proxies.networks, &net.IPNet{IP: ip, Mask: net.CIDRMask(len(ip)*8, len(ip)*8)})
		} else if _, network, err := net.ParseCIDR(pattern); err == nil {
			proxies.networks = append(proxies.networks, network)
		}
	}
	return proxies
}

func (t trustedProxies) trusts(address string) bool {
	if t.all {
		return true
	}
	ip := net.ParseIP(address)
	return ip != nil && slices.ContainsFunc(t.networks, func(network *net.IPNet) bool { return network.Contains(ip) })
}

// clientIP returns the nearest address in the forwarding headers that is not
// a trusted proxy, when the peer is one; otherwise the peer.
func (t trustedProxies) clientIP(request *stdhttp.Request, peer string) string {
	// Get allocates for a name that is not in canonical form ("X-Real-IP").
	forwarded, real := request.Header.Get("X-Forwarded-For"), request.Header.Get("X-Real-Ip")
	if forwarded == "" && real == "" || !t.trusts(peer) {
		return peer
	}
	var chain []string
	for value := range strings.SplitSeq(forwarded, ",") {
		if value = strings.TrimSpace(value); value != "" {
			chain = append(chain, requestPeerIP(value))
		}
	}
	if real = strings.TrimSpace(real); real != "" {
		chain = append(chain, requestPeerIP(real))
	}
	for _, address := range slices.Backward(chain) {
		if !t.trusts(address) {
			return address
		}
	}
	if len(chain) > 0 {
		return chain[0]
	}
	return peer
}

// secure reports whether the client used HTTPS, directly or through a
// trusted reverse proxy that sets X-Forwarded-Proto.
func (t trustedProxies) secure(request *stdhttp.Request, peer string) bool {
	if request.TLS != nil {
		return true
	}
	proto := request.Header.Get("X-Forwarded-Proto")
	if proto == "" || !t.trusts(peer) {
		return false
	}
	first, _, _ := strings.Cut(proto, ",")
	return strings.EqualFold(strings.TrimSpace(first), "https")
}
