package dubi

import (
	"context"
	"log/slog"
	"strconv"
	"time"

	. "github.com/dubi-project/dubi-go/base"
)

// Context is the context of one DUBI request: its identity, trace, caller
// Token, language and outcome, and the entry to every DUBI capability: the
// Cache and Log modules, the BUS and Methods. It implements context.Context, so it can be
// passed to any Go API that takes one.
//
// Method and Service actions receive a Context whose Name, Config, Settings,
// Input and Args describe that call; calls made from it share the request.
// Protocol contexts such as web.Context embed it. Do not copy a Context.
type Context struct {
	*request
	// own holds the request of a Context that starts one, so a pooled
	// Context needs no separate allocation.
	own request

	Name     string // the Method or Service being called
	Config   any    // its registration
	Settings Map    // its settings, with call overrides applied
	Input    Map    // the raw input
	Args     Map    // Input after the Method's Args definition

	Cache Cache // the Cache module, bound to this request
	Log   Log   // the Log module, bound to this request

	logger *slog.Logger // built on first use by Log.Logger
}

// request is the state shared by every Context of one request.
type request struct {
	ctx context.Context

	id        string
	traceID   string
	spanID    string
	language  string
	timezone  *time.Location
	token     string
	verified  bool
	tokenData Token
	result    Res
	attempt   int
	// writeScope separates write request IDs of a copy that keeps its
	// parent's request ID (a synchronous BUS call); writes counts them.
	writeScope string
	writes     uint64
}

// NewContext starts a request under parent, with a new request ID. A nil
// parent means context.Background().
func NewContext(parent context.Context) *Context {
	return (&Context{}).Reset(parent)
}

// Reset starts a new request in this Context, reusing its allocation. Entry
// modules that pool their request context call it once per request.
func (m *Context) Reset(ctx context.Context) *Context {
	if m == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	m.own = request{ctx: ctx, id: newRequestID(), timezone: time.Local}
	m.request = &m.own
	m.Name, m.Config, m.Settings, m.Input, m.Args = "", nil, nil, nil, nil
	m.logger = nil
	return m.bind()
}

// bind points the module fields at this Context. Every constructor calls it.
func (m *Context) bind() *Context {
	m.Cache = Cache{CacheBase{m: m}}
	m.Log = Log{LogBase{m: m}}
	return m
}

// call returns a Context for one Method or Service call in this request.
func (m *Context) call(name string, config any, settings, input, args Map) *Context {
	return (&Context{request: m.request, Name: name, Config: config, Settings: settings, Input: input, Args: args}).bind()
}

// nextWriteID returns a new DUBI request ID for one logical write. Retries of
// that write reuse it; it is never regenerated for the same operation.
func (m *Context) nextWriteID() string {
	m.writes++
	id := m.Id()
	if m.writeScope != "" {
		id += "-" + m.writeScope
	}
	return id + "." + strconv.FormatUint(m.writes, 36)
}

// writeIDFor returns a write request ID derived from m's request, or a new
// one outside any request.
func writeIDFor(m *Context) string {
	if m == nil || m.request == nil {
		return newRequestID()
	}
	return m.nextWriteID()
}

// WithContext replaces the Go context the request runs under.
func (m *Context) WithContext(ctx context.Context) *Context {
	if ctx == nil {
		ctx = context.Background()
	}
	m.ctx = ctx
	return m
}

// std returns the Go context the request runs under.
func (m *Context) std() context.Context {
	if m == nil || m.request == nil || m.ctx == nil {
		return context.Background()
	}
	return m.ctx
}

// Deadline, Done, Err and Value implement context.Context.
func (m *Context) Deadline() (time.Time, bool) { return m.std().Deadline() }
func (m *Context) Done() <-chan struct{}       { return m.std().Done() }
func (m *Context) Err() error                  { return m.std().Err() }
func (m *Context) Value(key any) any           { return m.std().Value(key) }

// Id returns the immutable request ID.
func (m *Context) Id() string {
	if m == nil {
		return ""
	}
	if m.id == "" {
		m.id = newRequestID()
	}
	return m.id
}

func (m *Context) TraceId(value ...string) string {
	if len(value) > 0 {
		m.traceID = value[0]
	}
	return m.traceID
}

func (m *Context) SpanId(value ...string) string {
	if len(value) > 0 {
		m.spanID = value[0]
	}
	return m.spanID
}

func (m *Context) Language(value ...string) string {
	if len(value) > 0 {
		m.language = value[0]
	}
	return m.language
}

func (m *Context) Timezone(value ...*time.Location) *time.Location {
	if len(value) > 0 && value[0] != nil {
		m.timezone = value[0]
	}
	if m.timezone == nil {
		return time.Local
	}
	return m.timezone
}

func (m *Context) Token(value ...string) string {
	if len(value) > 0 {
		m.token = value[0]
		m.verified = false
		m.tokenData = Token{}
	}
	return m.token
}

