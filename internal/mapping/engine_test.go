package mapping

import (
	"errors"
	"testing"

	. "github.com/dubi-project/dubi-go/base"
	"github.com/dubi-project/dubi-go/internal/basic"
	"github.com/dubi-project/dubi-go/internal/codec"
)

// testEnv is what the dubi package supplies: the basic and codec registries.
type testEnv struct {
	types  *basic.Registry
	codecs *codec.Registry
}

func newEnv() testEnv { return testEnv{basic.New(), codec.New()} }

func (e testEnv) Type(name string) (func(Any, Var) bool, func(Any, Var) Any, bool) {
	item, ok := e.types.Type(name)
	return item.Valid, item.Value, ok
}
func (e testEnv) Decode(name string, value any) (any, error) {
	return e.codecs.Decode(name, value, nil)
}
func (e testEnv) Encode(name string, value any) (any, error) { return e.codecs.Encode(name, value) }

func run(vars Vars, data Map) (Map, *Error) { return Compile(vars).Apply(newEnv(), data, nil) }

func TestMappingUsesRegisteredTypesAndAliases(t *testing.T) {
	env := newEnv()
	env.types.RegisterType("positive", basic.Type{
		Alias: []string{"Pos"},
		Valid: func(value Any, _ Var) bool {
			n, ok := value.(int)
			return ok && n > 0
		},
		Value: func(value Any, _ Var) Any { return int64(value.(int)) },
	})
	plan := Compile(Vars{
		"id":    {Type: "int64", Alias: []string{"user_id"}, Required: true},
		"page":  {Type: "int", Default: "2"},
		"score": {Type: "pos"},
	})
	result, res := plan.Apply(env, Map{"user_id": "42", "score": 3}, nil)
	if res != nil {
		t.Fatal(res)
	}
	if result["id"] != int64(42) || result["page"] != int64(2) || result["score"] != int64(3) {
		t.Fatalf("unexpected mapped values: %#v", result)
	}
	if _, res := plan.Apply(env, Map{"id": 1, "score": -1}, nil); res == nil || res.Message != "score: invalid value" {
		t.Fatalf("invalid custom value = %#v", res)
	}
}

func TestMappingReportsRequiredArgument(t *testing.T) {
	result, res := run(Vars{"name": {Required: true}}, nil)
	if result == nil || res == nil || res.Code != 400 {
		t.Fatalf("expected required argument result, data=%#v result=%#v", result, res)
	}
}

func TestMappingUsesEmptyResultForMissingArguments(t *testing.T) {
	custom := errors.New("name.required")
	_, res := run(Vars{
		"name": {Required: true, Empty: custom},
	}, nil)
	if res == nil || res.Custom != custom || res.Code != 400 {
		t.Fatalf("empty result = %#v", res)
	}
}

func TestMappingNestedValuesAcceptTypedSlicesAndMaps(t *testing.T) {
	result, res := run(Vars{
		"users": {
			Children: Vars{
				"id": {Type: "int", Required: true},
			},
		},
		"scores": {Type: "[int]"},
	}, Map{
		"users":  []Map{{"id": "7"}},
		"scores": []int{1, 2, 3},
	})
	if res != nil {
		t.Fatal(res)
	}
	users, ok := result["users"].([]any)
	if !ok || len(users) != 1 || users[0].(Map)["id"] != int64(7) {
		t.Fatalf("nested users = %#v", result["users"])
	}
	scores, ok := result["scores"].([]any)
	if !ok || len(scores) != 3 || scores[0] != int64(1) || scores[2] != int64(3) {
		t.Fatalf("array scores = %#v", result["scores"])
	}
}

func TestMappingReportsNestedArgumentPath(t *testing.T) {
	_, res := run(Vars{
		"users": {
			Children: Vars{
				"id": {Type: "int", Required: true},
			},
		},
	}, Map{"users": []Map{{}}})
	if res == nil || res.Message != "missing argument: users[0].id" {
		t.Fatalf("nested mapping error = %#v, want users[0].id", res)
	}
}

