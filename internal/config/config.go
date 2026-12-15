// Package config reads the startup configuration: a local file, DUBI_CONFIG_*
// environment variables and --config.* flags, merged in that order. It also
// parses the connection, identity and Profile settings. Nothing here touches
// process state; the dubi package applies the results.
package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"
	. "github.com/dubi-project/dubi-go/base"
	"gopkg.in/yaml.v3"
)

var fileNames = []string{
	"config.json", "config.toml", "config.yaml", "config.yml",
	"dubi.json", "dubi.toml", "dubi.yaml", "dubi.yml",
}

// Load reads the configuration file, then applies DUBI_CONFIG_* variables
// and --config.* flags on top.
func Load() (Map, error) {
	config, err := loadFile()
	if err != nil {
		return nil, err
	}
	Override(config)
	return config, nil
}

// Override applies DUBI_CONFIG_* variables and --config.* flags to config.
func Override(config Map) {
	Merge(config, loadEnvironment())
	Merge(config, loadArguments())
}

func loadFile() (Map, error) {
	path := filePath()
	if path == "" {
		return Map{}, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("dubi: read config %q: %w", path, err)
	}
	config, err := Decode(data, filepath.Ext(path))
	if err != nil {
		return nil, fmt.Errorf("dubi: decode config %q: %w", path, err)
	}
	return config, nil
}

func filePath() string {
	if path := commandOption("config"); path != "" {
		return path
	}
	if path := strings.TrimSpace(os.Getenv("DUBI_CONFIG")); path != "" {
		return path
	}
	process := strings.TrimSuffix(filepath.Base(os.Args[0]), filepath.Ext(os.Args[0]))
	candidates := append([]string{}, fileNames...)
	if process != "" {
		for _, ext := range []string{".json", ".toml", ".yaml", ".yml"} {
			candidates = append(candidates, process+ext)
		}
	}
	for _, candidate := range candidates {
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
	}
	return ""
}

// Decode parses a configuration file by its extension.
func Decode(data []byte, extension string) (Map, error) {
	var value any
	var err error
	switch strings.ToLower(extension) {
	case ".json":
		err = json.Unmarshal(data, &value)
	case ".toml":
		err = toml.Unmarshal(data, &value)
	case ".yaml", ".yml":
		err = yaml.Unmarshal(data, &value)
	default:
		return nil, fmt.Errorf("unsupported config format %q", extension)
	}
	if err != nil {
		return nil, err
	}
	result, ok := Normalize(value).(Map)
	if !ok {
		return nil, fmt.Errorf("config root must be an object")
	}
	return result, nil
}

// Normalize turns decoded maps into Map, recursively.
func Normalize(value any) any {
	switch item := value.(type) {
	case map[string]any:
		result := Map{}
		for key, value := range item {
			result[key] = Normalize(value)
		}
		return result
	case map[any]any:
		result := Map{}
		for key, value := range item {
			result[fmt.Sprint(key)] = Normalize(value)
		}
		return result
	case []any:
		result := make([]any, len(item))
		for i, value := range item {
			result[i] = Normalize(value)
		}
		return result
	default:
		return value
	}
}

// Clone makes a detached configuration snapshot. Configuration is
// dynamic by design, so a shallow map copy would still let one module mutate a
// nested section observed by another module or by Runtime.Config.
func Clone(value Map) Map {
	if value == nil {
		return nil
	}
	out := make(Map, len(value))
	for key, item := range value {
		out[key] = CloneValue(item)
	}
	return out
}

// CloneValue deep-copies one configuration value.
func CloneValue(value any) any {
	switch item := value.(type) {
	case Map:
		return Clone(item)
	case map[string]any:
		out := make(map[string]any, len(item))
		for key, value := range item {
			out[key] = CloneValue(value)
		}
		return out
	case map[any]any:
		out := make(map[any]any, len(item))
		for key, value := range item {
			out[key] = CloneValue(value)
		}
		return out
	case []any:
		out := make([]any, len(item))
		for index, value := range item {
			out[index] = CloneValue(value)
		}
		return out
	case List:
		out := make(List, len(item))
		for index, value := range item {
			out[index] = CloneValue(value)
		}
		return out
	case []string:
		return append([]string(nil), item...)
	case []byte:
		return append([]byte(nil), item...)
	case []Map:
		out := make([]Map, len(item))
		for index, value := range item {
			out[index] = Clone(value)
		}
		return out
	default:
		return value
	}
}

