package web

import (
	"reflect"
	"testing"
	"time"

	. "github.com/dubi-project/dubi-go/base"
)

func TestOptionsAliases(t *testing.T) {
	config, err := parseConfig(Map{
		"read_timeout": "30s", // Legacy flat values are the lowest priority.
		"option":       Map{"read_timeout": "20s", "write_timeout": "40s", "trusted_proxy": []any{"10.0.0.1"}},
		"options": Map{
			"read_timeout": "10s", "read_header_timeout": "2s", "compress": true,
			"max_body_bytes": 4096, "max_concurrency": 16,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	options := config.Options
	if options.ReadTimeout != 10*time.Second || options.WriteTimeout != 40*time.Second || options.ReadHeaderTimeout != 2*time.Second {
		t.Fatalf("alias priority: %+v", options)
	}
	if !reflect.DeepEqual(options.TrustedProxies, []string{"10.0.0.1"}) {
		t.Fatalf("legacy proxy alias did not replace the default: %v", options.TrustedProxies)
	}
	clone := config.Clone()
	clone.Options.TrustedProxies[0] = "cloned"
	if config.Options.TrustedProxies[0] != "10.0.0.1" {
		t.Fatal("Clone shares options with original")
	}
}

func TestSettingsMergeWebSiteAndAliases(t *testing.T) {
	config, err := parseConfig(Map{
		"setting":  Map{"legacy": true, "shared": "legacy"},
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
	want := Map{"legacy": true, "root": true, "site": true, "shared": "site"}
	if !reflect.DeepEqual(settings, want) {
		t.Fatalf("merged settings = %v, want %v", settings, want)
	}
	if config.Settings["shared"] != "root" {
		t.Fatal("site merge mutated web settings")
	}
}

func TestOptionsAndSettingsRejectMalformedGroups(t *testing.T) {
	for _, section := range []Map{
		{"option": "bad"}, {"options": []any{}}, {"setting": false}, {"settings": 1},
		{"options": Map{"read_header_timeuot": "1s"}},
		{"options": Map{"read_timeout": "-1s"}},
		{"options": Map{"max_concurrency": -1}},
	} {
		if _, err := parseConfig(section); err == nil {
			t.Errorf("accepted malformed group: %v", section)
		}
	}
}
