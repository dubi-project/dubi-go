package web

import (
	"reflect"
	"testing"

	. "github.com/dubi-project/dubi-go/base"
)

func TestConfigCloneDoesNotShareOptions(t *testing.T) {
	config, err := parseConfig(Map{"options": Map{"trusted_proxies": []any{"10.0.0.1"}}})
	if err != nil {
		t.Fatal(err)
	}
	clone := config.Clone()
	clone.Options.TrustedProxies[0] = "cloned"
	if config.Options.TrustedProxies[0] != "10.0.0.1" {
		t.Fatal("Clone shares options with original")
	}
}

func TestSettingsMergeWebAndSite(t *testing.T) {
	config, err := parseConfig(Map{
		"settings": Map{"root": true, "shared": "root"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if config.Settings["shared"] != "root" {
		t.Fatalf("plural settings lost: %v", config.Settings)
	}
	server := newServerState(config, map[string]Site{"api": {Settings: Map{"site": true, "shared": "site"}}})
	settings := server.settingsForSite("api")
	want := Map{"root": true, "site": true, "shared": "site"}
	if !reflect.DeepEqual(settings, want) {
		t.Fatalf("merged settings = %v, want %v", settings, want)
	}
	if config.Settings["shared"] != "root" {
		t.Fatal("site merge mutated web settings")
	}
}

func TestOptionsAndSettingsRejectMalformedGroups(t *testing.T) {
	for _, section := range []Map{
		{"options": "bad"}, {"options": []any{}}, {"settings": false}, {"settings": 1},
		{"options": Map{"read_header_timeuot": "1s"}},
		{"options": Map{"trusted_proxy": "10.0.0.1"}},
		{"options": Map{"read_timeout": "-1s"}},
		{"options": Map{"max_concurrency": -1}},
	} {
		if _, err := parseConfig(section); err == nil {
			t.Errorf("accepted malformed group: %v", section)
		}
	}
}
