package dubi

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	. "github.com/dubi-project/dubi-go/base"
)

var (
	ErrBusNotReady  = errors.New("dubi: BUS is not running")
	ErrBusNoService = errors.New("dubi: BUS service not found")
	ErrBusFull      = errors.New("dubi: memory BUS capacity exceeded")
)

// BusHook is implemented by a mounted Module to replace the default BUS.
// Request/Broadcast/Dispatch/Enqueue address service registration names.
// Notify addresses registered Notification names. Async methods acknowledge submission, not
// business execution. Implementations must snapshot inputs before returning,
// honor the Context for admission/Request, and join consumers during Stop.
// A module uses Host.Services in Setup and Host.InvokeLocalService on delivery.
// Subscription routing and group delivery belong entirely to the implementation,
// not the caller or host. Notify publishes a notification; the receiving
// subscription binds it to a service and executes it as an Enqueue task.
// Retries preserve task identity and service name, never republish the notification.
// Neither Dispatch nor Notify requires durable transport or a sender-side catalog
// of recipients. An external hook never uses the built-in memory task executor.
type BusHook interface {
	Request(*Context, string, Map) (Map, Res)
	Broadcast(*Context, string, Map) error
	Dispatch(*Context, string, Map) error
	Enqueue(*Context, string, Map) error
	Notify(*Context, string, Map) error
}

// ServiceInfo describes a local service for a transport to bind subscriptions.
// It is not a global recipient catalog or a sender-side routing plan.
type ServiceInfo struct {
	Name    string
	Listens []string
	Group   string
	Retry   []time.Duration
}

// BusDelivery lets a transport restore a request/task identity and queue attempt
// at the Host boundary without exposing writable Context identity fields.
type BusDelivery struct {
	ID      string
	Attempt int
}

// BusFailure is a terminal memory task failure. Memory failures, like tasks,
// do not survive process exit. Error is a captured result message.
type BusFailure struct {
	ID      string
	Service string
	// Notification is the source notification, empty for direct Enqueue tasks.
	Notification string
	Attempts     int
	Value        Map
	Error        string
	Time         time.Time
}

// BusFailures returns retained failures if the selected implementation exposes
// Failures() []BusFailure. The memory BUS retains up to its configured capacity.
func BusFailures() []BusFailure {
	bus.mu.Lock()
	hook := bus.hook
	bus.mu.Unlock()
	if source, ok := hook.(interface{ Failures() []BusFailure }); ok {
		return source.Failures()
	}
	return nil
}

func serviceGroup(group string, identity Identity) string {
	for _, value := range []string{group, identity.Role, identity.Tenant, "dubi"} {
		if value != "" {
			return value
		}
	}
	return "dubi"
}

func serviceCatalog() []ServiceInfo {
	items := make([]ServiceInfo, 0, len(core.services))
	for name, service := range core.services {
		items = append(items, ServiceInfo{Name: name, Listens: append([]string(nil), service.Listens...), Group: service.Group, Retry: append([]time.Duration(nil), service.Retry...)})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Name < items[j].Name })
	return items
}

type busController struct {
	mu     sync.Mutex
	hook   BusHook
	memory *memoryBus
	ctx    context.Context
	cancel context.CancelFunc
	ready  bool
	active sync.WaitGroup
}

var bus busController

// prepare runs after registration and before module Setup. Only the selected
// implementation is allocated.
func (b *busController) prepare(rt *process, modules []Module) error {
	b.stop()
	for _, item := range serviceCatalog() {
		for _, delay := range item.Retry {
			if delay < 0 {
				return fmt.Errorf("dubi: service %q has a negative retry delay", item.Name)
			}
		}
	}
	var hook BusHook
	for _, module := range modules {
		if candidate, ok := module.(BusHook); ok {
			if hook != nil {
				return errors.New("dubi: multiple BUS hooks mounted")
			}
			hook = candidate
		}
	}
	var memory *memoryBus
	if hook == nil {
		// Until DUBI provides a Bus module, a connected process still uses the
		// process-local memory BUS (ADR-0020); it does not cross processes.
		options, err := parseMemoryBusOptions(rt.Config())
		if err != nil {
			return err
		}
		memory = newMemoryBus(serviceCatalog(), options)
		hook = memory
	}
	b.mu.Lock()
	b.hook, b.memory = hook, memory
	b.mu.Unlock()
	return nil
}

