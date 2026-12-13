package codec

import (
	"testing"

	. "github.com/dubi-project/dubi-go/base"
)

func TestBuiltInJSONAndCustomCodec(t *testing.T) {
	r := New()
	data, err := r.Encode("json", Map{"ok": true})
	if err != nil {
		t.Fatal(err)
	}
	var target Map
	if _, err := r.Decode("JSON", data, &target); err != nil || target["ok"] != true {
		t.Fatalf("decoded into target = %#v, %v", target, err)
	}
	value, err := r.Decode("json", `{"a":{"b":1}}`, nil)
	if _, nested := value.(Map)["a"].(Map); err != nil || !nested {
		t.Fatalf("decoded = %#v, %v", value, err)
	}
	r.Register("upper", Codec{
		Alias:  []string{"UP"},
		Encode: func(value Any) (Any, error) { return []byte(value.(string)), nil },
	})
	if encoded, err := r.Encode("up", "hello"); err != nil || string(encoded.([]byte)) != "hello" {
		t.Fatalf("custom codec = %v, %v", encoded, err)
	}
	if _, err := r.Decode("upper", "x", nil); err == nil {
		t.Fatal("codec without Decode decoded")
	}
	r.Reset()
	if _, err := r.Encode("upper", "x"); err == nil {
		t.Fatal("Reset kept a registered codec")
	}
}