func TestMappingParsesStructuredTextAndAppliesDefaultsAndEncoding(t *testing.T) {
	result, res := run(Vars{
		"ids": {
			Type:     "[int]",
			Required: true,
		},
		"other_ids": {Type: "[]int"},
		"profile": {
			Type: "json",
			Children: Vars{
				"name": {Type: "string", Required: true},
			},
		},
		"limit": {Type: "int", Default: func() int { return 7 }},
		"token": {Type: "string", Default: "abc", Encode: "text"},
	}, Map{
		"ids":       "[1,2]",
		"other_ids": []string{"3", "4"},
		"profile":   `{"name":"alice"}`,
	})
	if res != nil {
		t.Fatal(res)
	}
	ids, ok := result["ids"].([]any)
	if !ok || len(ids) != 2 || ids[0] != int64(1) || ids[1] != int64(2) {
		t.Fatalf("ids = %#v", result["ids"])
	}
	other, ok := result["other_ids"].([]any)
	if !ok || len(other) != 2 || other[0] != int64(3) || other[1] != int64(4) {
		t.Fatalf("other_ids = %#v", result["other_ids"])
	}
	profile, ok := result["profile"].(Map)
	if !ok || profile["name"] != "alice" {
		t.Fatalf("profile = %#v", result["profile"])
	}
	if result["limit"] != int64(7) {
		t.Fatalf("limit = %#v", result["limit"])
	}
	if token, ok := result["token"].([]byte); !ok || string(token) != "abc" {
		t.Fatalf("token = %#v", result["token"])
	}
	result, res = run(Vars{
		"limit": {Type: "int", Default: 9},
	}, Map{"limit": ""})
	if res != nil || result["limit"] != int64(9) {
		t.Fatalf("empty default = %#v, result=%#v", result, res)
	}
}

func TestMappingTreatsEmptyCollectionsAsMissingRequiredValues(t *testing.T) {
	_, res := run(Vars{
		"items": {Type: "[int]", Required: true},
	}, Map{"items": []int{}})
	if res == nil || res.Message != "missing argument: items" {
		t.Fatalf("empty collection result = %#v", res)
	}
	_, res = run(Vars{
		"items": {Type: "[int]", Required: true},
	}, Map{"items": "[]"})
	if res == nil || res.Message != "missing argument: items" {
		t.Fatalf("empty encoded collection result = %#v", res)
	}
}

func TestMappingIsDeterministicAndPreservesOptionalNil(t *testing.T) {
	result, res := run(Vars{"optional": {Type: "string"}}, Map{"optional": nil})
	if res != nil {
		t.Fatal(res)
	}
	value, exists := result["optional"]
	if !exists || value != nil {
		t.Fatalf("optional nil = %#v", result["optional"])
	}
	result, res = run(Vars{"optional": {Type: "string", Nullable: true}}, nil)
	if res != nil {
		t.Fatal(res)
	}
	if _, exists = result["optional"]; exists {
		t.Fatalf("missing nullable field should be omitted: %#v", result)
	}
	_, res = run(Vars{
		"z": {Required: true},
		"a": {Required: true},
	}, nil)
	if res == nil || res.Message != "missing argument: a" {
		t.Fatalf("mapping error = %#v, want first key a", res)
	}
}

func TestMappingJSONIntegerNumbers(t *testing.T) {
	decoded, err := codec.New().Decode("json", `{"price":1000000,"unsigned":1e6,"prices":[1000000,1e6,1000000.0],"item":{"price":1000000}}`, nil)
	if err != nil {
		t.Fatal(err)
	}
	mapped, result := run(Vars{
		"price":    {Type: "int", Required: true},
		"unsigned": {Type: "uint64"},
		"prices":   {Type: "[int64]"},
		"item":     {Children: Vars{"price": {Type: "int64"}}},
	}, decoded.(Map))
	if result != nil {
		t.Fatal(result)
	}
	if mapped["price"] != int64(1000000) || mapped["unsigned"] != uint64(1000000) || mapped["item"].(Map)["price"] != int64(1000000) {
		t.Fatalf("mapped values: %#v", mapped)
	}
	for _, value := range mapped["prices"].([]any) {
		if value != int64(1000000) {
			t.Fatalf("mapped price: %#v", value)
		}
	}
}
