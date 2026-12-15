package dubi

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	. "github.com/dubi-project/dubi-go/base"
	"github.com/dubi-project/dubi-go/internal/config"
)

type lifecycle uint8

const (
	stateNew lifecycle = iota
	stateSetup
	stateOpen
	stateStarted
	stateStopped
	stateClosed
)

// Module is a process-level singleton module. It is mounted once and receives
// the process lifecycle directly; there is no per-runtime instance.
type Module interface {
	Register(string, any)
	Config(Map) error
	Setup(*Context) error
	Open(*Context) error
	Start(*Context) error
	Stop(*Context) error
	Close(*Context) error
}

// Option sets a process-level value in code instead of a flag or the
// environment. Pass options to Configure before Run.
type Option func(*process)

type process struct {
	mu           sync.Mutex
	identity     Identity
	nodeSet      bool
	profileSet   bool // by a flag, the environment or code; else a local file may
	profileFixed bool // by a flag or the environment, which code cannot change
	allEntries   []Entry
	entries      []Entry
	config       Map // what modules get: localConfig under DUBI Config
	localConfig  Map
	configLoaded bool
	bootstrap    Bootstrap
	link         connectionState
	state        lifecycle
	transition   string
	startupAt    time.Time
}

func newProcess() *process {
	rt := &process{}
	rt.init()
	return rt
}

// init sets the state of a new process from flags and the environment. The
// caller holds rt.mu or owns rt.
func (rt *process) init() {
	rt.identity = defaultIdentity()
	rt.nodeSet, rt.profileSet = rt.identity.Node != "", rt.identity.Profile != ""
	rt.profileFixed = rt.profileSet
	rt.bootstrap = defaultBootstrap()
	rt.config, rt.localConfig, rt.configLoaded = Map{}, nil, false
	rt.allEntries, rt.entries = nil, nil
	rt.state, rt.transition, rt.startupAt = stateNew, "", time.Time{}
}

// resetProcess resets the process singleton for Reset and embedded test hosts.
func resetProcess(rt *process) {
	if rt == nil {
		return
	}
	rt.mu.Lock()
	state := rt.state
	transition := rt.transition
	rt.mu.Unlock()
	if transition != "" {
		panic(fmt.Sprintf("dubi: reset called while %s is running", transition))
	}
	if state == stateStarted || state == stateOpen || state == stateSetup || state == stateStopped {
		_ = rt.shutdown(context.Background())
	}
	// shutdown only closes modules. Clear the process wait state as well so a
	// reset after Start cannot leave Wait observing the old runtime handle.
	runtimeManager.remove(rt)
	bus.stop()
	bus.mu.Lock()
	bus.memory = nil
	bus.mu.Unlock()
	unfreezeModules()
	for _, mounted := range globalModules() {
		if resettable, ok := mounted.(interface{ Reset() }); ok {
			resettable.Reset()
		}
	}
	globalRegistry = NewRegistry()
	notifications.Lock()
	notifications.items = nil
	notifications.Unlock()
	rt.mu.Lock()
	rt.init()
	rt.mu.Unlock()
	rt.resetConnection()
}

// Configure applies process-level options before Run.
func Configure(options ...Option) {
	rt := proc()
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.transition != "" {
		panic(fmt.Sprintf("dubi: runtime is busy with %s", rt.transition))
	}
	if rt.state != stateNew {
		panic("dubi: runtime is already prepared")
	}
	for _, option := range options {
		if option != nil {
			option(rt)
		}
	}
}

// Reset stops and clears the process singleton. It is intended for embedded
// hosts that deliberately run the framework more than once in one process,
// and for test isolation. Normal applications only call Run once.
func Reset() { resetProcess(proc()) }

// Identity returns a copy of this Runtime's identity scope.
func (rt *process) Identity() Identity {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	identity := rt.identity
	if identity.Node == "" {
		identity.Node = defaultNodeID(identity.Profile)
	}
	return identity
}

// Endpoints returns the Dubi endpoints this process connects to.
func (rt *process) Endpoints() []string {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.bootstrap.endpoints()
}

