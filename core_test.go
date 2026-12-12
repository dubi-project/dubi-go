package dubi

import (
	"context"
	"errors"
	"fmt"
	"testing"

	. "github.com/dubi-project/dubi-go/base"
)

func TestMethodAndServiceInvocation(t *testing.T) {
	rt := testRuntime()
	Register("math.add", Method{Action: func(ctx *Context) (Map, Res) {
		left, _ := ctx.Args["left"].(int)
		right, _ := ctx.Args["right"].(int)
		return Map{"sum": left + right, "request": ctx.Id()}, nil
	}})
	Register("mail.send", Service{Action: func(ctx *Context) Map {
		return Map{"name": ctx.Input["name"]}
	}})

	ctx := context.Background()
	if err := rt.Setup(ctx); err != nil {
		t.Fatal(err)
	}
	if err := rt.Open(ctx); err != nil {
		t.Fatal(err)
	}
	if err := rt.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer rt.End()

	meta := NewContext(context.Background())
	data := meta.Invoke("math.add", Map{"left": 2, "right": 3})
	if !meta.InvokeOK("math.add", Map{"left": 1, "right": 1}) {
		t.Fatalf("method result = %#v", meta.Result())
	}
	if data["sum"] != 5 {
		t.Fatalf("method data = %#v", data)
	}
	if data["request"] == "" {
		t.Fatal("method did not receive Meta")
	}

	data = meta.Invoke("mail.send", Map{"name": "dubi"})
	if data["name"] != "dubi" {
		t.Fatalf("service data = %#v", data)
	}

	if _, result := rt.Execute(meta, "mail.send", nil); result == nil || result.OK() {
		t.Fatalf("Execute accepted a Service: %#v", result)
	}
}

func TestMethodProfileUsesCoreScope(t *testing.T) {
	rt := testRuntime()
	Register("web", Profile{Include: []string{"core:method:*"}})
	Register("user.get", Method{Action: func(*Context) Map { return Map{"ok": true} }})
	Register("mail.send", Service{Action: func(*Context) Map { return Map{"ok": true} }})

	if err := rt.Run("web"); err != nil {
		t.Fatal(err)
	}
	defer rt.End()
	if len(rt.Entries()) != 1 || rt.Entries()[0].Key() != "core:method:user.get" {
		t.Fatalf("profile entries = %#v", rt.Entries())
	}
}

func TestMethodAndServiceSettingsAreCopiedIntoContext(t *testing.T) {
	rt := testRuntime()
	methodSettings := Map{"kind": "method"}
	serviceSettings := Map{"kind": "service"}
	action := func(ctx *Context) Map {
		kind := ctx.Settings["kind"]
		ctx.Settings["kind"] = "changed"
		return Map{"kind": kind}
	}
	Register("settings.method", Method{Settings: methodSettings, Action: action})
	Register("settings.service", Service{Settings: serviceSettings, Action: action})
	if err := rt.Run(""); err != nil {
		t.Fatal(err)
	}
	defer rt.End()
	for i := 0; i < 2; i++ {
		for name, want := range map[string]string{"settings.method": "method", "settings.service": "service"} {
			if data := NewContext(context.Background()).Invoke(name); data["kind"] != want {
				t.Fatalf("%s context settings: %v", name, data)
			}
		}
	}
	if methodSettings["kind"] != "method" || serviceSettings["kind"] != "service" {
		t.Fatal("context mutated registration settings")
	}
}

func TestMethodSupportsDynamicErrorReturns(t *testing.T) {
	rt := testRuntime()
	Register("dynamic", Method{Action: func(*Context) (any, error) {
		return map[string]any{"ok": true}, nil
	}})
	Register("broken", Service{Action: func(*Context) (Map, error) {
		return nil, errors.New("service failed")
	}})
	if err := rt.Setup(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer rt.Close(context.Background())

	meta := NewContext(context.Background())
	data := meta.Invoke("dynamic")
	if data["ok"] != true || meta.Result() == nil || meta.Result().Fail() {
		t.Fatalf("dynamic return = %#v, %v", data, meta.Result())
	}
	if data := meta.Invoke("broken"); data != nil || meta.Result() == nil || meta.Result().OK() || meta.Result().Error() != "service failed" {
		t.Fatalf("error return = %#v, %v", data, meta.Result())
	}
}

func TestMethodMapsArgsAndData(t *testing.T) {
	rt := testRuntime()
	Register("user.get", Method{
		Args: Vars{"id": {Type: "int", Required: true}},
		Data: Vars{"name": {Type: "string"}},
		Action: func(ctx *Context) Map {
			return Map{"name": "user-" + fmt.Sprint(ctx.Args["id"]), "hidden": true}
		},
	})
	if err := rt.Setup(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer rt.Close(context.Background())
	data, result := rt.Invoke(nil, "user.get", Map{"id": "7"})
	if result != nil && result.Fail() {
		t.Fatal(result)
	}
	if data["name"] != "user-7" || data["hidden"] != nil {
		t.Fatalf("mapped method data = %#v", data)
	}
}

func TestServiceSupportsListAndBooleanReturns(t *testing.T) {
	rt := testRuntime()
	Register("users.list", Service{Action: func(*Context) []Map {
		return []Map{{"id": "u-1"}, {"id": "u-2"}}
	}})
	Register("feature.enabled", Service{Action: func(*Context) bool { return true }})
	if err := rt.Setup(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer rt.Close(context.Background())
	list, result := rt.Invoke(nil, "users.list", nil)
	if result != nil && result.Fail() {
		t.Fatal(result)
	}
	if items, ok := list["items"].([]Map); !ok || len(items) != 2 {
		t.Fatalf("list result = %#v", list)
	}
	flag, result := rt.Invoke(nil, "feature.enabled", nil)
	if result != nil && result.Fail() {
		t.Fatal(result)
	}
	if flag["ok"] != true {
		t.Fatalf("boolean result = %#v", flag)
	}
}
