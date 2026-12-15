package dubi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	. "github.com/dubi-project/dubi-go/base"
	"github.com/dubi-project/dubi-go/client"
	"github.com/dubi-project/dubi-go/internal/config"
)

// loadConfig loads the local startup configuration. Setup lays DUBI Config
// over it once the process is connected.
func (rt *process) loadConfig() error {
	settings, err := config.Load()
	if err != nil {
		return err
	}
	if section, ok := settings["dubi"].(Map); ok {
		if rt.identity.Project == "" {
			rt.identity.Project = config.String(section["project"])
		}
		if !rt.profileSet {
			rt.identity.Profile = config.String(section["profile"])
		}
		if !rt.nodeSet {
			rt.identity.Node = config.String(section["node"])
		}
		// A local file may override the connection; environment variables and
		// command-line flags already applied take precedence.
		if len(rt.bootstrap.Endpoints) == 0 {
			rt.bootstrap.Endpoints = config.Strings(section["endpoint"])
		}
		if rt.bootstrap.Token == "" {
			rt.bootstrap.Token = config.String(section["token"])
		}
		delete(section, "token")
	}
	if rt.identity.Node == "" {
		rt.identity.Node = defaultNodeID(rt.identity.Profile)
	}
	if rt.identity.Project == "" {
		rt.identity.Project = DefaultProject
	}
	identity := Map{}
	if section, ok := settings["dubi"].(Map); ok {
		identity = section
	} else {
		settings["dubi"] = identity
	}
	identity["tenant"] = rt.identity.Tenant
	identity["project"] = rt.identity.Project
	identity["profile"] = rt.identity.Profile
	identity["node"] = rt.identity.Node
	rt.config = settings
	rt.configLoaded = true
	return nil
}

// remoteConfig reads the process's configuration from the DUBI Config module:
// /{project}, overlaid by /{project}/{profile}. Neither needs to exist.
// found reports whether the Profile's own key does; without it a "profile"
// section in /{project} does not count, so it cannot define every Profile.
func (conn *connection) remoteConfig(ctx context.Context, project, profile string) (settings Map, found bool, err error) {
	key := "/" + project
	if profile != "" {
		key += "/" + profile
	}
	resolved, err := conn.client.Config().Resolve(ctx, key)
	if errors.Is(err, client.ErrNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("dubi: read config %q: %w", key, err)
	}
	// Decode like a local file, so values have the types modules expect.
	raw, err := json.Marshal(resolved.Value)
	if err == nil {
		settings, err = config.Decode(raw, ".json")
	}
	if err != nil {
		return nil, false, fmt.Errorf("dubi: read config %q: %w", key, err)
	}
	for _, source := range resolved.Sources {
		found = found || profile != "" && source.Key == key
	}
	if !found {
		delete(settings, "profile")
	}
	// Startup decides the connection and the identity.
	delete(settings, "dubi")
	return settings, found, nil
}

// activeProfile returns the Profile to load, or nil for everything. The
// "profile" section wins over a Profile registered in code; a Profile with a
// Config key but no such section loads everything unless code defines it.
func activeProfile(settings Map, registered map[string]Profile, name string, found bool) (*Profile, error) {
	if name == "" {
		return nil, nil
	}
	if raw, ok := settings["profile"]; ok {
		include, exclude, err := config.Profile(raw)
		if err != nil {
			return nil, fmt.Errorf("dubi: %w", err)
		}
		return &Profile{Include: include, Exclude: exclude}, nil
	}
	if _, ok := registered[name]; !ok {
		if found {
			return nil, nil
		}
		return nil, fmt.Errorf("%w: define it in code or in DUBI Config", &NotFoundError{Kind: "profile", Name: name})
	}
	profile, err := resolveProfiles(registered, name)
	if err != nil {
		return nil, err
	}
	return &profile, nil
}
