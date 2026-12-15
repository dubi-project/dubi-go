package web

import (
	stdhttp "net/http"
	"strconv"
	"strings"

	. "github.com/dubi-project/dubi-go/base"
	"github.com/dubi-project/dubi-go/internal/config"
)

// corsPolicy is a Site's compiled cross section.
type corsPolicy struct {
	origins     []string // empty: any
	methods     string
	headers     string // empty: whatever the browser asks for
	maxAge      string // empty: not sent
	credentials bool
}

// compileCORSPolicy returns nil when the section does not enable CORS.
func compileCORSPolicy(cross Map) *corsPolicy {
	origins := config.Strings(firstPresent(cross, "origins", "origin"))
	methods := config.Strings(firstPresent(cross, "methods", "method"))
	headers := config.Strings(firstPresent(cross, "headers", "header"))
	if !config.Bool(cross["allow"]) && len(origins) == 0 && len(methods) == 0 && len(headers) == 0 {
		return nil
	}
	policy := &corsPolicy{
		origins: origins, methods: "GET, POST, PUT, PATCH, DELETE, OPTIONS", headers: strings.Join(headers, ", "),
		credentials: config.Bool(firstPresent(cross, "credentials", "credential")),
	}
	if len(methods) > 0 {
		policy.methods = strings.Join(methods, ", ")
	}
	if maxAge := config.Int64(firstPresent(cross, "maxage", "max_age")); maxAge > 0 {
		policy.maxAge = strconv.FormatInt(maxAge, 10)
	}
	return policy
}

// apply sets the CORS headers of an allowed origin. It answers a preflight
// itself and then returns true.
func (c *corsPolicy) apply(writer stdhttp.ResponseWriter, request *stdhttp.Request) bool {
	if c == nil {
		return false
	}
	origin := strings.TrimSpace(request.Header.Get("Origin"))
	if origin == "" || len(c.origins) > 0 && !corsOriginAllowed(origin, c.origins) {
		return false
	}
	header := writer.Header()
	header.Add("Vary", "Origin")
	if c.credentials || len(c.origins) > 0 {
		header.Set("Access-Control-Allow-Origin", origin)
	} else {
		header.Set("Access-Control-Allow-Origin", "*")
	}
	if c.credentials {
		header.Set("Access-Control-Allow-Credentials", "true")
	}
	header.Set("Access-Control-Allow-Methods", c.methods)
	headers := c.headers
	if headers == "" {
		headers = strings.Join(config.Strings(request.Header.Get("Access-Control-Request-Headers")), ", ")
	}
	if headers != "" {
		header.Set("Access-Control-Allow-Headers", headers)
	}
	if c.maxAge != "" {
		header.Set("Access-Control-Max-Age", c.maxAge)
	}
	if request.Method != stdhttp.MethodOptions {
		return false
	}
	writer.WriteHeader(stdhttp.StatusNoContent)
	return true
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