func Endpoints() []string { return proc().Endpoints() }

// Run prepares and starts the process, then returns. Process-level waiting is
// provided by the package-level Run or Wait functions.
func (rt *process) Run(profile ...string) error {
	if len(profile) > 1 {
		return fmt.Errorf("dubi: Run accepts at most one profile")
	}
	rt.mu.Lock()
	if rt.state != stateNew {
		state := rt.state
		rt.mu.Unlock()
		return fmt.Errorf("dubi: run called in state %s", state)
	}
	if rt.transition != "" {
		transition := rt.transition
		rt.mu.Unlock()
		return fmt.Errorf("dubi: run called while %s is running", transition)
	}
	if len(profile) == 1 {
		rt.setProfile(profile[0])
	}
	// Publish the runtime before setup begins so a concurrent package-level
	// Wait observes the in-progress startup instead of returning early.
	runtimeManager.add(rt)
	rt.mu.Unlock()
	ctx := context.Background()
	if err := rt.Setup(ctx); err != nil {
		return rt.rollbackStartup(err)
	}
	if err := rt.Open(ctx); err != nil {
		return rt.rollbackStartup(err)
	}
	if err := rt.Start(ctx); err != nil {
		return rt.rollbackStartup(err)
	}
	return nil
}

func (rt *process) rollbackStartup(runErr error) error {
	cleanupErr := rt.shutdown(context.Background())
	runtimeManager.remove(rt)
	globalRegistry.unfreeze()
	unfreezeModules()
	rt.finishLifecycle(stateNew)
	if cleanupErr != nil {
		return fmt.Errorf("%w (cleanup failed: %v)", runErr, cleanupErr)
	}
	return runErr
}

// Run starts the process and blocks until it is told to stop (a signal or
// End), then shuts it down. Use Launch to start without blocking.
func Run(profile ...string) error {
	if err := proc().Run(profile...); err != nil {
		return err
	}
	return Wait()
}

// End gracefully stops and closes the runtime. It is safe to call after a
// partially completed startup, and is a no-op for a new or already closed
// runtime.
func (rt *process) End() error {
	err := rt.shutdown(context.Background())
	if err == nil {
		runtimeManager.remove(rt)
	}
	return err
}

func (rt *process) shutdown(ctx context.Context) error {
	rt.mu.Lock()
	state := rt.state
	transition := rt.transition
	rt.mu.Unlock()
	if transition != "" {
		return fmt.Errorf("dubi: end called while %s is running", transition)
	}

	var first error
	if state == stateStarted {
		if err := rt.Stop(ctx); err != nil {
			first = err
		}
		state = stateStopped
	}
	if state == stateSetup || state == stateOpen || state == stateStopped {
		if err := rt.Close(ctx); err != nil && first == nil {
			first = err
		}
		// Modules may log while they close; send what is left last.
		logs.flush(5 * time.Second)
	}
	return first
}

// End closes the process-wide default runtime.
func End() error { return proc().End() }

// Setup, Open, Start, Stop, and Close expose the lifecycle for tests and
// embedded tooling. Normal applications should use Run and End.
func Setup(ctx context.Context) error { return proc().Setup(ctx) }
func Open(ctx context.Context) error  { return proc().Open(ctx) }
func Start(ctx context.Context) error { return proc().Start(ctx) }
func Stop(ctx context.Context) error  { return proc().Stop(ctx) }
func Close(ctx context.Context) error { return proc().Close(ctx) }

// Launch starts the process and returns once it is running. Stop it with End.
// It suits tests, tools and programs that run their own main loop.
func Launch(profile ...string) error { return proc().Run(profile...) }

// proc returns the process singleton, created on first use. There is exactly
// one per process and it is never exposed: the package-level functions are
// the API.
func proc() *process {
	theProcessMu.Lock()
	defer theProcessMu.Unlock()
	if theProcess == nil {
		theProcess = newProcess()
	}
	return theProcess
}

var (
	theProcessMu sync.Mutex
	theProcess   *process
)