// SignToken signs a Token using the process auth service and records it as the
// current verified Token when successful.
func (m *Context) SignToken(value Token) (string, error) {
	encoded, issued, err := proc().issueToken(value)
	if err != nil {
		return "", err
	}
	m.token = encoded
	m.tokenData = issued
	m.verified = true
	return encoded, nil
}

// VerifyToken verifies and records a raw Token on this Context.
func (m *Context) VerifyToken(value string) (Token, error) {
	token, err := VerifyToken(value)
	m.token = value
	m.tokenData = Token{}
	m.verified = false
	if err != nil {
		return Token{}, err
	}
	m.tokenData = token
	m.verified = true
	return token, nil
}

// Auth issues an authenticated Token. Protocol-specific contexts can add
// their route Kind before calling SignToken; the base Context leaves Kind empty.
func (m *Context) Auth(payload ...Map) string {
	var value Map
	if len(payload) > 0 {
		value = payload[0]
	}
	token, err := m.SignToken(Token{Auth: true, Payload: value})
	if err != nil {
		m.result = ErrorResult(err)
		return ""
	}
	return token
}

// Signed reports whether the current Token passed signature, expiry, and
// revocation checks.
func (m *Context) Signed() bool { return m != nil && m.verified }

// Authed reports whether the current Token is valid and authenticated.
func (m *Context) Authed() bool { return m.Signed() && m.tokenData.Auth }

// Kind returns the current verified Token's identity kind.
func (m *Context) Kind() string {
	if m == nil || !m.verified {
		return ""
	}
	return m.tokenData.Kind
}

// Payload returns a copy of the current verified Token payload.
func (m *Context) Payload() Map {
	if m == nil || !m.verified {
		return nil
	}
	return m.tokenData.Payload.Clone()
}

// TokenData returns a copy of the current verified Token.
func (m *Context) TokenData() Token {
	if m == nil || !m.verified {
		return Token{}
	}
	value := m.tokenData
	value.Payload = value.Payload.Clone()
	return value
}

// RevokeToken revokes a Token ID. The optional expiry bounds the local
// revocation record's lifetime.
func (m *Context) RevokeToken(id string, expires ...int64) error {
	return RevokeToken(id, expires...)
}

// RevokeCurrentToken revokes the Token currently attached to this Context.
func (m *Context) RevokeCurrentToken() error {
	if m == nil || !m.verified || m.tokenData.ID == "" {
		return ErrTokenIDRequired
	}
	return RevokeToken(m.tokenData.ID, m.tokenData.Expires)
}

// String resolves a status or language key using the process language catalog.
// Context-specific language selection is taken from Context.Language().
func (m *Context) String(key string, args ...Any) string {
	language := ""
	if m != nil {
		language = m.Language()
	}
	return String(language, key, args...)
}

// StatusCode returns the process status code for a status key.
func (m *Context) StatusCode(key string, defaults ...int) int {
	return StatusCode(key, defaults...)
}

// Mimetype resolves a MIME type using the process catalog.
func (m *Context) Mimetype(ext string, defaults ...string) string {
	return Mimetype(ext, defaults...)
}

// Encode uses a codec registered in the process registry.
func (m *Context) Encode(name string, value Any) (Any, error) {
	return Encode(name, value)
}

// Decode uses a codec registered in the process registry.
func (m *Context) Decode(name string, data Any, target Any) (Any, error) {
	return Decode(name, data, target)
}

// Marshal encodes a value with a codec registered in the process registry.
func (m *Context) Marshal(name string, value Any) ([]byte, error) {
	return Marshal(name, value)
}

// Unmarshal decodes bytes with a codec registered in the process registry.
func (m *Context) Unmarshal(name string, data []byte, target Any) error {
	return Unmarshal(name, data, target)
}

// Mapping validates and converts values using the process basic catalog.
func (m *Context) Mapping(config Vars, data Map, values ...Map) (Map, Res) {
	return Mapping(config, data, values...)
}

func (m *Context) Result(value ...Res) Res {
	if len(value) > 0 {
		m.result = value[0]
	}
	return m.result
}

// Invoke calls a Method or Service through the process registry.
func (m *Context) Invoke(name string, values ...Map) Map {
	var value Map
	if len(values) > 0 {
		value = values[0]
	}
	data, result := invokeRuntime(m, name, value, false)
	m.result = result
	return data
}

// Execute calls a local Method only.
func (m *Context) Execute(name string, values ...Map) Map {
	var value Map
	if len(values) > 0 {
		value = values[0]
	}
	data, result := invokeRuntime(m, name, value, true)
	m.result = result
	return data
}

func (m *Context) InvokeOK(name string, values ...Map) bool {
	m.Invoke(name, values...)
	return m.result == nil || m.result.OK()
}

func (m *Context) InvokeFail(name string, values ...Map) bool {
	return !m.InvokeOK(name, values...)
}
