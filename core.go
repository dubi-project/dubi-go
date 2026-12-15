package dubi

import (
	"context"
	"fmt"
	"strings"
	"time"

	. "github.com/dubi-project/dubi-go/base"
	"github.com/dubi-project/dubi-go/internal/basic"
	"github.com/dubi-project/dubi-go/internal/config"
)

// Method is a local business operation. Action uses the dynamic Context and
// may return Map, (Map, Res), (Map, error), any, (any, Res), (any, error),
// error, Res, or no value.
type Method struct {
	Name     string
	Desc     string
	Nullable bool
	Args     Vars
	Data     Vars
	Action   any
	Settings Map
}

func (Method) Scope() string { return "core:method" }

// Service is a business operation callable locally by registration name or
// through BUS by registration name. Listen/Listens add Notification listeners.
type Service struct {
	Name string
	Desc string
	// Listen and Listens are additional Notify subscriptions, merged and deduplicated.
	Listen  string
	Listens []string
	// Group controls Dispatch/Notify. Empty falls back to the Project.
	Group string
	// Retry contains the delays before each additional Enqueue/Notify task attempt.
	Retry    []time.Duration
	Nullable bool
	Args     Vars
	Data     Vars
	Action   any
	Settings Map
}

func (Service) Scope() string { return "core:service" }

type coreModule struct {
	idle
	methods         map[string]*operation
	services        map[string]localService
	libraries       map[string]Library
	triggers        map[string][]Trigger
	triggerMethods  []string
	triggerSequence uint64
}

// operation is a registered Method or Service prepared for calls: its
// definitions are compiled once, not on every call.
type operation struct {
	registration any // the Method or Service, as Context.Config
	action       any
	settings     Map
	args, data   *MappingPlan // nil without a definition
}

// localService is a registered Service and its operation.
type localService struct {
	Service
	op *operation
}

func newOperation(registration, action any, settings Map, args, data Vars) *operation {
	return &operation{registration: registration, action: action, settings: settings,
		args: prepareMapping(args), data: prepareMapping(data)}
}

func (m Method) operation() *operation {
	return newOperation(m, m.Action, m.Settings, m.Args, m.Data)
}

func (s Service) operation() *operation {
	return newOperation(s, s.Action, s.Settings, s.Args, s.Data)
}

var core = &coreModule{}

func init() {
	core.clear()
	Mount(core)
}

func (c *coreModule) Register(name string, value any) {
	switch item := basic.Deref(value).(type) {
	case Method:
		c.methods[name] = item.operation()
	case Service:
		c.registerService(name, item)
	case Library:
		c.registerLibrary(name, item)
	case Trigger:
		c.registerTrigger(name, item)
	}
}

func (c *coreModule) registerService(name string, service Service) {
	service.Listens = serviceListeners(service.Listen, service.Listens)
	service.Group = serviceGroup(service.Group, proc().Identity())
	service.Retry = append([]time.Duration(nil), service.Retry...)
	service.Settings = config.Clone(service.Settings)
	service.Args = cloneTriggerVars(service.Args, false)
	service.Data = cloneTriggerVars(service.Data, false)
	c.services[name] = localService{service, service.operation()}
}

func serviceListeners(listen string, listens []string) []string {
	var result []string
	seen := make(map[string]bool)
	for _, value := range append([]string{listen}, listens...) {
		if value = strings.TrimSpace(value); value == "" {
			continue
		}
		value = normalizeName(value)
		if !seen[value] {
			seen[value] = true
			result = append(result, value)
		}
	}
	return result
}

func (c *coreModule) Reset() {
	c.Config(nil)
	triggers.mu.Lock()
	triggers.methods, triggers.ctx, triggers.cancel = nil, nil, nil
	triggers.mu.Unlock()
	c.triggerSequence = 0
}

func (c *coreModule) Config(Map) error {
	triggers.shutdown()
	c.clear()
	return nil
}

func (c *coreModule) clear() {
	c.methods = make(map[string]*operation)
	c.services = make(map[string]localService)
	c.libraries = make(map[string]Library)
	c.triggerMethods = nil
	c.triggers = make(map[string][]Trigger)
}

func (c *coreModule) Setup(*Context) error { c.setupTriggers(); return nil }

// firstMap returns the optional Map argument, or nil.
func firstMap(values []Map) Map {
	if len(values) > 0 {
		return values[0]
	}
	return nil
}

