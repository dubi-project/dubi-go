package dubi

import (
	"context"
	"strings"
	"testing"
)

func TestIdentityCommandLineOverridesEnvironment(t *testing.T) {
	env := map[string]string{
		"DUBI_TENANT": "env-tenant", "DUBI_PROJECT": "env-project",
		"DUBI_PROFILE": "env-profile", "DUBI_NODE": "env-node",
	}
	getenv := func(name string) string { return env[name] }
	// The Tenant is bound to the Token; it is never read from configuration.
	identity := parseIdentity(nil, getenv)
	if identity != (Identity{Project: "env-project", Profile: "env-profile", Node: "env-node"}) {
		t.Fatalf("environment identity = %#v", identity)
	}
	identity = parseIdentity([]string{"--tenant=cli-tenant", "--project", "cli-project", "--profile", "cli-profile", "--node=cli-node"}, getenv)
	if identity != (Identity{Project: "cli-project", Profile: "cli-profile", Node: "cli-node"}) {
		t.Fatalf("command line identity = %#v", identity)
	}
	identity = parseIdentity([]string{"--profile=", "--", "--project=ignored"}, getenv)
	if identity.Profile != "" || identity.Project != "env-project" {
		t.Fatalf("explicit empty profile and argument terminator = %#v", identity)
	}
}

func TestRuntimeEmptyRunProfileOverridesWithProfile(t *testing.T) {
	rt := testRuntime(WithProfile("missing"))
	Register("included", Method{})
	if err := rt.Run(""); err != nil {
		t.Fatal(err)
	}
	defer rt.End()
	if rt.Identity().Profile != "" || len(rt.Entries()) == 0 {
		t.Fatalf("empty Run profile did not load all entries: %#v", rt.Identity())
	}
}

func TestRuntimeNodeDefaultsAreShared(t *testing.T) {
	first := testRuntime().Identity().Node
	second := testRuntime().Identity().Node
	if first == "" || first != second {
		t.Fatal("runtimes must inherit the same nonempty process node ID")
	}
	web := testRuntime(WithProfile("web")).Identity().Node
	if !strings.HasPrefix(first, "node-") || web != "web"+strings.TrimPrefix(first, "node") {
		t.Fatalf("Profile node = %q, default node = %q", web, first)
	}
	t.Cleanup(Reset)
}

func TestMetaRequestIDsAreUnique(t *testing.T) {
	first := NewContext(context.Background()).Id()
	second := NewContext(context.Background()).Id()
	if first == "" || second == "" || first == second {
		t.Fatalf("request IDs are not unique: %q and %q", first, second)
	}
}

func TestRuntimeIdentityOptionsAndRunProfile(t *testing.T) {
	rt := testRuntime(
		withTenant("tenant-a"),
		WithProject("worker"),
		WithProfile("default"),
		WithNode("node-a"),
	)
	identity := rt.Identity()
	if identity.Tenant != "tenant-a" || identity.Project != "worker" || identity.Profile != "default" || identity.Node != "node-a" {
		t.Fatalf("identity = %#v", identity)
	}
	Register("default", Profile{})
	if err := rt.Run(); err != nil {
		t.Fatal(err)
	}
	if got := rt.Identity().Profile; got != "default" {
		t.Fatalf("default profile = %q", got)
	}
	if err := rt.End(); err != nil {
		t.Fatal(err)
	}

	rt = testRuntime(WithProfile("default"))
	Register("web", Profile{})
	if err := rt.Run("web"); err != nil {
		t.Fatal(err)
	}
	if got := rt.Identity().Profile; got != "web" {
		t.Fatalf("Run profile = %q", got)
	}
	if err := rt.End(); err != nil {
		t.Fatal(err)
	}
}

func TestProjectNamesDefaultResources(t *testing.T) {
	testRuntime(WithProject("shop"))
	t.Cleanup(Reset)
	ctx := NewContext(context.Background())
	if got := ctx.Cache.baseName(); got != "shop" {
		t.Fatalf("default Cachebase = %q, want shop", got)
	}
	if got := ctx.Cache.Base("default").baseName(); got != "default" {
		t.Fatalf(`Cache.Base("default") = %q, want the Tenant default`, got)
	}
	if got := logs.baseName("", proc().Identity().Project); got != "shop" {
		t.Fatalf("default Logbase = %q, want shop", got)
	}
	if got := serviceGroup("", proc().Identity()); got != "shop" {
		t.Fatalf("BUS group = %q", got)
	}
	testRuntime()
	if err := proc().loadConfig(); err != nil {
		t.Fatal(err)
	}
	if got := proc().Identity().Project; got != DefaultProject {
		t.Fatalf("Project = %q, want %q", got, DefaultProject)
	}
	if got := NewContext(context.Background()).Cache.baseName(); got != DefaultProject {
		t.Fatalf("default Project Cache = %q, want the Tenant default", got)
	}
}
