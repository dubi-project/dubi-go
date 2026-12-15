package config

import (
	"fmt"
	"strings"

	. "github.com/dubi-project/dubi-go/base"
)

// Profile reads the "profile" section: what this process loads.
//
//	profile:
//	  include: ["web:*"]
//	  exclude: ["web:*:admin.*"]
//
// Any other key is an error, so a misspelled filter never loads everything.
func Profile(raw any) (include, exclude []string, err error) {
	section, ok := Section(raw)
	if !ok {
		return nil, nil, fmt.Errorf("profile must be an object with include and exclude")
	}
	for key, value := range section {
		patterns, err := profilePatterns(key, value)
		if err != nil {
			return nil, nil, err
		}
		switch key {
		case "include":
			include = patterns
		case "exclude":
			exclude = patterns
		default:
			return nil, nil, fmt.Errorf("profile.%s is not supported; use include and exclude", key)
		}
	}
	return include, exclude, nil
}

// profilePatterns reads one pattern or a list of them; blanks are dropped.
func profilePatterns(field string, raw any) ([]string, error) {
	var values []any
	switch item := raw.(type) {
	case nil:
	case string:
		values = []any{item}
	case []any:
		values = item
	case []string:
		for _, value := range item {
			values = append(values, value)
		}
	case Map:
		return nil, fmt.Errorf("profile.%s is not supported; use include and exclude", field)
	default:
		return nil, fmt.Errorf("profile.%s must be a string or a list", field)
	}
	var result []string
	for _, value := range values {
		text, ok := value.(string)
		if !ok {
			return nil, fmt.Errorf("profile.%s must contain strings", field)
		}
		if text = strings.TrimSpace(text); text != "" {
			result = append(result, text)
		}
	}
	return result, nil
}