func (b *busController) start() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.ctx, b.cancel = context.WithCancel(context.Background())
	if b.memory != nil {
		b.memory.start(b.ctx)
	}
	b.ready = true
}

// stop rejects admissions, cancels requests, and joins memory jobs before
// any module resources or the service catalog can be closed/reset.
func (b *busController) stop() {
	b.mu.Lock()
	b.ready = false
	if b.cancel != nil {
		b.cancel()
	}
	memory := b.memory
	b.mu.Unlock()
	b.active.Wait()
	if memory != nil {
		memory.stop()
	}
}

func (b *busController) acquire(meta *Context) (BusHook, *Context, func(), error) {
	b.mu.Lock()
	if !b.ready {
		b.mu.Unlock()
		return nil, nil, nil, ErrBusNotReady
	}
	hook, lifetime := b.hook, b.ctx
	b.active.Add(1)
	b.mu.Unlock()
	ctx, cancel := context.WithCancel(meta.std())
	stop := context.AfterFunc(lifetime, cancel)
	if err := lifetime.Err(); err != nil {
		cancel()
	}
	done := func() { stop(); cancel(); b.active.Done() }
	if err := ctx.Err(); err != nil {
		done()
		return nil, nil, nil, err
	}
	return hook, copyBusContext(meta, ctx, false), done, nil
}

// Request always uses the selected BUS, even if a local Method has this name.
func Request(name string, values ...Map) (Map, Res) {
	return requestBus(nil, name, busValue(values))
}

func requestBus(meta *Context, name string, value Map) (Map, Res) {
	hook, snapshot, done, err := bus.acquire(meta)
	if err != nil {
		return nil, ErrorResult(err)
	}
	defer done()
	return hook.Request(snapshot, name, cloneConfigMap(value))
}

func (m *Context) Request(name string, values ...Map) Map {
	data, result := requestBus(m, name, busValue(values))
	m.result = result
	return data
}

func Broadcast(name string, values ...Map) error {
	return sendBus(nil, "broadcast", name, busValue(values))
}
func Dispatch(name string, values ...Map) error {
	return sendBus(nil, "dispatch", name, busValue(values))
}
func Enqueue(name string, values ...Map) error {
	return sendBus(nil, "enqueue", name, busValue(values))
}

func (m *Context) Broadcast(name string, values ...Map) error {
	return sendBus(m, "broadcast", name, busValue(values))
}
func (m *Context) Dispatch(name string, values ...Map) error {
	return sendBus(m, "dispatch", name, busValue(values))
}
func (m *Context) Enqueue(name string, values ...Map) error {
	return sendBus(m, "enqueue", name, busValue(values))
}

func sendBus(meta *Context, mode, name string, value Map) error {
	hook, snapshot, done, err := bus.acquire(meta)
	if err != nil {
		return err
	}
	defer done()
	value = cloneConfigMap(value)
	switch mode {
	case "broadcast":
		return hook.Broadcast(snapshot, name, value)
	case "dispatch":
		return hook.Dispatch(snapshot, name, value)
	default:
		return hook.Enqueue(snapshot, name, value)
	}
}

func busValue(values []Map) Map {
	if len(values) > 0 {
		return values[0]
	}
	return nil
}

// Attempt is 1-based for Enqueue and Notify tasks, and zero for other calls.
func (m *Context) Attempt() int {
	if m == nil {
		return 0
	}
	return m.attempt
}

// copyBusContext starts a separate request for a BUS delivery, carrying the
// caller's identity, trace and Token but not its outcome or write count.
func copyBusContext(meta *Context, ctx context.Context, newID bool) *Context {
	if meta == nil || meta.request == nil {
		return NewContext(ctx)
	}
	copy := &Context{own: *meta.request}
	copy.request = &copy.own
	copy.ctx, copy.result = ctx, nil
	copy.tokenData.Payload = cloneConfigMap(meta.tokenData.Payload)
	if newID || copy.id == "" {
		copy.id = newRequestID()
		copy.writeScope = ""
	} else {
		copy.writeScope = newWriteScope()
	}
	copy.writes = 0
	copy.attempt = 0
	return copy
}