func (rt *process) Entries() []Entry {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return append([]Entry(nil), rt.entries...)
}

// AllEntries returns all merged component entries before Profile filtering.
func (rt *process) AllEntries() []Entry {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return append([]Entry(nil), rt.allEntries...)
}

func (rt *process) beginLifecycle(action string, expected ...lifecycle) error {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.transition != "" {
		return fmt.Errorf("dubi: %s called while %s is running", action, rt.transition)
	}
	for _, state := range expected {
		if rt.state == state {
			rt.transition = action
			return nil
		}
	}
	return fmt.Errorf("dubi: %s called in state %s", action, rt.state)
}

func (rt *process) lifecycleTransition() string {
	rt.mu.Lock()
	transition := rt.transition
	rt.mu.Unlock()
	return transition
}

func (rt *process) finishLifecycle(state lifecycle) {
	rt.mu.Lock()
	rt.state = state
	rt.transition = ""
	rt.mu.Unlock()
}

func (rt *process) Setup(ctx context.Context) error {
	if err := rt.beginLifecycle("setup", stateNew); err != nil {
		return err
	}
	setupOK := false
	defer func() {
		if !setupOK {
			bus.stop()
			triggers.shutdown()
			globalRegistry.unfreeze()
			unfreezeModules()
			rt.finishLifecycle(stateNew)
		}
	}()
	rt.mu.Lock()
	rt.startupAt = time.Now()
	if !rt.configLoaded {
		if err := rt.loadConfig(); err != nil {
			rt.mu.Unlock()
			return err
		}
	}
	if rt.localConfig == nil {
		rt.localConfig = rt.config
	}
	settings := config.Clone(rt.localConfig)
	projectName, profileName := rt.identity.Project, rt.identity.Profile
	connecting := len(rt.bootstrap.Endpoints) > 0 || rt.bootstrap.Token != ""
	rt.mu.Unlock()
	// Fail fast: a configured but unusable connection must not start a
	// process that silently runs without DUBI.
	profileFound := false
	if connecting {
		conn, res := rt.connect(ctx)
		if res.Fail() {
			return fmt.Errorf("dubi: connect: %w", res)
		}
		remote, found, err := conn.remoteConfig(ctx, projectName, profileName)
		if err != nil {
			return err
		}
		profileFound = found
		identity := settings["dubi"] // loadConfig decided it and removed the Token
		delete(settings, "dubi")
		config.Merge(settings, remote)
		config.Override(settings)
		settings["dubi"] = identity
	}
	rt.mu.Lock()
	rt.config = config.Clone(settings)
	rt.mu.Unlock()
	all := make([]Entry, 0)
	profiles := make(map[string]Profile)
	registered := globalRegistry.Entries()
	globalRegistry.Freeze()
	freezeModules()
	for _, entry := range registered {
		if profile, ok := deref(entry.Value).(Profile); ok {
			profiles[entry.Name] = profile
			continue
		}
		all = append(all, entry)
	}
	active, err := activeProfile(settings, profiles, profileName, profileFound)
	if err != nil {
		return err
	}
	rt.mu.Lock()
	rt.allEntries = all
	rt.mu.Unlock()
	selected := make([]Entry, 0, len(all))
	for _, entry := range all {
		// Foundation resources are shared across all profiles.
		if active == nil || isFoundationEntry(entry) || active.matches(entry.Key()) {
			selected = append(selected, entry)
		}
	}
	rt.mu.Lock()
	rt.entries = selected
	rt.mu.Unlock()
	modules := globalModules()
	for _, module := range modules {
		name := moduleName(module)
		if err := module.Config(config.Clone(settings)); err != nil {
			return fmt.Errorf("dubi: config %q: %w", name, err)
		}
	}
	for _, module := range modules {
		for _, registration := range selected {
			module.Register(registration.Name, registration.Value)
		}
	}
	if err := bus.prepare(rt); err != nil {
		return err
	}
	if err := forward(ctx, modules, "setup", Module.Setup, nil); err != nil {
		return err
	}
	setupOK = true
	rt.finishLifecycle(stateSetup)
	return nil
}

