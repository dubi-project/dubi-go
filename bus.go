package dubi

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	. "github.com/dubi-project/dubi-go/base"
	"github.com/dubi-project/dubi-go/internal/config"
)

var (
	ErrBusNotReady  = errors.New("dubi: BUS is not running")
	ErrBusNoService = errors.New("dubi: BUS service not found")
	ErrBusFull      = errors.New("dubi: memory BUS capacity exceeded")
)

// busBackend carries BUS calls. The process-local memory BUS is the only
// one until DUBI provides a Bus module. Request/Broadcast/Dispatch/Enqueue
// address service registration names; Notify addresses Notification names.
// Async methods acknowledge submission, not business execution.
type busBackend interface {
	Request(*Context, string, Map) (Map, Res)
	Broadcast(*Context, string, Map) error
	Dispatch(*Context, string, Map) error
	Enqueue(*Context, string, Map) error
	Notify(*Context, string, Map) error
}

// serviceInfo describes a local service for the BUS to bind subscriptions.
type serviceInfo struct {
	Name    string
	Listens []string
	Group   string
	Retry   []time.Duration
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

// BusFailures returns retained terminal task failures, up to the memory
// BUS's configured capacity.
func BusFailures() []BusFailure {
	bus.mu.Lock()
	memory := bus.memory
	bus.mu.Unlock()
	if memory == nil {
		return nil
	}
	return memory.Failures()
}

func serviceGroup(group string, identity Identity) string {
	for _, value := range []string{group, identity.Project} {
		if value != "" {
			return value
		}
	}
	return DefaultProject
}

func serviceCatalog() []serviceInfo {
	items := make([]serviceInfo, 0, len(core.services))
	for name, service := range core.services {
		items = append(items, serviceInfo{Name: name, Listens: append([]string(nil), service.Listens...), Group: service.Group, Retry: append([]time.Duration(nil), service.Retry...)})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Name < items[j].Name })
	return items
}

type busController struct {
	mu     sync.Mutex
	memory *memoryBus
	ctx    context.Context
	cancel context.CancelFunc
	ready  bool
	active sync.WaitGroup
}

var bus busController

// prepare runs after registration and before module Setup. Only the selected
// implementation is allocated.
func (b *busController) prepare(rt *process) error {
	b.stop()
	for _, item := range serviceCatalog() {
		for _, delay := range item.Retry {
			if delay < 0 {
				return fmt.Errorf("dubi: service %q has a negative retry delay", item.Name)
			}
		}
	}
	// Until DUBI provides a Bus module, a connected process still uses the
	// process-local memory BUS (ADR-0020); it does not cross processes.
	options, err := parseMemoryBusOptions(rt.Config())
	if err != nil {
		return err
	}
	memory := newMemoryBus(serviceCatalog(), options)
	b.mu.Lock()
	b.memory = memory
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

func (b *busController) acquire(meta *Context) (busBackend, *Context, func(), error) {
	b.mu.Lock()
	if !b.ready {
		b.mu.Unlock()
		return nil, nil, nil, ErrBusNotReady
	}
	backend, lifetime := busBackend(b.memory), b.ctx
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
	return backend, copyBusContext(meta, ctx, false), done, nil
}

// Request always uses the selected BUS, even if a local Method has this name.
func Request(name string, values ...Map) (Map, Res) {
	return requestBus(nil, name, busValue(values))
}

func requestBus(meta *Context, name string, value Map) (Map, Res) {
	backend, snapshot, done, err := bus.acquire(meta)
	if err != nil {
		return nil, ErrorResult(err)
	}
	defer done()
	return backend.Request(snapshot, name, config.Clone(value))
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
	backend, snapshot, done, err := bus.acquire(meta)
	if err != nil {
		return err
	}
	defer done()
	value = config.Clone(value)
	switch mode {
	case "broadcast":
		return backend.Broadcast(snapshot, name, value)
	case "dispatch":
		return backend.Dispatch(snapshot, name, value)
	default:
		return backend.Enqueue(snapshot, name, value)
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
	copy.tokenData.Payload = config.Clone(meta.tokenData.Payload)
	if newID || copy.id == "" {
		copy.id = newRequestID()
		copy.writeScope = ""
	} else {
		copy.writeScope = newWriteScope()
	}
	copy.writes = 0
	copy.attempt = 0
	return copy.bind()
}

// deliverLocal runs one attempt of the service registered under exactly
// name, for a delivery the BUS took. It never routes through the BUS,
// resolves a notification or group, or retries; found is false when no
// such service is loaded.
func deliverLocal(meta *Context, name string, value Map) (data Map, result Res, found bool) {
	// Track deliveries as well as outgoing calls. They must stop before
	// another module can close the resources used by the business Action.
	_, local, done, err := bus.acquire(meta)
	if err != nil {
		return nil, ErrorResult(err), false
	}
	defer done()
	defer func() {
		if recovered := recover(); recovered != nil {
			data, result, found = nil, ErrorResult(fmt.Errorf("dubi: service %q panic: %v", name, recovered)), true
		}
	}()
	local.attempt = meta.Attempt()
	return proc().invokeLocalService(local, name, value)
}
