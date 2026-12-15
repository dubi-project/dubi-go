package web

import (
	"cmp"
	"fmt"
	"net"
	"net/url"
	"strings"

	. "github.com/dubi-project/dubi-go/base"
)

type routeInfo struct {
	name string
	uri  string
	site string
}

type routeRegistry struct {
	config Config
	hosts  siteHosts
	routes map[string]routeInfo
}

func newRouteRegistry(config Config, hosts siteHosts) *routeRegistry {
	return &routeRegistry{config: config, hosts: hosts, routes: make(map[string]routeInfo)}
}

func (r *routeRegistry) add(original, compiled, route, uri, site string) {
	info := routeInfo{name: route, uri: uri, site: site}
	keys := []string{original, compiled, route}
	if site != "" {
		// "*.index" registers "index" in every Site: each answers to its
		// own "<site>.index".
		keys = append([]string{site + "." + route}, keys...)
	}
	for _, key := range keys {
		r.addKey(strings.ToLower(strings.TrimSpace(key)), info)
	}
	// Method-specific expansion should still allow the base route name.
	if dot := strings.LastIndex(compiled, "."); dot > 0 {
		r.addKey(compiled[:dot], info)
	}
}

// addKey names a route; the first registration of a name keeps it.
func (r *routeRegistry) addKey(key string, info routeInfo) {
	if _, exists := r.routes[key]; key != "" && !exists {
		r.routes[key] = info
	}
}

func (r *routeRegistry) lookup(ctx *Context, name string, options Map) (routeInfo, bool) {
	name = strings.ToLower(cmp.Or(strings.TrimSpace(name), ctx.Name))
	if isAbsoluteURL(name) {
		return routeInfo{uri: name}, true
	}
	if ctx.Site != "" && !strings.Contains(name, ".") {
		if _, ok := r.routes[ctx.Site+"."+name]; ok {
			name = ctx.Site + "." + name
		}
	}
	if site, ok := options["[site]"].(string); ok && site != "" && !strings.Contains(name, ".") {
		name = strings.ToLower(site) + "." + name
	}
	info, ok := r.routes[name]
	return info, ok
}

func isAbsoluteURL(value string) bool {
	value = strings.ToLower(value)
	return strings.HasPrefix(value, "http://") || strings.HasPrefix(value, "https://")
}

func (r *routeRegistry) uri(ctx *Context, name string, values ...Map) string {
	if isAbsoluteURL(name) {
		return name
	}
	options, params, query := splitURLValues(values...)
	info, ok := r.lookup(ctx, name, options)
	if !ok {
		return name
	}
	path := expandRoutePath(info.uri, params)
	return addURLQuery(path, query)
}

func (r *routeRegistry) url(ctx *Context, name string, values ...Map) string {
	options, params, query := splitURLValues(values...)
	info, ok := r.lookup(ctx, name, options)
	if !ok {
		return name
	}
	if isAbsoluteURL(info.uri) {
		return info.uri
	}
	path := addURLQuery(expandRoutePath(info.uri, params), query)
	return r.siteURLForInfo(ctx, info, path, options)
}

func (r *routeRegistry) siteURL(ctx *Context, site, path string, options ...Map) string {
	var values Map
	if len(options) > 0 {
		values = options[0]
	}
	info := routeInfo{site: strings.ToLower(strings.TrimSpace(site))}
	return r.siteURLForInfo(ctx, info, path, values)
}

