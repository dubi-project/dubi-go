package dubi

import (
	"context"
	"fmt"
	"log"
	"runtime"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	. "github.com/dubi-project/dubi-go/base"
	"github.com/dubi-project/dubi-go/internal/config"
)

type memoryBusOptions struct{ workers, capacity int }

func parseMemoryBusOptions(config Map) (memoryBusOptions, error) {
	options := memoryBusOptions{workers: runtime.GOMAXPROCS(0), capacity: 1024}
	section, exists := config["bus"]
	if !exists {
		return options, nil
	}
	busConfig, ok := section.(Map)
	if !ok {
		return options, fmt.Errorf("dubi: bus must be an object")
	}
	raw, exists := busConfig["options"]
	if !exists {
		return options, nil
	}
	settings, ok := raw.(Map)
	if !ok {
		return options, fmt.Errorf("dubi: bus.options must be an object")
	}
	for name, value := range settings {
		n, err := strconv.Atoi(fmt.Sprint(value))
		if err != nil || n < 1 {
			return options, fmt.Errorf("dubi: bus.options.%s must be a positive integer", name)
		}
		switch name {
		case "workers":
			options.workers = n
		case "capacity":
			options.capacity = n
		default:
			return options, fmt.Errorf("dubi: unknown bus option %q", name)
		}
	}
	return options, nil
}

type memoryBus struct {
	// services and listeners do not change after newMemoryBus.
	services  map[string]serviceInfo
	listeners map[string][]*listenerGroup // by Notification name, one per Group

	mu       sync.Mutex
	ctx      context.Context
	ready    bool
	active   sync.WaitGroup
	workers  chan struct{}
	capacity int
	pending  int
	failures []BusFailure
}

// listenerGroup is the services of one Group listening to a Notification.
// Each Notification goes to one of them in turn, like a broker queue group.
type listenerGroup struct {
	name    string
	members []serviceInfo
	next    atomic.Uint64
}

func (g *listenerGroup) pick() serviceInfo {
	return g.members[(g.next.Add(1)-1)%uint64(len(g.members))]
}

func newMemoryBus(services []serviceInfo, options memoryBusOptions) *memoryBus {
	b := &memoryBus{
		services: make(map[string]serviceInfo), listeners: make(map[string][]*listenerGroup),
		workers: make(chan struct{}, options.workers), capacity: options.capacity,
	}
	for _, service := range services {
		b.services[service.Name] = service
		for _, name := range service.Listens {
			index := slices.IndexFunc(b.listeners[name], func(g *listenerGroup) bool { return g.name == service.Group })
			if index < 0 {
				index = len(b.listeners[name])
				b.listeners[name] = append(b.listeners[name], &listenerGroup{name: service.Group})
			}
			group := b.listeners[name][index]
			group.members = append(group.members, service)
		}
	}
	return b
}

func (b *memoryBus) start(ctx context.Context) {
	b.mu.Lock()
	b.ctx, b.ready = ctx, true
	b.mu.Unlock()
}

func (b *memoryBus) stop() {
	b.mu.Lock()
	b.ready = false
	b.mu.Unlock()
	b.active.Wait()
}

func (b *memoryBus) Request(meta *Context, name string, value Map) (Map, Res) {
	data, result, _ := deliverLocal(meta, name, value)
	return data, result
}

// Broadcast and Dispatch to a service nobody registered are dropped. They
// differ only between processes, which a memory BUS does not have.
func (b *memoryBus) Broadcast(meta *Context, name string, value Map) error {
	if service, ok := b.services[name]; ok {
		return b.submit(meta, value, false, "", service)
	}
	return nil
}

func (b *memoryBus) Dispatch(meta *Context, name string, value Map) error {
	return b.Broadcast(meta, name, value)
}

func (b *memoryBus) Enqueue(meta *Context, name string, value Map) error {
	if service, ok := b.services[name]; ok {
		return b.submit(meta, value, true, "", service)
	}
	return fmt.Errorf("%w: %s", ErrBusNoService, name)
}

func (b *memoryBus) Notify(meta *Context, name string, value Map) error {
	groups := b.listeners[name]
	if len(groups) == 0 {
		return nil // A Notification without listeners is dropped.
	}
	selected := make([]serviceInfo, len(groups))
	for i, group := range groups {
		selected[i] = group.pick()
	}
	return b.submit(meta, value, true, name, selected...)
}

// submit starts one delivery per service, all or none. A task is retried and
// its final failure recorded; notification is its source, if any.
func (b *memoryBus) submit(meta *Context, value Map, task bool, notification string, services ...serviceInfo) error {
	b.mu.Lock()
	if !b.ready || b.ctx.Err() != nil {
		b.mu.Unlock()
		return ErrBusNotReady
	}
	if len(services) > b.capacity-b.pending {
		b.mu.Unlock()
		return ErrBusFull
	}
	b.pending += len(services)
	b.active.Add(len(services))
	lifetime := b.ctx
	b.mu.Unlock()
	for _, service := range services {
		// Detach from the entry request lifetime, including pooled Web Context.
		go b.run(copyBusContext(meta, lifetime, true), service, config.Clone(value), task, notification)
	}
	return nil
}

func (b *memoryBus) run(meta *Context, service serviceInfo, payload Map, task bool, notification string) {
	defer func() {
		b.mu.Lock()
		b.pending--
		b.mu.Unlock()
		b.active.Done()
	}()
	for attempt := 1; ; attempt++ {
		select {
		case <-meta.std().Done():
			return
		case b.workers <- struct{}{}:
		}
		if meta.std().Err() != nil {
			<-b.workers
			return
		}
		// A fresh Context and payload on every attempt keep mutations from leaking
		// across retries; the immutable task ID remains the same.
		invocation := copyBusContext(meta, meta.std(), false)
		if task {
			invocation.attempt = attempt
		}
		_, result, _ := deliverLocal(invocation, service.Name, config.Clone(payload))
		<-b.workers
		if result == nil || result.OK() {
			return
		}
		if meta.std().Err() != nil {
			return
		}
		if !task {
			log.Printf("dubi: BUS delivery to %q failed: %v", service.Name, result)
			return
		}
		if !IsRetry(result) || attempt > len(service.Retry) {
			b.recordFailure(BusFailure{ID: meta.Id(), Service: service.Name, Notification: notification,
				Attempts: attempt, Value: payload, Error: result.Error(), Time: time.Now()})
			return
		}
		timer := time.NewTimer(service.Retry[attempt-1])
		select {
		case <-meta.std().Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (b *memoryBus) recordFailure(failure BusFailure) {
	log.Printf("dubi: BUS task %s (%s, notification=%q) failed after %d attempts: %s", failure.ID, failure.Service, failure.Notification, failure.Attempts, failure.Error)
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.failures) == b.capacity {
		copy(b.failures, b.failures[1:])
		b.failures[len(b.failures)-1] = failure
	} else {
		b.failures = append(b.failures, failure)
	}
}

func (b *memoryBus) Failures() []BusFailure {
	b.mu.Lock()
	defer b.mu.Unlock()
	failures := append([]BusFailure(nil), b.failures...)
	for i := range failures {
		failures[i].Value = config.Clone(failures[i].Value)
	}
	return failures
}
