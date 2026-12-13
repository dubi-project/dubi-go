package config

import (
	"testing"

	. "github.com/dubi-project/dubi-go/base"
)

func TestDecodeConfigFormats(t *testing.T) {
	cases := []struct {
		name string
		ext  string
		data string
		want any
	}{
		{name: "json", ext: ".json", data: `{"web":{"port":8080}}`, want: float64(8080)},
		{name: "toml", ext: ".toml", data: "[web]\nport = 8080\n", want: int64(8080)},
		{name: "yaml", ext: ".yaml", data: "web:\n  port: 8080\n", want: 8080},
	}
	for _, item := range cases {
		t.Run(item.name, func(t *testing.T) {
			config, err := Decode([]byte(item.data), item.ext)
			if err != nil {
				t.Fatal(err)
			}
			web, ok := config["web"].(Map)
			if !ok {
				t.Fatalf("web section = %#v", config["web"])
			}
			if web["port"] != item.want {
				t.Fatalf("port = %#v (%T), want %#v (%T)", web["port"], web["port"], item.want, item.want)
			}
		})
	}
}

func TestConfigValueOverridesNestedPath(t *testing.T) {
	config := Map{}
	SetPath(config, "http.port", int64(9000))
	SetPath(config, "http.cookie.name", "session")
	http := config["http"].(Map)
	if http["port"] != int64(9000) || http["cookie"].(Map)["name"] != "session" {
		t.Fatalf("config = %#v", config)
	}
}
