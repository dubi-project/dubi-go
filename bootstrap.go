package dubi

import (
	"os"
	"strings"
)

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

func WithEndpoint(endpoint string) RuntimeOption {
	return func(rt *Runtime) {
		if endpoint = strings.TrimSpace(endpoint); endpoint != "" {
			rt.bootstrap.Endpoints = []string{endpoint}
		}
	}
}

func WithEndpoints(endpoints ...string) RuntimeOption {
	return func(rt *Runtime) {
		rt.bootstrap.Endpoints = cleanEndpoints(endpoints)
	}
}

func WithToken(token string) RuntimeOption {
	return func(rt *Runtime) { rt.bootstrap.Token = strings.TrimSpace(token) }
}

// defaultBootstrap reads --dubi-endpoint/--dubi-token or DUBI_ENDPOINT /
// DUBI_TOKEN. A comma-separated endpoint list is accepted.
func defaultBootstrap() Bootstrap {
	return parseBootstrap(os.Args[1:], os.Getenv, os.ReadFile)
}

func parseBootstrap(args []string, getenv func(string) string, readFile func(string) ([]byte, error)) Bootstrap {
	value := func(flag, env string) string {
		if v, ok := commandValue(args, flag); ok {
			return strings.TrimSpace(v)
		}
		return strings.TrimSpace(getenv(env))
	}
	b := Bootstrap{
		Endpoints: cleanEndpoints([]string{value("dubi-endpoint", "DUBI_ENDPOINT")}),
		Token:     value("dubi-token", "DUBI_TOKEN"),
	}
	if ca := value("dubi-ca", "DUBI_CA"); ca != "" {
		if strings.HasPrefix(ca, "-----BEGIN") {
			b.CA = []byte(ca)
		} else if data, err := readFile(ca); err != nil {
			b.caErr = err
		} else {
			b.CA = data
		}
	}
	return b
}

func cleanEndpoints(values []string) []string {
	result := make([]string, 0, len(values))
	for _, value := range values {
		for _, endpoint := range strings.Split(value, ",") {
			if endpoint = strings.TrimSpace(endpoint); endpoint != "" {
				result = append(result, endpoint)
			}
		}
	}
	return result
}
