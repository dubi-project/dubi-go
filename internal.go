package dubi

import (
	"fmt"
	"time"

	base "github.com/dubi-project/dubi-go/base"
	"github.com/dubi-project/dubi-go/internal/auth"
	"github.com/dubi-project/dubi-go/internal/basic"
	"github.com/dubi-project/dubi-go/internal/codec"
	"github.com/dubi-project/dubi-go/internal/config"
	"github.com/dubi-project/dubi-go/internal/mapping"
)

// This file is the public face of the internal packages (basic, codec, auth,
// mapping): their types under public names, the modules that mount them, and
// the functions applications call. The implementations live in internal/.
type (
	// Type describes a named value type used by Mapping.
	Type = basic.Type
	// Types groups named type definitions for bulk registration.
	Types = basic.Types
	// Status is the internal code assigned to one result status key.
	Status = basic.Status
	// Statuses is the status key to internal code catalog.
	Statuses = basic.Statuses
	// Language contains a language's accepted request tags and translated text.
	Language = basic.Language
	// Mime maps a file extension to one or more MIME values.
	Mime = basic.Mime
	// Mimes groups extensions with their MIME types for bulk registration.
	Mimes = basic.Mimes
	// Regular is a set of alternative regular expressions for a named pattern.
	Regular = basic.Regular
	// Regulars groups named regular expressions for bulk registration.
	Regulars = basic.Regulars
	// Codec is a named encoder and decoder, registered like any component.
	Codec = codec.Codec
	// Codecs groups named codecs for bulk registration.
	Codecs = codec.Codecs
	// Token is the framework's signed authentication value; Payload stays
	// dynamic so application identity data needs no generic type.
	Token = auth.Token
	// MappingPlan is a compiled Vars definition, safe for concurrent use as
	// long as the definition is not changed after PrepareMapping.
	MappingPlan = mapping.Plan
)

// basicModule mounts the basic catalogs as a process module.
type basicModule struct{ *basic.Registry }

var basics = &basicModule{basic.New()}

func init() { Mount(basics) }

func (b *basicModule) Register(name string, value any) {
	switch item := value.(type) {
	case Type:
		b.RegisterType(name, item)
	case *Type:
		if item != nil {
			b.RegisterType(name, *item)
		}
	case Language:
		b.RegisterLanguage(name, item)
	case *Language:
		if item != nil {
			b.RegisterLanguage(name, *item)
		}
	case Mime:
		b.RegisterMime(name, item)
	case Regular:
		b.RegisterRegular(name, item)
	case Status:
		b.RegisterStatus(name, item)
	case Statuses:
		for key, code := range item {
			b.RegisterStatus(key, code)
		}
	}
}

func (*basicModule) Config(base.Map) error  { return nil }
func (b *basicModule) Setup(*Context) error { return b.Compile() }
func (*basicModule) Open(*Context) error    { return nil }
func (*basicModule) Start(*Context) error   { return nil }
func (*basicModule) Stop(*Context) error    { return nil }
func (*basicModule) Close(*Context) error   { return nil }

// registerStatus defines a status and its default text (see Result).
func registerStatus(key string, code Status, text string) {
	basics.DefineStatus(key, code, text)
}

// Mapping validates and converts data according to base.Vars.
func (rt *process) Mapping(config base.Vars, data base.Map, values ...base.Map) (base.Map, base.Res) {
	return rt.ApplyMapping(rt.PrepareMapping(config), data, values...)
}

// PrepareMapping compiles a dynamic mapping definition for repeated use.
// Mapping remains available for one-off definitions and keeps the flexible
// map-based API used by application code.
func (rt *process) PrepareMapping(config base.Vars) *MappingPlan {
	return mapping.Compile(config)
}

