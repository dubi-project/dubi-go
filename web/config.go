package web

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	. "github.com/dubi-project/dubi-go/base"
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
			fields, ok := asMap(value)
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
			overlay, ok := asMap(value)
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
	config := Config{
		Host:     stringValue(section["host"]),
		Port:     intValue(section["port"]),
		Static:   stringValue(section["static"]),
		Require:  boolValue(section["require"]),
		Settings: settings,
		Cross:    mapValue(section["cross"]),
		Options:  options,
	}
	return config, validateConfig(config)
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

func asMap(value any) (Map, bool) {
	switch item := value.(type) {
	case Map:
		return item, true
	case map[string]any:
		result := Map{}
		for key, value := range item {
			result[key] = value
		}
		return result, true
	default:
		return nil, false
	}
}

func mapValue(value any) Map {
	mapped, ok := asMap(value)
	if !ok {
		return nil
	}
	return mapped.Clone()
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

func stringValue(value any) string {
	text, _ := value.(string)
	return strings.TrimSpace(text)
}

func intValue(value any) int {
	switch item := value.(type) {
	case int:
		return item
	case int64:
		return int(item)
	case float64:
		return int(item)
	case string:
		value, _ := strconv.Atoi(strings.TrimSpace(item))
		return value
	default:
		return 0
	}
}

func int64Value(value any) int64 {
	switch item := value.(type) {
	case int:
		return int64(item)
	case int8:
		return int64(item)
	case int16:
		return int64(item)
	case int32:
		return int64(item)
	case int64:
		return item
	case uint:
		return int64(item)
	case uint64:
		return int64(item)
	case float64:
		return int64(item)
	case string:
		parsed, _ := strconv.ParseInt(strings.TrimSpace(item), 10, 64)
		return parsed
	default:
		return 0
	}
}

func durationValue(value any) time.Duration {
	switch item := value.(type) {
	case time.Duration:
		return item
	case int:
		return time.Duration(item) * time.Second
	case int64:
		return time.Duration(item) * time.Second
	case float64:
		return time.Duration(item * float64(time.Second))
	case string:
		parsed, err := time.ParseDuration(strings.TrimSpace(item))
		if err == nil {
			return parsed
		}
	}
	return 0
}

func firstDuration(value any, fallback time.Duration) time.Duration {
	if value == nil {
		return fallback
	}
	return durationValue(value)
}

func firstInt64(value any, fallback int64) int64 {
	if value == nil {
		return fallback
	}
	return int64Value(value)
}

func firstBool(value any, fallback bool) bool {
	if value == nil {
		return fallback
	}
	return boolValue(value)
}

func firstStringList(value any, fallback []string) []string {
	if value == nil {
		return append([]string(nil), fallback...)
	}
	return stringList(value)
}

func boolValue(value any) bool {
	switch item := value.(type) {
	case bool:
		return item
	case string:
		parsed, _ := strconv.ParseBool(strings.TrimSpace(item))
		return parsed
	default:
		return false
	}
}

func firstPresent(section Map, names ...string) any {
	for _, name := range names {
		if value, ok := section[name]; ok {
			return value
		}
	}
	return nil
}

func stringList(value any) []string {
	switch item := value.(type) {
	case string:
		if item = strings.TrimSpace(item); item != "" {
			return []string{item}
		}
	case []string:
		return cleanStrings(item)
	case []any:
		result := make([]string, 0, len(item))
		for _, value := range item {
			if text, ok := value.(string); ok && strings.TrimSpace(text) != "" {
				result = append(result, strings.TrimSpace(text))
			}
		}
		return result
	}
	return nil
}

func cleanStrings(values []string) []string {
	result := make([]string, 0, len(values))
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			result = append(result, value)
		}
	}
	return result
}
