package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	. "github.com/dubi-project/dubi-go/base"
)

func serveHost(t *testing.T, server *serverState, host string, header ...string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, "http://placeholder/", nil)
	request.Host = host
	for i := 0; i+1 < len(header); i += 2 {
		request.Header.Set(header[i], header[i+1])
	}
	response := httptest.NewRecorder()
	server.serveHTTP(response, request)
	return response
}

func TestSingleSiteServesEveryHost(t *testing.T) {
	server := newServerState(Config{}, nil)
	if err := server.register(map[string]Router{
		"admin.index": {Uri: "/", Action: func(ctx *Context) { ctx.Text("site=" + ctx.Site + " route=" + ctx.Name) }},
	}, nil, nil); err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{"example.com", "admin.example.com", "127.0.0.1:8080", "localhost"} {
		response := serveHost(t, server, host)
		// Without registered Sites a dotted name is just a route name.
		if response.Code != http.StatusOK || response.Body.String() != "site= route=admin.index" {
			t.Fatalf("%s: %d %q", host, response.Code, response.Body.String())
		}
	}
}

func TestSitesMatchHostLabels(t *testing.T) {
	sites := map[string]Site{
		"www":   {Default: true},
		"admin": {Aliases: []string{"manage"}},
		"api":   {},
	}
	server := newServerState(Config{}, sites)
	if err := server.register(map[string]Router{
		"*.index": {Uri: "/", Action: func(ctx *Context) { ctx.Text(ctx.Site) }},
	}, nil, nil); err != nil {
		t.Fatal(err)
	}
	for host, want := range map[string]string{
		"admin.example.com":      "admin",
		"admin.example.com.cn":   "admin",
		"ADMIN.Example.COM.":     "admin",
		"admin.example.com:8443": "admin",
		"manage.example.com":     "admin",
		"x.admin.example.com":    "admin",
		"api.admin.example.com":  "api", // the leftmost matching label wins
		"admin.localhost:8080":   "admin",
		"www.example.com":        "www",
		"example.com":            "www",
		"other.example.com":      "www",
		"localhost:8080":         "www",
		"127.0.0.1:8080":         "www",
		"[::1]:8080":             "www",
		"":                       "www",
	} {
		response := serveHost(t, server, host)
		if response.Code != http.StatusOK || response.Body.String() != want {
			t.Fatalf("host %q: %d %q, want %q", host, response.Code, response.Body.String(), want)
		}
	}
}