// ApplyMapping applies a prepared mapping plan. A nil plan falls back to the
// ordinary dynamic Mapping path so callers can keep optional definitions
// simple.
func (rt *process) ApplyMapping(plan *MappingPlan, data base.Map, values ...base.Map) (base.Map, base.Res) {
	if plan == nil {
		plan = mapping.Compile(nil)
	}
	out := base.Map{}
	if len(values) > 0 && values[0] != nil {
		out = values[0]
	}
	out, failure := plan.Apply(basicEnv{}, data, out)
	if failure != nil {
		return out, mappingError(failure.Custom, failure.Code, failure.Message)
	}
	return out, nil
}

// Mapping uses the process's basic type registry.
func Mapping(config base.Vars, data base.Map, values ...base.Map) (base.Map, base.Res) {
	return proc().Mapping(config, data, values...)
}

// basicEnv gives the mapping engine the registered types and codecs.
type basicEnv struct{}

func (basicEnv) Type(name string) (func(base.Any, base.Var) bool, func(base.Any, base.Var) base.Any, bool) {
	item, ok := basics.Type(name)
	return item.Valid, item.Value, ok
}

func (basicEnv) Decode(name string, value any) (any, error) { return codecs.Decode(name, value, nil) }
func (basicEnv) Encode(name string, value any) (any, error) { return codecs.Encode(name, value) }

func mappingError(custom any, code int, fallback string) base.Res {
	switch value := custom.(type) {
	case base.Res:
		return value
	case error:
		return ErrorResult(value)
	case string:
		return ResultOf(code, value)
	default:
		return ResultOf(code, fallback)
	}
}

func (rt *process) Mimetype(ext string, defaults ...string) string {
	return basics.Mimetype(ext, defaults...)
}

// Mimetype returns the MIME type registered for a file extension.
func Mimetype(ext string, defaults ...string) string {
	return proc().Mimetype(ext, defaults...)
}

// Expressions returns a copy of a named regular's expressions, or defaults.
func Expressions(name string, defaults ...string) []string {
	return basics.Expressions(name, defaults...)
}

// Match reports whether any expression registered under name matches value.
func Match(name, value string) bool { return basics.Match(name, value) }

// StatusCode returns the internal code registered for a status key.
func (rt *process) StatusCode(key string, defaults ...int) int {
	return basics.StatusCode(key, defaults...)
}

func StatusCode(key string, defaults ...int) int {
	return proc().StatusCode(key, defaults...)
}

// Languages returns the registered languages.
func Languages() map[string]Language { return proc().Languages() }

func (rt *process) Languages() map[string]Language {
	return basics.Languages()
}

// DetectLanguage selects the first registered language accepted by a header.
func (rt *process) DetectLanguage(header string, fallback ...string) string {
	return basics.DetectLanguage(header, fallback...)
}

// String resolves one registered translation key.
func (rt *process) String(language, key string, args ...base.Any) string {
	return basics.Text(language, key, args...)
}

func String(language, key string, args ...base.Any) string {
	return proc().String(language, key, args...)
}

// Codecs.

// codecModule mounts the codec registry as a process module.
type codecModule struct{ *codec.Registry }

var codecs = &codecModule{codec.New()}

func init() { Mount(codecs) }

func (c *codecModule) Register(name string, value any) {
	switch item := value.(type) {
	case Codec:
		c.Registry.Register(name, item)
	case *Codec:
		if item != nil {
			c.Registry.Register(name, *item)
		}
	}
}

func (*codecModule) Config(base.Map) error { return nil }
func (*codecModule) Setup(*Context) error  { return nil }
func (*codecModule) Open(*Context) error   { return nil }
func (*codecModule) Start(*Context) error  { return nil }
func (*codecModule) Stop(*Context) error   { return nil }
func (*codecModule) Close(*Context) error  { return nil }

func (rt *process) Encode(name string, value base.Any) (base.Any, error) {
	return codecs.Encode(name, value)
}

func (rt *process) Decode(name string, data base.Any, target base.Any) (base.Any, error) {
	return codecs.Decode(name, data, target)
}

