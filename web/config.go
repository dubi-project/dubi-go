package web

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	. "github.com/dubi-project/dubi-go/base"
	"github.com/dubi-project/dubi-go/internal/config"
)

// Config is the HTTP entry configuration of one process. A process serves
// one listener; another port means another process, selected with a profile.
// Domains and TLS belong to the reverse proxy in front (for example Nginx):
// every host is accepted and mapped to a registered Site by its labels.
type Config struct {
	Host     string
	Port     int
	Static   string
	Require  bool
	Settings Map
	Cross    Map
	Options  ServerOptions
}

// ServerOptions holds server timeouts, request limits, and transport behavior.
type ServerOptions struct {
	ReadTimeout       time.Duration
	ReadHeaderTimeout time.Duration
	WriteTimeout      time.Duration
	IdleTimeout       time.Duration
	RequestTimeout    time.Duration
	ShutdownTimeout   time.Duration
	MaxHeaderBytes    int
	MaxBodyBytes      int64
	MaxConcurrency    int
	Compress          bool
	// TrustedProxies may set X-Forwarded-For, X-Real-IP and
	// X-Forwarded-Proto. The default trusts only the local host, where a
	// reverse proxy usually runs.
	TrustedProxies []string
}

// portOverride reads --web-port, or DUBI_WEB_PORT without it. Either one
// wins over web.port, so a process needs no configuration file for its port.
func portOverride(args []string, getenv func(string) string) (int, bool, error) {
	value, ok := config.Flag(args, "web-port")
	if !ok {
		value = getenv("DUBI_WEB_PORT")
		ok = strings.TrimSpace(value) != ""
	}
	if !ok {
		return 0, false, nil
	}
	port, err := strconv.Atoi(strings.TrimSpace(value))
	if err != nil || port < 1 || port > 65535 {
		return 0, false, fmt.Errorf("web port from --web-port or DUBI_WEB_PORT must be 1-65535, not %q", value)
	}
	return port, true, nil
}

// DefaultPort is the listener port when the configuration names none.
const DefaultPort = 8080

func defaultOptions() ServerOptions {
	return ServerOptions{TrustedProxies: []string{"127.0.0.1", "::1"}}
}

func (c Config) Clone() Config {
	copyOf := c
	copyOf.Settings = c.Settings.Clone()
	copyOf.Cross = c.Cross.Clone()
	copyOf.Options = c.Options.Clone()
	return copyOf
}

func (o ServerOptions) Clone() ServerOptions {
	o.TrustedProxies = append([]string(nil), o.TrustedProxies...)
	return o
}

// configGroup merges legacy singular keys before canonical plural keys. A
// plural value wins for the same field; unrelated legacy fields are preserved.
func configGroup(section Map, plural, singular string) (Map, error) {
	var result Map
	for _, name := range []string{singular, plural} {
		if value, exists := section[name]; exists {
			fields, ok := config.Section(value)
			if !ok {
				return nil, fmt.Errorf("web.%s must be an object", name)
			}
			result = mergeMap(result, fields)
		}
	}
	return result, nil
}

var serverOptionNames = []string{
	"read_timeout", "read_header_timeout", "write_timeout", "idle_timeout",
	"request_timeout", "shutdown_timeout", "max_header_bytes", "max_body_bytes",
	"max_concurrency", "compress", "trusted_proxies",
}

