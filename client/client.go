// Package client is the DUBI SDK for Go: a standalone client for the DUBI
// public API (/v1) on the API Gateway. It does not depend on the dubi
// application framework and can be used by any Go program.
//
// An endpoint and a Tenant Token are all it needs; the Tenant is the one the
// Token is bound to:
//
//	c, err := client.FromEnv() // DUBI_ENDPOINT, DUBI_TOKEN
//	entry, err := c.Cache().Get(ctx, "user:1")
//
// Every write carries a request ID that is kept, with the same bytes, across
// automatic retries. A write that may have committed fails with an error
// matching ErrUncertain; Resend repeats it safely.
package client

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Options configures a Client. Only Endpoints and Token are required.
type Options struct {
	// Endpoints are API Gateway origins, tried in rotation. A bare host:port
	// means https.
	Endpoints []string
	// Token is a Tenant application Token.
	Token string
	// CA optionally pins the cluster API CA (PEM). Empty uses system roots.
	CA []byte
	// HTTPClient replaces the transport, mainly for tests. Redirects are
	// always refused regardless of its CheckRedirect.
	HTTPClient  *http.Client
	MaxAttempts int           // per call, default 3
	RetryDelay  time.Duration // default 250ms, doubled per attempt, at most 10s
	// RandomRequestIDs generates write request IDs locally at random instead
	// of from leased cluster IDs. NextID still leases. Mainly for tests.
	RandomRequestIDs bool
}

// Client is safe for concurrent use.
type Client struct {
	endpoints []string
	token     string
	http      *http.Client
	attempts  int
	delay     time.Duration
	next      atomic.Uint32

	mu         sync.Mutex
	cachebases map[string]string // Cachebase key -> ID

	ids       idPool
	randomIDs bool
}

// New validates o and returns a Client. It does not contact the server; call
// Me to verify the endpoint and Token.
func New(o Options) (*Client, error) {
	if o.Token == "" || strings.ContainsAny(o.Token, "\r\n \t") {
		return nil, invalid("a Tenant Token is required")
	}
	endpoints := make([]string, 0, len(o.Endpoints))
	for _, value := range o.Endpoints {
		for raw := range strings.SplitSeq(value, ",") {
			if raw = strings.TrimSpace(raw); raw == "" {
				continue
			}
			endpoint, err := normalizeEndpoint(raw)
			if err != nil {
				return nil, err
			}
			endpoints = append(endpoints, endpoint)
		}
	}
	if len(endpoints) == 0 {
		return nil, invalid("an endpoint is required")
	}
	if o.MaxAttempts == 0 {
		o.MaxAttempts = 3
	}
	if o.RetryDelay == 0 {
		o.RetryDelay = 250 * time.Millisecond
	}
	if o.MaxAttempts < 1 || o.MaxAttempts > 10 || o.RetryDelay < 0 || o.RetryDelay > 10*time.Second {
		return nil, invalid("MaxAttempts must be 1-10 and RetryDelay 0-10s")
	}
	var h http.Client
	if o.HTTPClient != nil {
		h = *o.HTTPClient
	} else {
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
		if len(o.CA) > 0 {
			pool := x509.NewCertPool()
			if !pool.AppendCertsFromPEM(o.CA) {
				return nil, invalid("CA is not a PEM certificate")
			}
			transport.TLSClientConfig.RootCAs = pool
		}
		h.Transport = transport
	}
	// Never forward credentials or a write through a redirect.
	h.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Client{endpoints: endpoints, token: o.Token, http: &h, attempts: o.MaxAttempts, delay: o.RetryDelay, cachebases: map[string]string{}, randomIDs: o.RandomRequestIDs}, nil
}

// FromEnv builds a Client from DUBI_ENDPOINT (comma-separated list allowed)
// and DUBI_TOKEN. DUBI_CA, a PEM file path or PEM text, optionally pins a
// private cluster CA.
func FromEnv() (*Client, error) {
	o := Options{Endpoints: []string{os.Getenv("DUBI_ENDPOINT")}, Token: strings.TrimSpace(os.Getenv("DUBI_TOKEN"))}
	if ca := strings.TrimSpace(os.Getenv("DUBI_CA")); ca != "" {
		if strings.HasPrefix(ca, "-----BEGIN") {
			o.CA = []byte(ca)
		} else {
			data, err := os.ReadFile(ca)
			if err != nil {
				return nil, fmt.Errorf("dubi: read DUBI_CA: %w", err)
			}
			o.CA = data
		}
	}
	return New(o)
}

func normalizeEndpoint(raw string) (string, error) {
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return "", invalid(fmt.Sprintf("endpoint %q must be an origin such as https://host:7714", raw))
	}
	return u.Scheme + "://" + u.Host, nil
}

// Endpoints returns the normalized endpoint list.
func (c *Client) Endpoints() []string { return append([]string(nil), c.endpoints...) }

// Identity is the Tenant and credential behind the Token.
type Identity struct {
	TenantID     string `json:"tenant_id"`
	CredentialID string `json:"credential_id"`
}

// Me returns the Token's identity. It is the cheapest way to verify a
// connection.
func (c *Client) Me(ctx context.Context) (Identity, error) {
	return readCall(ctx, c, Request{Method: "GET", Path: "/v1/me"}, func(id Identity) (Identity, error) {
		if id.TenantID == "" {
			return id, &Error{Code: CodeUnavailable, Message: "identity response has no tenant"}
		}
		return id, nil
	})
}

// NewRequestID returns a fresh request ID for one logical write.
func NewRequestID() string {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		panic("dubi: cannot generate request ID: " + err.Error())
	}
	return "r-" + hex.EncodeToString(buf)
}

// ValidRequestID reports whether id is a valid request ID: 1-128 bytes of
// ASCII letters, digits, '_', '.' or '-', starting with a letter or digit.
func ValidRequestID(id string) bool {
	if len(id) == 0 || len(id) > 128 {
		return false
	}
	for i := range len(id) {
		c := id[i]
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' {
			continue
		}
		if i == 0 || c != '_' && c != '.' && c != '-' {
			return false
		}
	}
	return true
}