func (rt *process) Marshal(name string, value base.Any) ([]byte, error) {
	encoded, err := rt.Encode(name, value)
	if err != nil {
		return nil, err
	}
	if result, ok := encoded.([]byte); ok {
		return result, nil
	}
	return nil, fmt.Errorf("dubi: codec %q returned %T, want []byte", name, encoded)
}

func (rt *process) Unmarshal(name string, data []byte, target base.Any) error {
	_, err := rt.Decode(name, data, target)
	return err
}

func Encode(name string, value base.Any) (base.Any, error) {
	return proc().Encode(name, value)
}

func Decode(name string, data base.Any, target base.Any) (base.Any, error) {
	return proc().Decode(name, data, target)
}

func Marshal(name string, value base.Any) ([]byte, error) {
	return proc().Marshal(name, value)
}

func Unmarshal(name string, data []byte, target base.Any) error {
	return proc().Unmarshal(name, data, target)
}

// Tokens.

var (
	// ErrAuthUnavailable means the process has not completed Setup yet or does
	// not contain the built-in auth module.
	ErrAuthUnavailable = auth.ErrUnavailable
	// ErrTokenInvalid means the token is malformed or its signature is invalid.
	ErrTokenInvalid = auth.ErrInvalid
	// ErrTokenExpired means the token is outside its validity interval.
	ErrTokenExpired = auth.ErrExpired
	// ErrTokenRevoked means the token ID has been revoked.
	ErrTokenRevoked = auth.ErrRevoked
	// ErrTokenIDRequired means a revocation request did not contain an ID.
	ErrTokenIDRequired = auth.ErrIDRequired
)

// authModule mounts the local Token service as a process module. A later
// Dubi-backed implementation can keep the same process and Context API.
type authModule struct{ *auth.Service }

var tokens = &authModule{auth.New()}

func init() { Mount(tokens) }

func (a *authModule) Config(global base.Map) error {
	if section, ok := config.Section(global["auth"]); ok {
		a.Configure(section)
	}
	return nil
}

func (*authModule) Register(string, any)   {}
func (*authModule) Setup(*Context) error   { return nil }
func (*authModule) Open(*Context) error    { return nil }
func (*authModule) Start(*Context) error   { return nil }
func (*authModule) Stop(*Context) error    { return nil }
func (a *authModule) Close(*Context) error { a.ClearRevoked(); return nil }

// NewTokenID creates a random identifier suitable for a Token ID or a
// revocation key.
func NewTokenID() string { return auth.NewID() }

func (rt *process) issueToken(value Token) (string, Token, error) {
	return tokens.Issue(value)
}

// SignToken signs a Token using the process auth service.
func (rt *process) SignToken(value Token) (string, error) {
	result, _, err := rt.issueToken(value)
	return result, err
}

// VerifyToken verifies a Token and checks its local revocation table.
func (rt *process) VerifyToken(value string) (Token, error) {
	return tokens.Verify(value)
}

// RevokeToken revokes a Token ID until the supplied Unix expiry. When no
// expiry is supplied, the process default token lifetime is used.
func (rt *process) RevokeToken(id string, expires ...int64) error {
	return tokens.Revoke(id, expires...)
}

// AuthCookieName returns the configured local auth cookie name.
func (rt *process) AuthCookieName() string { return tokens.Cookie() }

// AuthTTL returns the configured local Token lifetime.
func (rt *process) AuthTTL() time.Duration { return tokens.TTL() }

// SignToken signs a Token using the process auth service.
func SignToken(value Token) (string, error) { return proc().SignToken(value) }

// VerifyToken verifies a Token using the process auth service.
func VerifyToken(value string) (Token, error) { return proc().VerifyToken(value) }

// RevokeToken revokes a Token ID on the process auth service.
func RevokeToken(id string, expires ...int64) error {
	return proc().RevokeToken(id, expires...)
}