func parseOptions(section Map, defaults ServerOptions) (ServerOptions, error) {
	// Old flat keys remain valid, but nested option/options fields take priority.
	fields := Map{}
	for _, name := range serverOptionNames {
		if value, exists := section[name]; exists {
			fields[name] = value
		}
	}
	if value, exists := section["trusted_proxy"]; exists {
		if _, present := fields["trusted_proxies"]; !present {
			fields["trusted_proxies"] = value
		}
	}
	for _, name := range []string{"option", "options"} {
		if value, exists := section[name]; exists {
			overlay, ok := config.Section(value)
			if !ok {
				return ServerOptions{}, fmt.Errorf("web.%s must be an object", name)
			}
			for key, value := range overlay {
				if key == "trusted_proxy" {
					if _, present := overlay["trusted_proxies"]; present {
						continue
					}
					key = "trusted_proxies"
				}
				known := false
				for _, candidate := range serverOptionNames {
					if key == candidate {
						known = true
						break
					}
				}
				if !known {
					return ServerOptions{}, fmt.Errorf("web.%s: unknown field %q", name, key)
				}
				fields[key] = value
			}
		}
	}
	return ServerOptions{
		ReadTimeout:       firstDuration(fields["read_timeout"], defaults.ReadTimeout),
		ReadHeaderTimeout: firstDuration(fields["read_header_timeout"], defaults.ReadHeaderTimeout),
		WriteTimeout:      firstDuration(fields["write_timeout"], defaults.WriteTimeout),
		IdleTimeout:       firstDuration(fields["idle_timeout"], defaults.IdleTimeout),
		RequestTimeout:    firstDuration(fields["request_timeout"], defaults.RequestTimeout),
		ShutdownTimeout:   firstDuration(fields["shutdown_timeout"], defaults.ShutdownTimeout),
		MaxHeaderBytes:    int(firstInt64(fields["max_header_bytes"], int64(defaults.MaxHeaderBytes))),
		MaxBodyBytes:      firstInt64(fields["max_body_bytes"], defaults.MaxBodyBytes),
		MaxConcurrency:    int(firstInt64(fields["max_concurrency"], int64(defaults.MaxConcurrency))),
		Compress:          firstBool(fields["compress"], defaults.Compress),
		TrustedProxies:    firstStringList(fields["trusted_proxies"], defaults.TrustedProxies),
	}, nil
}

// removedConfigKeys names configuration that no longer exists, with what to
// do instead, so an old file fails loudly instead of being ignored.
var removedConfigKeys = map[string]string{
	"servers": "one process serves one port; run another process with its own profile",
	"server":  "one process serves one port; run another process with its own profile",
	"sites":   "register web.Site in code",
	"site":    "register web.Site in code",
	"domains": "every host is accepted; a request selects a Site by its host labels",
	"domain":  "every host is accepted; a request selects a Site by its host labels",
	"hosts":   "every host is accepted; a request selects a Site by its host labels",
	"tls":     "terminate TLS in the reverse proxy",
}

func parseConfig(section Map) (Config, error) {
	for _, key := range sortedKeys(removedConfigKeys) {
		if _, exists := section[key]; exists {
			return Config{}, fmt.Errorf("web.%s is not supported: %s", key, removedConfigKeys[key])
		}
	}
	options, err := parseOptions(section, defaultOptions())
	if err != nil {
		return Config{}, err
	}
	settings, err := configGroup(section, "settings", "setting")
	if err != nil {
		return Config{}, err
	}
	cross, _ := config.Section(section["cross"])
	result := Config{
		Host:     config.String(section["host"]),
		Port:     int(config.Int64(section["port"])),
		Static:   config.String(section["static"]),
		Require:  config.Bool(section["require"]),
		Settings: settings,
		Cross:    cross.Clone(),
		Options:  options,
	}
	return result, validateConfig(result)
}

func validateConfig(config Config) error {
	if config.Port < 0 || config.Port > 65535 {
		return fmt.Errorf("web has invalid port %d", config.Port)
	}
	o := config.Options
	if o.ReadTimeout < 0 || o.ReadHeaderTimeout < 0 || o.WriteTimeout < 0 || o.IdleTimeout < 0 || o.RequestTimeout < 0 || o.ShutdownTimeout < 0 {
		return fmt.Errorf("web has a negative timeout")
	}
	if o.MaxHeaderBytes < 0 || o.MaxBodyBytes < 0 || o.MaxConcurrency < 0 {
		return fmt.Errorf("web has a negative request limit")
	}
	return nil
}

func mergeMap(base, overlay Map) Map {
	if base == nil && overlay == nil {
		return nil
	}
	result := base.Clone()
	if result == nil {
		result = Map{}
	}
	for key, value := range overlay {
		result[key] = value
	}
	return result
}

func firstDuration(value any, fallback time.Duration) time.Duration {
	if value == nil {
		return fallback
	}
	d, _ := config.Duration(value)
	return d
}

func firstInt64(value any, fallback int64) int64 {
	if value == nil {
		return fallback
	}
	return config.Int64(value)
}

func firstBool(value any, fallback bool) bool {
	if value == nil {
		return fallback
	}
	return config.Bool(value)
}

func firstStringList(value any, fallback []string) []string {
	if value == nil {
		return append([]string(nil), fallback...)
	}
	return config.Strings(value)
}

func firstPresent(section Map, names ...string) any {
	value, _ := config.First(section, names...)
	return value
}