func (r *routeRegistry) siteURLForInfo(ctx *Context, info routeInfo, path string, options Map) string {
	scheme := "http"
	if ctx.secure || ctx.HTTP.Request != nil && ctx.HTTP.Request.TLS != nil {
		scheme = "https"
	}
	if value, ok := options["[ssl]"].(bool); ok && value {
		scheme = "https"
	}
	if value, ok := options["[socket]"].(bool); ok && value {
		if scheme == "https" {
			scheme = "wss"
		} else {
			scheme = "ws"
		}
	}
	host := cmp.Or(r.hostFor(ctx, info.site), "localhost")
	if path == "" {
		return scheme + "://" + host
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return scheme + "://" + host + path
}

// hostFor returns the host of a Site as seen by the client. The current
// Site keeps the request host. Another Site replaces the host label that
// selected the current Site, or is prepended when the Default Site answered:
// from admin.example.com, "www" is www.example.com; from example.com, "admin"
// is admin.example.com. The request port is kept. Without a request host the
// listener address is used, with the Site as a localhost subdomain.
func (r *routeRegistry) hostFor(ctx *Context, site string) string {
	if ctx.Host != "" {
		if site == "" || site == ctx.Site {
			return normalizeURLHost(ctx.Host)
		}
		if host := r.siteHost(ctx.Host, site); host != "" {
			return host
		}
	}
	host := r.config.Host
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "localhost"
	}
	if site != "" && net.ParseIP(host) == nil {
		host = site + "." + host
	}
	return addPort(host, cmp.Or(r.config.Port, DefaultPort))
}

func (r *routeRegistry) siteHost(rawHost, site string) string {
	labels := hostLabels(rawHost)
	if len(labels) == 0 {
		return ""
	}
	if _, index, _ := r.hosts.match(rawHost); index >= 0 {
		labels[index] = site
	} else {
		labels = append([]string{site}, labels...)
	}
	host := strings.Join(labels, ".")
	if _, port, err := net.SplitHostPort(strings.TrimSpace(rawHost)); err == nil {
		return net.JoinHostPort(host, port)
	}
	return host
}

func splitURLValues(values ...Map) (options, params, query Map) {
	options, params, query = Map{}, Map{}, Map{}
	if len(values) == 0 || values[0] == nil {
		return
	}
	for key, value := range values[0] {
		switch {
		case strings.HasPrefix(key, "[") && strings.HasSuffix(key, "]"):
			options[key] = value
		case strings.HasPrefix(key, "{") && strings.HasSuffix(key, "}"):
			params[strings.TrimSuffix(strings.TrimPrefix(key, "{"), "}")] = value
		default:
			if name, ok := strings.CutPrefix(key, "_"); ok {
				params[name] = value
			} else {
				query[key] = value
			}
		}
	}
	return
}

func expandRoutePath(pattern string, params Map) string {
	for key, value := range params {
		text := fmt.Sprint(value)
		pattern = strings.ReplaceAll(pattern, "{"+key+"}", url.PathEscape(text))
		pattern = strings.ReplaceAll(pattern, "{"+key+"...}", escapeMultiPath(text))
	}
	return pattern
}

func escapeMultiPath(value string) string {
	parts := strings.Split(value, "/")
	for index, part := range parts {
		parts[index] = url.PathEscape(part)
	}
	return strings.Join(parts, "/")
}

func addURLQuery(path string, values Map) string {
	if len(values) == 0 {
		return path
	}
	query := url.Values{}
	for key, value := range values {
		switch item := value.(type) {
		case []string:
			for _, part := range item {
				query.Add(key, part)
			}
		case []any:
			for _, part := range item {
				query.Add(key, fmt.Sprint(part))
			}
		default:
			query.Set(key, fmt.Sprint(value))
		}
	}
	separator := "?"
	if strings.Contains(path, "?") {
		separator = "&"
	}
	return path + separator + query.Encode()
}

func normalizeURLHost(host string) string {
	host = strings.TrimSpace(host)
	if parsed, port, err := net.SplitHostPort(host); err == nil {
		return net.JoinHostPort(parsed, port)
	}
	return strings.TrimSuffix(host, ".")
}

func addPort(host string, port int) string {
	if port == 0 || strings.Contains(host, ":") {
		return host
	}
	return fmt.Sprintf("%s:%d", host, port)
}
