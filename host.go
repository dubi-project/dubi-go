package dubi

import (
	"time"

	. "github.com/dubi-project/dubi-go/base"
)

// Host is the narrow communication surface given to a mounted module. It
// lets a module package interact with the host package without creating an
// import cycle in the opposite direction.
type Host interface {
	RegisterLocal(name string, value any)
	Lookup(name string) (any, bool)
	Toggle(name string, values ...Map)
	SyncToggle(name string, values ...Map)

	// LookupScope finds a registration by component scope and logical name.
	LookupScope(scope, name string) (any, bool)
	// Entries returns the Profile-selected registrations; AllEntries returns
	// every registration.
	Entries() []Entry
	AllEntries() []Entry

	// PrepareMapping compiles a dynamic mapping definition. Plans are safe to
	// reuse for concurrent requests. An empty definition has no plan (nil).
	PrepareMapping(config Vars) *MappingPlan
	// ApplyMapping applies a prepared plan.
	ApplyMapping(plan *MappingPlan, data Map, values ...Map) (Map, Res)

	// AuthCookieName and AuthTTL are the configured auth cookie name and local
	// Token lifetime.
	AuthCookieName() string
	AuthTTL() time.Duration
	// DetectLanguage resolves an Accept-Language header against the process
	// language catalog.
	DetectLanguage(header string, fallback ...string) string
}

type moduleHost struct{}

func (moduleHost) RegisterLocal(name string, value any)  { Register(name, value) }
func (moduleHost) Lookup(name string) (any, bool)        { return Lookup(name) }
func (moduleHost) Toggle(name string, values ...Map)     { Toggle(name, values...) }
func (moduleHost) SyncToggle(name string, values ...Map) { SyncToggle(name, values...) }

func (moduleHost) LookupScope(scope, name string) (any, bool) {
	return globalRegistry.LookupScope(scope, name)
}
func (moduleHost) Entries() []Entry    { return proc().Entries() }
func (moduleHost) AllEntries() []Entry { return proc().AllEntries() }

func (moduleHost) PrepareMapping(config Vars) *MappingPlan { return prepareMapping(config) }
func (moduleHost) ApplyMapping(plan *MappingPlan, data Map, values ...Map) (Map, Res) {
	return applyMapping(plan, data, values...)
}

func (moduleHost) AuthCookieName() string { return tokens.Cookie() }
func (moduleHost) AuthTTL() time.Duration { return tokens.TTL() }
func (moduleHost) DetectLanguage(header string, fallback ...string) string {
	return basics.DetectLanguage(header, fallback...)
}
