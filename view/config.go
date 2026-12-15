package view

import (
	"fmt"
	"maps"
	"strings"

	. "github.com/dubi-project/dubi-go/base"
	conf "github.com/dubi-project/dubi-go/internal/config"
)

type Config struct {
	Root     string
	Shared   string
	Left     string
	Right    string
	Cache    bool
	Settings Map
}

func defaultConfig() Config {
	return Config{Root: "asset/views", Shared: "shared", Left: "{%", Right: "%}", Cache: true}
}

func parseConfig(global Map) (Config, error) {
	config := defaultConfig()
	raw, exists := global["view"]
	if !exists {
		return config, nil
	}
	section, ok := conf.Section(raw)
	if !ok {
		return config, fmt.Errorf("view: config must be an object")
	}
	for key, field := range map[string]*string{"root": &config.Root, "shared": &config.Shared, "left": &config.Left, "right": &config.Right} {
		if value, exists := section[key]; exists {
			text, ok := value.(string)
			if !ok {
				return config, fmt.Errorf("view: %s must be a string", key)
			}
			*field = text
		}
	}
	if strings.TrimSpace(config.Root) == "" || config.Left == "" || config.Right == "" {
		return config, fmt.Errorf("view: root and delimiters must not be empty")
	}
	if config.Shared != "" && !validName(config.Shared) {
		return config, fmt.Errorf("view: shared must be a relative resource path")
	}
	if value, exists := section["cache"]; exists {
		var ok bool
		config.Cache, ok = value.(bool)
		if !ok {
			return config, fmt.Errorf("view: cache must be a boolean")
		}
	}
	config.Settings = Map{}
	if _, exists := section["setting"]; exists {
		return config, fmt.Errorf("view: setting is not supported: use settings")
	}
	if value, exists := section["settings"]; exists {
		settings, ok := conf.Section(value)
		if !ok {
			return config, fmt.Errorf("view: settings must be an object")
		}
		maps.Copy(config.Settings, settings.Clone())
	}
	return config, nil
}