func TestSitesWithoutDefaultRejectUnknownHosts(t *testing.T) {
	server := newServerState(Config{}, map[string]Site{"admin": {}, "api": {}})
	if err := server.register(map[string]Router{
		"*.index": {Uri: "/", Action: func(ctx *Context) { ctx.Text(ctx.Site) }},
	}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if response := serveHost(t, server, "api.example.com"); response.Body.String() != "api" {
		t.Fatalf("api = %d %q", response.Code, response.Body.String())
	}
	for _, host := range []string{"example.com", "www.example.com", "127.0.0.1"} {
		if response := serveHost(t, server, host); response.Code != http.StatusNotFound {
			t.Fatalf("%s: status %d", host, response.Code)
		}
	}
}

func TestInvalidSitesAreRejected(t *testing.T) {
	for name, sites := range map[string]map[string]Site{
		"two defaults":   {"www": {Default: true}, "home": {Default: true}},
		"alias conflict": {"www": {}, "admin": {Aliases: []string{"www"}}},
		"dotted alias":   {"admin": {Aliases: []string{"admin.example.com"}}},
	} {
		if _, err := compileSiteHosts(sites); err == nil {
			t.Fatalf("%s accepted", name)
		}
	}
}

func TestRouteNamesSelectSites(t *testing.T) {
	server := newServerState(Config{}, map[string]Site{"www": {Default: true}, "admin": {}})
	for name, want := range map[string]string{
		"admin.users": "admin:users",
		"www.index":   "www:index",
		"about":       "www:about", // a route of no Site belongs to the Default Site
		"blog.index":  "www:blog.index",
		"*.health":    "admin,www:health",
	} {
		sites, route, err := server.routeSites(name, true)
		if err != nil || strings.Join(sites, ",")+":"+route != want {
			t.Fatalf("%s = %v %q %v, want %s", name, sites, route, err, want)
		}
	}
	// Filters and handlers of no Site apply to every Site.
	if sites, _, _ := server.routeSites("access", false); len(sites) != 1 || sites[0] != "" {
		t.Fatalf("global filter sites = %v", sites)
	}
	noDefault := newServerState(Config{}, map[string]Site{"admin": {}, "api": {}})
	if err := noDefault.register(map[string]Router{"about": {Uri: "/about"}}, nil, nil); err == nil {
		t.Fatal("a route without a Site was accepted without a Default Site")
	}
}

func TestSiteURLsFollowTheRequestHost(t *testing.T) {
	server := newServerState(Config{Port: 9000}, map[string]Site{"www": {Default: true}, "admin": {Aliases: []string{"manage"}}})
	if err := server.register(map[string]Router{
		"*.index": {Uri: "/", Action: func(ctx *Context) {
			ctx.Text(ctx.RouteUrl("www.index") + " " + ctx.RouteUrl("admin.index"))
		}},
	}, nil, nil); err != nil {
		t.Fatal(err)
	}
	for host, want := range map[string]string{
		"admin.example.com:8443": "http://www.example.com:8443/ http://admin.example.com:8443/",
		"manage.example.com":     "http://www.example.com/ http://manage.example.com/",
		"x.admin.example.com":    "http://x.www.example.com/ http://x.admin.example.com/",
		"example.com":            "http://example.com/ http://admin.example.com/",
		"www.example.com":        "http://www.example.com/ http://admin.example.com/",
		"127.0.0.1:9000":         "http://127.0.0.1:9000/ http://admin.localhost:9000/",
	} {
		response := serveHost(t, server, host)
		if response.Body.String() != want {
			t.Fatalf("host %q: %q, want %q", host, response.Body.String(), want)
		}
	}
}

func TestForwardedProtoFromTrustedProxyOnly(t *testing.T) {
	config, err := parseConfig(Map{})
	if err != nil {
		t.Fatal(err)
	}
	server := newServerState(config, nil)
	if err := server.register(map[string]Router{
		"index": {Uri: "/", Action: func(ctx *Context) { ctx.Text(ctx.RouteUrl("index") + " " + ctx.RemoteIP) }},
	}, nil, nil); err != nil {
		t.Fatal(err)
	}
	request := func(peer string) string {
		r := httptest.NewRequest(http.MethodGet, "http://example.com/", nil)
		r.RemoteAddr = peer
		r.Header.Set("X-Forwarded-Proto", "https")
		r.Header.Set("X-Forwarded-For", "203.0.113.9")
		response := httptest.NewRecorder()
		server.serveHTTP(response, r)
		return response.Body.String()
	}
	if got := request("127.0.0.1:5000"); got != "https://example.com/ 203.0.113.9" {
		t.Fatalf("from local proxy = %q", got)
	}
	if got := request("198.51.100.7:5000"); got != "http://example.com/ 198.51.100.7" {
		t.Fatalf("from untrusted peer = %q", got)
	}
}

func TestOnlySiteIsTheDefault(t *testing.T) {
	server := newServerState(Config{}, map[string]Site{"admin": {}})
	if err := server.register(map[string]Router{
		"admin.index": {Uri: "/", Action: func(ctx *Context) { ctx.Text(ctx.Site) }},
	}, nil, nil); err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{"admin.example.com", "localhost:9000", "10.0.0.5"} {
		if response := serveHost(t, server, host); response.Body.String() != "admin" {
			t.Fatalf("%s: %d %q", host, response.Code, response.Body.String())
		}
	}
}
