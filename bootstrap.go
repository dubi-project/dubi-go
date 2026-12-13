package dubi

import (
	"os"
	"strings"

	"github.com/dubi-project/dubi-go/internal/config"
)

// DefaultEndpoint is used when a Token is given without an endpoint: the API
// Gateway of a development node on this machine (dubi dev).
const DefaultEndpoint = "http://127.0.0.1:7714"

// Bootstrap is everything a process needs before it reaches DUBI. Zero
// configuration means only an endpoint and a Token; the Tenant, resources and
// application settings all come from DUBI itself.
type Bootstrap struct {
	Endpoints []string
	Token     string
	// CA optionally pins the cluster API CA (PEM). It is a stopgap until the
	// Token carries the CA fingerprint (ADR-0020 §5); leave it empty when the
	// endpoint has a publicly trusted certificate.
	CA []byte
	// caErr keeps an unreadable DUBI_CA so connecting fails loudly instead of
	// silently falling back to system roots.
	caErr error
}

func WithEndpoint(endpoint string) Option {
	return func(rt *process) {
		if endpoint = strings.TrimSpace(endpoint); endpoint != "" {
			rt.bootstrap.Endpoints = []string{endpoint}
		}
	}
}

func WithEndpoints(endpoints ...string) Option {
	return func(rt *process) {
		rt.bootstrap.Endpoints = config.SplitList(endpoints)
	}
}

func WithToken(token string) Option {
	return func(rt *process) { rt.bootstrap.Token = strings.TrimSpace(token) }
}

// defaultBootstrap reads --dubi-endpoint/--dubi-token or DUBI_ENDPOINT /
// DUBI_TOKEN. A comma-separated endpoint list is accepted; without one,
// connecting uses DefaultEndpoint.
func defaultBootstrap() Bootstrap {
	return parseBootstrap(os.Args[1:], os.Getenv, os.ReadFile)
}

func parseBootstrap(args []string, getenv func(string) string, readFile func(string) ([]byte, error)) Bootstrap {
	c := config.ParseConnection(args, getenv, readFile)
	return Bootstrap{Endpoints: c.Endpoints, Token: c.Token, CA: c.CA, caErr: c.CAErr}
}

// endpoints returns the configured endpoints, or DefaultEndpoint.
func (b Bootstrap) endpoints() []string {
	if len(b.Endpoints) == 0 {
		return []string{DefaultEndpoint}
	}
	return append([]string(nil), b.Endpoints...)
}
