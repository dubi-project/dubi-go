package dubi

import (
	"os"
	"path/filepath"
	"testing"

	. "github.com/dubi-project/dubi-go/base"
)

func TestConfigFileIdentityAndConnectionOverride(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	data := `{"dubi":{"project":"file-project","profile":"file-profile","node":"file-node","endpoint":"file:7714","token":"file-token"},"web":{"port":8080}}`
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DUBI_CONFIG", path)
	rt := testRuntime(WithProject("override-project"), WithNode("override-node"), WithProfile("option-profile"), WithEndpoint("override:7714"))
	rt.mu.Lock()
	err := rt.loadConfig()
	rt.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if got, want := rt.Identity(), (Identity{Project: "override-project", Profile: "option-profile", Node: "override-node"}); got != want {
		t.Fatalf("runtime identity = %#v, want %#v", got, want)
	}
	// Options win over the file; the file fills what is still missing.
	if got := rt.Endpoints(); len(got) != 1 || got[0] != "override:7714" {
		t.Fatalf("endpoints = %v", got)
	}
	if !rt.Connected() {
		t.Fatal("file Token was not used")
	}
	config := rt.Config()
	identity := config["dubi"].(Map)
	if _, leaked := identity["token"]; leaked || identity["profile"] != "option-profile" {
		t.Fatalf("delivered identity = %#v", identity)
	}
	if config["web"].(Map)["port"] != float64(8080) {
		t.Fatalf("module config was lost: %#v", config["web"])
	}
}

func TestConfigFileProvidesRuntimeProfile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dubi.json")
	data := `{"dubi":{"profile":"web"},"profiles":{"web":{"include":["core:method:*"]}}}`
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DUBI_CONFIG", path)
	rt := testRuntime()
	Register("user.get", Method{})
	Register("mail.send", Service{})
	if err := rt.Run(); err != nil {
		t.Fatal(err)
	}
	defer rt.End()
	if got, want := entryKeys(rt.Entries()), []string{"core:method:user.get"}; len(got) != len(want) || got[0] != want[0] {
		t.Fatalf("config profile entries = %v, want %v", got, want)
	}
}

func TestTokenAloneUsesDefaultEndpoint(t *testing.T) {
	rt := testRuntime(WithToken("dev-token"))
	if !rt.Connected() {
		t.Fatal("a Token without an endpoint must count as connected")
	}
	if got := rt.Endpoints(); len(got) != 1 || got[0] != DefaultEndpoint {
		t.Fatalf("endpoints = %v, want %s", got, DefaultEndpoint)
	}
	if rt := testRuntime(WithEndpoint("https://dubi.example:7714")); rt.Connected() {
		t.Fatal("an endpoint without a Token must not count as connected")
	}
}
