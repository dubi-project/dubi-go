// Package web provides the HTTP entry module for dubi-go.
package web

import (
	"context"
	"fmt"
	"maps"
	"os"
	"strings"
	"sync"

	dubi "github.com/dubi-project/dubi-go"
	. "github.com/dubi-project/dubi-go/base"
	"github.com/dubi-project/dubi-go/internal/basic"
	"github.com/dubi-project/dubi-go/internal/config"
)

// Module is the process-level HTTP module. It owns one set of configuration
// and registrations for the process.
type Module struct {
	mu sync.RWMutex

	enabled  bool
	config   Config
	sites    map[string]Site
	routers  map[string]Router
	filters  map[string]Filter
	handlers map[string]Handler
	server   *serverState
}

var (
	module = &Module{config: Config{Options: defaultOptions()}}
	host   dubi.Host
)

func init() { host = dubi.Mount(module) }

var _ dubi.Module = (*Module)(nil)

// put stores a registration, creating the map on first use.
func put[T any](items *map[string]T, name string, value T) {
	if *items == nil {
		*items = make(map[string]T)
	}
	(*items)[name] = value
}

// Reset clears process module state for the deprecated test constructor.
func (i *Module) Reset() {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.server != nil {
		_ = i.server.close(context.Background())
	}
	i.enabled, i.config, i.server = false, Config{Options: defaultOptions()}, nil
	i.sites, i.routers, i.filters, i.handlers = nil, nil, nil, nil
}

// Config loads the HTTP section before registrations are delivered.
func (i *Module) Config(global Map) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	if value, ok := global["web"]; ok {
		section, ok := config.Section(value)
		if !ok {
			return fmt.Errorf("web config must be an object")
		}
		parsed, err := parseConfig(section)
		if err != nil {
			return err
		}
		i.enabled = i.enabled || parsed.Require || parsed.Static != ""
		i.config = parsed
	}
	port, ok, err := portOverride(os.Args[1:], os.Getenv)
	if err != nil {
		return err
	}
	if ok {
		i.config.Port = port
	}
	return nil
}

// Register receives the selected dynamic components from the process registry.
func (i *Module) Register(name string, value any) {
	i.mu.Lock()
	defer i.mu.Unlock()
	switch item := basic.Deref(value).(type) {
	case Site:
		name = strings.TrimSpace(name)
		if item.Name == "" {
			item.Name = name
		}
		put(&i.sites, name, item)
	case Router:
		put(&i.routers, name, item)
	case filterValue:
		put(&i.filters, name, item.filter())
	case handlerValue:
		put(&i.handlers, name, item.handler())
	default:
		return
	}
	i.enabled = true
}

func (i *Module) Setup(hostContext *dubi.Context) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	if !i.enabled {
		return nil
	}
	if err := validateConfig(i.config); err != nil {
		return err
	}
	if _, err := compileSiteHosts(i.sites); err != nil {
		return err
	}
	for _, name := range sortedKeys(i.sites) {
		if err := validateCross(fmt.Sprintf("web site %q: Cross", name), i.sites[name].Cross); err != nil {
			return err
		}
	}
	server := newServerState(i.config, i.sites)
	if err := server.register(i.routers, i.filters, i.handlers); err != nil {
		return err
	}
	i.server = server
	return nil
}

// Open binds the listener.
func (i *Module) Open(*dubi.Context) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.server == nil {
		return nil
	}
	return i.server.open()
}

// Start serves the listener in its own goroutine.
func (i *Module) Start(*dubi.Context) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.server != nil {
		i.server.start()
	}
	return nil
}

func (i *Module) Stop(*dubi.Context) error { return nil }

func (i *Module) Close(hostContext *dubi.Context) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.server == nil {
		return nil
	}
	if hostContext == nil {
		return i.server.close(context.Background())
	}
	return i.server.close(hostContext)
}

// Configured returns a copy of the HTTP configuration and registered Sites.
func (i *Module) Configured() (Config, map[string]Site) {
	i.mu.RLock()
	defer i.mu.RUnlock()
	sites := make(map[string]Site, len(i.sites))
	maps.Copy(sites, i.sites)
	return i.config.Clone(), sites
}