// isFoundationEntry reports whether a registration is independent of Profile.
func isFoundationEntry(entry Entry) bool {
	if resource, ok := entry.Value.(Foundation); ok {
		return resource.Foundation()
	}
	return false
}

// Config returns a copy of the process configuration delivered to modules.
func (rt *process) Config() Map {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return config.Clone(rt.config)
}

func Config() Map { return proc().Config() }

func (rt *process) Open(ctx context.Context) error {
	if err := rt.beginLifecycle("open", stateSetup); err != nil {
		return err
	}
	if err := forward(ctx, globalModules(), "open", Module.Open, Module.Close); err != nil {
		triggers.drain()
		rt.finishLifecycle(stateSetup)
		return err
	}
	rt.finishLifecycle(stateOpen)
	return nil
}

// Start starts all mounted process modules and returns immediately. The caller
// owns process-level waiting and can stop the process with End.
func (rt *process) Start(ctx context.Context) error {
	if err := rt.beginLifecycle("start", stateOpen); err != nil {
		return err
	}
	modules := globalModules()
	if err := forward(ctx, modules, "start", Module.Start, Module.Stop); err != nil {
		triggers.drain()
		rt.finishLifecycle(stateOpen)
		return err
	}
	bus.start()
	// Register the running process before releasing the lifecycle transition.
	// A concurrent End must either wait for this transition to finish or see
	// the active process; it must never observe a started runtime that is absent
	// from the process wait manager.
	runtimeManager.add(rt)
	rt.logStartup(len(modules))
	Toggle(START)
	rt.finishLifecycle(stateStarted)
	return nil
}

func (rt *process) Stop(ctx context.Context) error {
	if err := rt.beginLifecycle("stop", stateStarted); err != nil {
		return err
	}
	triggers.drain()
	SyncToggle(STOP)
	triggers.drain()
	bus.stop()
	first := backward(ctx, globalModules(), "stop", Module.Stop)
	triggers.drain()
	rt.finishLifecycle(stateStopped)
	runtimeManager.remove(rt)
	return first
}

func (rt *process) Close(ctx context.Context) error {
	if err := rt.beginLifecycle("close", stateStopped, stateOpen, stateSetup); err != nil {
		return err
	}
	triggers.shutdown()
	bus.stop()
	first := backward(ctx, globalModules(), "close", Module.Close)
	rt.finishLifecycle(stateClosed)
	return first
}

func normalizeScope(scope string) string {
	return strings.Trim(strings.ToLower(scope), ". ")
}

type moduleStep func(Module, *Context) error

// forward runs step on modules in order. When one fails, undo (if any) runs
// on the modules already done, newest first, and the failure is returned.
func forward(ctx context.Context, modules []Module, verb string, step, undo moduleStep) error {
	for i, module := range modules {
		if err := step(module, moduleContext(ctx, module)); err != nil {
			for j := i - 1; undo != nil && j >= 0; j-- {
				_ = undo(modules[j], moduleContext(ctx, modules[j]))
			}
			return fmt.Errorf("dubi: %s %q: %w", verb, moduleName(module), err)
		}
	}
	return nil
}

// backward runs step on every module, newest first, and returns the first
// failure.
func backward(ctx context.Context, modules []Module, verb string, step moduleStep) error {
	var first error
	for i := len(modules) - 1; i >= 0; i-- {
		if err := step(modules[i], moduleContext(ctx, modules[i])); err != nil && first == nil {
			first = fmt.Errorf("dubi: %s %q: %w", verb, moduleName(modules[i]), err)
		}
	}
	return first
}

// moduleContext gives one module lifecycle callback a process Context, so
// modules can use ctx.Marshal, ctx.Mapping, ctx.String and ctx.Invoke.
func moduleContext(ctx context.Context, module Module) *Context {
	c := NewContext(ctx)
	c.Name = moduleName(module)
	return c
}

func moduleName(module Module) string {
	return fmt.Sprintf("%T", module)
}
