package dubi

import (
	. "github.com/dubi-project/dubi-go/base"
	"github.com/dubi-project/dubi-go/internal/config"
)

// loadConfig loads the local startup configuration. A future Dubi Config
// Center source can be merged here without changing module configuration.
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

// configuredProfiles reads the Profile definitions in configuration.
func configuredProfiles(settings Map) (map[string]Profile, error) {
	read, err := config.Profiles(settings)
	if err != nil {
		return nil, err
	}
	profiles := make(map[string]Profile, len(read))
	for name, p := range read {
		profiles[name] = Profile(p)
	}
	return profiles, nil
}
