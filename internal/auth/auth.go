// Package auth signs, verifies and revokes the framework's local Tokens:
// an HMAC-SHA256 signed JSON envelope, "dubi1.<payload>.<mac>".
package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	base "github.com/dubi-project/dubi-go/base"
)

const (
	tokenPrefix = "dubi1"
	// DefaultTTL is a Token's lifetime unless configured.
	DefaultTTL = 24 * time.Hour
	// DefaultCookie is the auth cookie name unless configured.
	DefaultCookie = "dubi_token"
)

var (
	ErrUnavailable = errors.New("dubi: auth is not available")
	ErrInvalid     = errors.New("dubi: invalid token")
	ErrExpired     = errors.New("dubi: token expired")
	ErrRevoked     = errors.New("dubi: token revoked")
	ErrIDRequired  = errors.New("dubi: token ID is required")
)

// Token is a signed authentication value.
type Token struct {
	ID      string
	Auth    bool
	Kind    string
	Payload base.Map
	Begin   int64
	Expires int64
}

type envelope struct {
	ID      string   `json:"id"`
	Auth    bool     `json:"auth"`
	Kind    string   `json:"kind,omitempty"`
	Payload base.Map `json:"payload,omitempty"`
	Begin   int64    `json:"begin"`
	Expires int64    `json:"expires"`
}

// Service holds the signing secret, the cookie name, the Token lifetime and
// the local revocation table.
type Service struct {
	mu      sync.RWMutex
	secret  []byte
	cookie  string
	ttl     time.Duration
	revoked map[string]int64
}

// New returns a Service with a random secret and the defaults.
func New() *Service {
	s := &Service{}
	s.Reset()
	return s
}

// Reset draws a new secret and restores the defaults.
func (s *Service) Reset() {
	s.mu.Lock()
	s.secret = newSecret()
	s.cookie = DefaultCookie
	s.ttl = DefaultTTL
	s.revoked = make(map[string]int64)
	s.mu.Unlock()
}

// Configure applies the auth section: secret (or key), cookie (or
// cookie_name), and ttl (or expire, expires) as a duration or seconds.
func (s *Service) Configure(section base.Map) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if value := strings.TrimSpace(fmt.Sprint(first(section, "secret", "key"))); value != "" && value != "<nil>" {
		s.secret = []byte(value)
	}
	if value := strings.TrimSpace(fmt.Sprint(first(section, "cookie", "cookie_name"))); value != "" && value != "<nil>" {
		s.cookie = value
	}
	if value, exists := firstOK(section, "ttl", "expire", "expires"); exists {
		if ttl, ok := duration(value); ok && ttl > 0 {
			s.ttl = ttl
		}
	}
}

// ClearRevoked empties the revocation table.
func (s *Service) ClearRevoked() {
	s.mu.Lock()
	clear(s.revoked)
	s.mu.Unlock()
}

// Cookie returns the auth cookie name.
func (s *Service) Cookie() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.cookie == "" {
		return DefaultCookie
	}
	return s.cookie
}

// TTL returns the Token lifetime.
func (s *Service) TTL() time.Duration {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.ttl <= 0 {
		return DefaultTTL
	}
	return s.ttl
}

// Issue signs value, filling a missing ID, Begin and Expires.
func (s *Service) Issue(value Token) (string, Token, error) {
	s.mu.RLock()
	secret := append([]byte(nil), s.secret...)
	ttl := s.ttl
	s.mu.RUnlock()
	if len(secret) == 0 {
		return "", Token{}, ErrUnavailable
	}
	now := time.Now().Unix()
	if value.ID == "" {
		value.ID = NewID()
	}
	if value.Begin == 0 {
		value.Begin = now
	}
	if value.Expires == 0 {
		value.Expires = now + int64(ttl/time.Second)
	}
	if value.Expires <= value.Begin {
		return "", Token{}, fmt.Errorf("dubi: token expiry must be after begin")
	}
	data, err := json.Marshal(envelope(value))
	if err != nil {
		return "", Token{}, fmt.Errorf("dubi: encode token: %w", err)
	}
	encoded := base64.RawURLEncoding.EncodeToString(data)
	return tokenPrefix + "." + encoded + "." + base64.RawURLEncoding.EncodeToString(mac(secret, encoded)), value, nil
}

// Verify checks the signature, the validity interval and revocation.
func (s *Service) Verify(value string) (Token, error) {
	s.mu.RLock()
	secret := append([]byte(nil), s.secret...)
	s.mu.RUnlock()
	if len(secret) == 0 {
		return Token{}, ErrUnavailable
	}
	parts := strings.Split(strings.TrimSpace(value), ".")
	if len(parts) != 3 || parts[0] != tokenPrefix || parts[1] == "" || parts[2] == "" {
		return Token{}, ErrInvalid
	}
	provided, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || !hmac.Equal(provided, mac(secret, parts[1])) {
		return Token{}, ErrInvalid
	}
	data, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return Token{}, ErrInvalid
	}
	var e envelope
	if err := json.Unmarshal(data, &e); err != nil || e.ID == "" || e.Begin <= 0 || e.Expires <= 0 {
		return Token{}, ErrInvalid
	}
	now := time.Now().Unix()
	if now < e.Begin || now >= e.Expires {
		return Token{}, ErrExpired
	}
	if s.isRevoked(e.ID, now) {
		return Token{}, ErrRevoked
	}
	return Token(e), nil
}

// Revoke revokes a Token ID until the Unix time expires; without one, for
// the Token lifetime.
func (s *Service) Revoke(id string, expires ...int64) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return ErrIDRequired
	}
	until := time.Now().Add(s.TTL()).Unix()
	if len(expires) > 0 {
		until = expires[0]
	}
	now := time.Now().Unix()
	if until <= now {
		return nil
	}
	s.mu.Lock()
	if s.revoked == nil {
		s.revoked = make(map[string]int64)
	}
	s.cleanLocked(now)
	s.revoked[id] = until
	s.mu.Unlock()
	return nil
}

func (s *Service) isRevoked(id string, now int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cleanLocked(now)
	expires, ok := s.revoked[id]
	return ok && expires > now
}

func (s *Service) cleanLocked(now int64) {
	for id, expires := range s.revoked {
		if expires <= now {
			delete(s.revoked, id)
		}
	}
}

// NewID returns a random Token ID.
func NewID() string {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		panic("dubi: cannot generate unique ID: " + err.Error())
	}
	return "tok-" + hex.EncodeToString(buf)
}

func mac(secret []byte, encoded string) []byte {
	h := hmac.New(sha256.New, secret)
	_, _ = h.Write([]byte(encoded))
	return h.Sum(nil)
}

func newSecret() []byte {
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		panic("dubi: cannot generate auth secret: " + err.Error())
	}
	return secret
}

func first(section base.Map, names ...string) any {
	value, _ := firstOK(section, names...)
	return value
}

func firstOK(section base.Map, names ...string) (any, bool) {
	for _, name := range names {
		for key, value := range section {
			if strings.EqualFold(strings.TrimSpace(key), name) {
				return value, true
			}
		}
	}
	return nil, false
}

func duration(value any) (time.Duration, bool) {
	switch item := value.(type) {
	case time.Duration:
		return item, true
	case int:
		return time.Duration(item) * time.Second, true
	case int64:
		return time.Duration(item) * time.Second, true
	case float64:
		return time.Duration(item * float64(time.Second)), true
	case string:
		parsed, err := time.ParseDuration(strings.TrimSpace(item))
		return parsed, err == nil
	default:
		return 0, false
	}
}
