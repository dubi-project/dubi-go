package dubi

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	. "github.com/dubi-project/dubi-go/base"
)

func TestProfileSectionWinsOverCode(t *testing.T) {
	rt := testRuntime(WithProfile("web"))
	rt.config = Map{"profile": Map{"include": "core:method:*", "exclude": []any{"core:method:internal"}}}
	rt.configLoaded = true
	Register("web", Profile{Include: []string{"core:service:*"}})
	Register("user.get", Method{})
	Register("internal", Method{})
	Register("mail.send", Service{})

	if err := rt.Setup(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got, want := entryKeys(rt.Entries()), []string{"core:method:user.get"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("configured profile entries = %v, want %v", got, want)
	}
}

func TestCodeProfilesInheritAndDetectCycles(t *testing.T) {
	profiles := map[string]Profile{
		"base": {Include: []string{"core:method:*"}},
		"web":  {Profiles: []string{"base"}, Exclude: []string{"core:method:internal"}},
		"one":  {Profiles: []string{"two"}},
		"two":  {Profiles: []string{"one"}},
	}
	web, err := resolveProfiles(profiles, "web")
	if err != nil || !web.matches("core:method:user.get") || web.matches("core:method:internal") || web.matches("core:service:mail") {
		t.Fatalf("web = %+v, %v", web, err)
	}
	if _, err := resolveProfiles(profiles, "one"); err == nil {
		t.Fatal("expected profile inheritance cycle error")
	}
}

func TestFlagProfileWinsOverCode(t *testing.T) {
	rt := testRuntime()
	rt.identity.Profile, rt.profileSet, rt.profileFixed = "worker", true, true // --profile worker
	WithProfile("web")(rt)
	Register("web", Profile{})
	Register("worker", Profile{})
	if err := rt.Run("web"); err != nil {
		t.Fatal(err)
	}
	defer rt.End()
	if got := rt.Identity().Profile; got != "worker" {
		t.Fatalf("profile = %q, want worker", got)
	}
}

// TestRemoteConfig covers what DUBI Config decides at startup.
func TestRemoteConfig(t *testing.T) {
	const methods, services = "core:method:user.get", "core:service:mail.send"
	all := []string{services, methods} // by name
	cases := []struct {
		name    string
		configs map[string]string
		project string
		profile string
		code    bool // "web" is also registered, loading only services
		want    []string
		level   string // log.level
		fail    string
	}{
		{name: "nothing configured", want: all, level: "warn"},
		{name: "project layer", configs: map[string]string{"/default": `{"log":{"level":"error"}}`}, want: all, level: "error"},
		{name: "no profile ignores the section", configs: map[string]string{"/default": `{"profile":{"include":["core:method:*"]}}`}, want: all, level: "warn"},
		{name: "profile key", project: "orders", profile: "web", code: true, level: "error", want: []string{methods},
			configs: map[string]string{"/orders": `{"log":{"level":"info"}}`, "/orders/web": `{"log":{"level":"error"},"profile":{"include":["core:method:*"]}}`}},
		{name: "profile key without a section, defined in code", profile: "web", code: true, configs: map[string]string{"/default/web": `{}`}, want: []string{services}, level: "warn"},
		{name: "profile key without a section", profile: "web", configs: map[string]string{"/default/web": `{}`}, want: all, level: "warn"},
		{name: "only in code", profile: "web", code: true, want: []string{services}, level: "warn"},
		{name: "project section does not define a profile", profile: "web", configs: map[string]string{"/default": `{"profile":{"include":["core:method:*"]}}`}, fail: `profile "web" not found`},
		{name: "unknown profile", profile: "wbe", code: true, fail: `profile "wbe" not found`},
		{name: "misspelled filter", profile: "web", configs: map[string]string{"/default/web": `{"profile":{"includes":["x"]}}`}, fail: "profile.includes"},
		{name: "unreadable layer", configs: map[string]string{"/default": `not an object`}, fail: "read config"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.json")
			if err := os.WriteFile(path, []byte(`{"log":{"level":"warn"}}`), 0600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("DUBI_CONFIG", path)
			f := newFakeDubi(t)
			f.configs = c.configs
			rt := f.connect(t)
			Configure(WithProject(c.project), WithProfile(c.profile))
			if c.code {
				Register("web", Profile{Include: []string{"core:service:*"}})
			}
			Register("user.get", Method{})
			Register("mail.send", Service{})
			err := rt.Setup(context.Background())
			if c.fail != "" {
				if err == nil || !strings.Contains(err.Error(), c.fail) {
					t.Fatalf("err = %v, want %q", err, c.fail)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := entryKeys(rt.Entries()); !reflect.DeepEqual(got, c.want) {
				t.Fatalf("entries = %v, want %v", got, c.want)
			}
			if got := rt.Config()["log"].(Map)["level"]; got != c.level {
				t.Fatalf("log.level = %v, want %s", got, c.level)
			}
		})
	}
}

func TestOverridesWinOverRemoteConfig(t *testing.T) {
	t.Setenv("DUBI_CONFIG_WEB_PORT", "9300")
	t.Setenv("DUBI_CONFIG_DUBI_TOKEN", "secret")
	f := newFakeDubi(t)
	f.configs = map[string]string{"/default": `{"web":{"port":9000,"host":"127.0.0.1"},"dubi":{"project":"other"}}`}
	rt := f.connect(t)
	if err := rt.Setup(context.Background()); err != nil {
		t.Fatal(err)
	}
	web := rt.Config()["web"].(Map)
	if web["port"] != int64(9300) || web["host"] != "127.0.0.1" {
		t.Fatalf("web = %v", web)
	}
	dubi := rt.Config()["dubi"].(Map)
	if _, leaked := dubi["token"]; leaked || dubi["project"] != "default" {
		t.Fatalf("dubi = %v", dubi)
	}
}

func entryKeys(entries []Entry) []string {
	keys := make([]string, 0, len(entries))
	for _, entry := range entries {
		keys = append(keys, entry.Key())
	}
	return keys
}