// Merge copies src into dst, merging nested sections.
func Merge(dst, src Map) {
	for key, value := range src {
		if left, ok := dst[key].(Map); ok {
			if right, ok := value.(Map); ok {
				Merge(left, right)
				continue
			}
		}
		dst[key] = value
	}
}

func loadEnvironment() Map {
	result := Map{}
	for _, item := range os.Environ() {
		parts := strings.SplitN(item, "=", 2)
		if len(parts) != 2 || !strings.HasPrefix(parts[0], "DUBI_CONFIG_") {
			continue
		}
		SetPath(result, strings.TrimPrefix(parts[0], "DUBI_CONFIG_"), parseValue(parts[1]))
	}
	return result
}

func loadArguments() Map {
	result := Map{}
	for i, arg := range os.Args[1:] {
		if !strings.HasPrefix(arg, "--config.") && !strings.HasPrefix(arg, "--config-") {
			continue
		}
		key, value := "", ""
		if strings.Contains(arg, "=") {
			parts := strings.SplitN(arg, "=", 2)
			key, value = parts[0], parts[1]
		} else if i+1 < len(os.Args[1:]) {
			key, value = arg, os.Args[1:][i+1]
		}
		key = strings.TrimPrefix(strings.TrimPrefix(key, "--config."), "--config-")
		key = strings.ReplaceAll(key, "-", ".")
		if key != "" {
			SetPath(result, key, parseValue(value))
		}
	}
	return result
}

func commandOption(name string) string {
	args := os.Args[1:]
	for i, arg := range args {
		if arg == "--"+name && i+1 < len(args) {
			return args[i+1]
		}
		if strings.HasPrefix(arg, "--"+name+"=") {
			return strings.TrimPrefix(arg, "--"+name+"=")
		}
	}
	return ""
}

// SetPath sets a dotted or underscored path, creating sections.
func SetPath(target Map, path string, value any) {
	parts := strings.FieldsFunc(strings.ToLower(path), func(r rune) bool { return r == '_' || r == '.' })
	if len(parts) == 0 {
		return
	}
	current := target
	for _, part := range parts[:len(parts)-1] {
		next, ok := current[part].(Map)
		if !ok {
			next = Map{}
			current[part] = next
		}
		current = next
	}
	current[parts[len(parts)-1]] = value
}

func parseValue(value string) any {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	if parsed, err := strconv.ParseBool(value); err == nil {
		return parsed
	}
	if parsed, err := strconv.ParseInt(value, 10, 64); err == nil {
		return parsed
	}
	if parsed, err := strconv.ParseFloat(value, 64); err == nil {
		return parsed
	}
	return value
}

// String returns a trimmed string value, or "" for any other type.
func String(value any) string {
	if text, ok := value.(string); ok {
		return strings.TrimSpace(text)
	}
	return ""
}

// Section returns value as a configuration section.
func Section(value any) (Map, bool) {
	switch item := value.(type) {
	case Map:
		return item, true
	case map[string]any:
		return Normalize(item).(Map), true
	default:
		return nil, false
	}
}

// Strings reads a string or a list of strings; items may hold
// comma-separated values.
func Strings(value any) []string {
	switch item := value.(type) {
	case string:
		return SplitList([]string{item})
	case []any:
		values := make([]string, 0, len(item))
		for _, value := range item {
			if text, ok := value.(string); ok {
				values = append(values, text)
			}
		}
		return SplitList(values)
	case []string:
		return SplitList(item)
	default:
		return nil
	}
}
