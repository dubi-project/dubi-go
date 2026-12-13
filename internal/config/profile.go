package config

import (
	"fmt"
	"strings"

	. "github.com/dubi-project/dubi-go/base"
)

// Profile is a Profile definition read from configuration.
type Profile struct {
	Include  []string
	Exclude  []string
	Profiles []string
}

// Profiles reads dynamic Profile definitions from configuration.
// The top-level "profiles" section is preferred; "profile" and the nested
// dubi.profiles section are accepted as compatible forms for small configs.
func Profiles(config Map) (map[string]Profile, error) {
	profiles := make(map[string]Profile)
	if section, ok := Section(config["dubi"]); ok {
		for _, key := range []string{"profile", "profiles"} {
			if raw, exists := profileField(section, key); exists {
				if _, isSection := Section(raw); !isSection {
					continue
				}
				if err := decodeProfileSection(profiles, raw); err != nil {
					return nil, err
				}
			}
		}
	}
	for _, key := range []string{"profile", "profiles"} {
		raw, exists := config[key]
		if !exists {
			continue
		}
		if _, ok := Section(raw); !ok {
			continue
		}
		if err := decodeProfileSection(profiles, raw); err != nil {
			return nil, err
		}
	}
	return profiles, nil
}

func decodeProfileSection(target map[string]Profile, raw any) error {
	section, ok := Section(raw)
	if !ok {
		return fmt.Errorf("profiles must be an object")
	}
	for rawName, rawProfile := range section {
		name := strings.TrimSpace(rawName)
		if name == "" {
			return fmt.Errorf("profile name is empty")
		}
		profile, err := decodeProfile(name, rawProfile)
		if err != nil {
			return err
		}
		target[name] = profile
	}
	return nil
}

func decodeProfile(name string, raw any) (Profile, error) {
	if text, ok := raw.(string); ok {
		text = strings.TrimSpace(text)
		if text == "" {
			return Profile{}, nil
		}
		return Profile{Include: []string{text}}, nil
	}
	if _, ok := raw.([]any); ok {
		include, err := profilePatterns(name, "include", raw)
		return Profile{Include: include}, err
	}
	if values, ok := raw.([]string); ok {
		include := cleanProfilePatterns(values)
		return Profile{Include: include}, nil
	}
	section, ok := Section(raw)
	if !ok {
		return Profile{}, fmt.Errorf("profile %q must be an object, string, or list", name)
	}
	profile := Profile{}
	for _, field := range []struct {
		name    string
		aliases []string
		target  *[]string
	}{
		{name: "include", aliases: []string{"include", "includes"}, target: &profile.Include},
		{name: "exclude", aliases: []string{"exclude", "excludes"}, target: &profile.Exclude},
		{name: "profiles", aliases: []string{"profiles", "extends", "parents"}, target: &profile.Profiles},
	} {
		rawValue, exists := profileField(section, field.aliases...)
		if !exists {
			continue
		}
		values, err := profilePatterns(name, field.name, rawValue)
		if err != nil {
			return Profile{}, err
		}
		*field.target = values
	}
	return profile, nil
}

func profilePatterns(profileName, field string, raw any) ([]string, error) {
	switch values := raw.(type) {
	case string:
		value := strings.TrimSpace(values)
		if value == "" {
			return nil, nil
		}
		return []string{value}, nil
	case []string:
		return cleanProfilePatterns(values), nil
	case []any:
		result := make([]string, 0, len(values))
		for _, value := range values {
			text, ok := value.(string)
			if !ok {
				return nil, fmt.Errorf("profile %q field %q must contain strings", profileName, field)
			}
			if text = strings.TrimSpace(text); text != "" {
				result = append(result, text)
			}
		}
		return result, nil
	default:
		return nil, fmt.Errorf("profile %q field %q must be a string or list", profileName, field)
	}
}

func cleanProfilePatterns(values []string) []string {
	result := make([]string, 0, len(values))
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			result = append(result, value)
		}
	}
	return result
}

func profileField(section Map, names ...string) (any, bool) {
	for _, name := range names {
		for key, value := range section {
			if strings.EqualFold(key, name) {
				return value, true
			}
		}
	}
	return nil, false
}