// Invoke calls a local Method or Service, falling back to BUS Request if absent.
func (rt *process) Invoke(meta *Context, name string, value Map) (Map, Res) {
	if op, ok := core.methods[name]; ok {
		return op.invoke(meta, name, value)
	}
	if service, ok := core.services[name]; ok {
		return service.op.invoke(meta, name, value)
	}
	return requestBus(meta, name, value)
}

// Execute calls a local Method only.
func (rt *process) Execute(meta *Context, name string, value Map) (Map, Res) {
	if op, ok := core.methods[name]; ok {
		return op.invoke(meta, name, value)
	}
	return nil, ResultOf(1, "method not found: "+name)
}

// Invoke calls a Method or Service registered in the process.
func Invoke(name string, values ...Map) (Map, Res) {
	return proc().Invoke(nil, name, firstMap(values))
}

// Execute calls a Method registered in the process.
func Execute(name string, values ...Map) (Map, Res) {
	return proc().Execute(nil, name, firstMap(values))
}

// invoke runs the operation in meta's request, or in a new one. Overrides
// replace individual Settings for this call.
func (op *operation) invoke(meta *Context, name string, value Map, overrides ...Map) (Map, Res) {
	if meta == nil {
		meta = NewContext(context.Background())
	}
	settings := config.Clone(op.settings)
	for _, overlay := range overrides {
		if overlay == nil {
			continue
		}
		if settings == nil {
			settings = Map{}
		}
		for key, value := range overlay {
			settings[key] = config.CloneValue(value)
		}
	}

	ctx := meta.call(name, op.registration, settings, value, nil)
	if op.args == nil {
		ctx.Args = value.Clone()
	} else {
		args, result := applyMapping(op.args, value)
		if result != nil && result.Fail() {
			return nil, result
		}
		ctx.Args = args
	}
	data, result := invokeAction(op.action, ctx)
	if op.data != nil && (result == nil || !result.Fail()) && data != nil {
		mapped, mappingResult := applyMapping(op.data, data)
		if mappingResult != nil && mappingResult.Fail() {
			return nil, mappingResult
		}
		data = mapped
	}
	return data, result
}

func invokeAction(action any, ctx *Context) (Map, Res) {
	switch fn := action.(type) {
	case func(*Context):
		fn(ctx)
		return Map{}, OK
	case func(*Context) Map:
		return fn(ctx), OK
	case func(*Context) (Map, Res):
		data, result := fn(ctx)
		return data, defaultRes(result)
	case func(*Context) (Map, error):
		data, err := fn(ctx)
		if err != nil {
			return nil, ErrorResult(err)
		}
		return data, OK
	case func(*Context) error:
		if err := fn(ctx); err != nil {
			return nil, ErrorResult(err)
		}
		return Map{}, OK
	case func(*Context) Res:
		return Map{}, defaultRes(fn(ctx))
	case func(*Context) []Map:
		return Map{"items": fn(ctx)}, OK
	case func(*Context) ([]Map, Res):
		items, result := fn(ctx)
		return Map{"items": items}, defaultRes(result)
	case func(*Context) bool:
		return Map{"ok": fn(ctx)}, OK
	case func(*Context) any:
		return normalizeActionData(fn(ctx)), OK
	case func(*Context) (any, Res):
		data, result := fn(ctx)
		return normalizeActionData(data), defaultRes(result)
	case func(*Context) (any, error):
		data, err := fn(ctx)
		if err != nil {
			return nil, ErrorResult(err)
		}
		return normalizeActionData(data), OK
	case func(*Context) (Map, []Map):
		data, items := fn(ctx)
		return packInvokeListData(data, items), OK
	case func(*Context) (Map, []Map, Res):
		data, items, result := fn(ctx)
		return packInvokeListData(data, items), defaultRes(result)
	case func(*Context) (int64, []Map):
		total, items := fn(ctx)
		return Map{"total": total, "items": items}, OK
	case func(*Context) (int64, []Map, Res):
		total, items, result := fn(ctx)
		return Map{"total": total, "items": items}, defaultRes(result)
	default:
		return nil, ResultOf(1, fmt.Sprintf("invalid action signature: %T", action))
	}
}

func packInvokeListData(item Map, items []Map) Map {
	return Map{"item": item, "items": items}
}

func defaultRes(result Res) Res {
	if result == nil {
		return OK
	}
	return result
}

func normalizeActionData(value any) Map {
	switch item := value.(type) {
	case nil:
		return nil
	case Map:
		return item
	case map[string]any:
		return Map(item)
	default:
		return Map{"value": item}
	}
}
