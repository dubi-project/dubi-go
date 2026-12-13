package basic

import (
	"testing"

	. "github.com/dubi-project/dubi-go/base"
)

func TestLanguageDetectionAndText(t *testing.T) {
	r := New()
	r.RegisterLanguage("zh-CN", Language{
		Accepts: []string{"zh", "zh-CN"},
		Strings: Map{"hello_world": "你好，%s"},
	})
	if got := r.DetectLanguage("en-US, zh-CN;q=0.9"); got != "zh-CN" {
		t.Fatalf("language = %q", got)
	}
	if got := r.DetectLanguage("zh-TW"); got != "zh-CN" {
		t.Fatalf("language by prefix = %q", got)
	}
	if got := r.DetectLanguage("fr", "en"); got != "en" {
		t.Fatalf("fallback = %q", got)
	}
	if got := r.Text("zh-CN", "hello.world", "Dubi"); got != "你好，Dubi" {
		t.Fatalf("translation = %q", got)
	}
	if got := r.Text("zh-CN", "missing.key"); got != "missing_key" {
		t.Fatalf("missing key = %q", got)
	}
}

func TestDefinedStatusesSurviveReset(t *testing.T) {
	r := New()
	r.DefineStatus("test.invalid.email", 91, "无效电子邮箱: %s")
	if got := r.StatusCode("test.invalid.email"); got != 91 {
		t.Fatalf("status code = %d", got)
	}
	if got := r.Text("default", "test.invalid.email", "email"); got != "无效电子邮箱: email" {
		t.Fatalf("default text = %q", got)
	}
	r.RegisterStatus("test.registered", 7)
	r.Reset()
	if r.StatusCode("test.invalid.email") != 91 || r.StatusCode("test.registered") != -1 || r.StatusCode("x", 5) != 5 {
		t.Fatal("Reset must keep defined statuses and drop registered ones")
	}
	if got := New().Text("default", "test.invalid.email", "a"); got != "无效电子邮箱: a" {
		t.Fatalf("a new Registry misses a defined status: %q", got)
	}
}

func TestTypesMimesAndRegulars(t *testing.T) {
	r := New()
	r.RegisterType(" Money ", Type{Alias: []string{"CNY"}})
	if item, ok := r.Type("cny"); !ok || item.Name != " Money " {
		t.Fatalf("type by alias = %#v, %v", item, ok)
	}
	r.RegisterMime("md", []string{"text/markdown"})
	if r.Mimetype(".MD") != "text/markdown" || r.Mimetype("json") != "application/json" || r.Mimetype("a/b") != "a/b" || r.Mimetype("zzz") != "application/octet-stream" {
		t.Fatal("Mimetype")
	}
	r.RegisterRegular("digits", []string{`^\d+$`})
	if r.Match("digits", "123") {
		t.Fatal("Match before Compile")
	}
	if err := r.Compile(); err != nil {
		t.Fatal(err)
	}
	if !r.Match("digits", "123") || r.Match("digits", "12a") {
		t.Fatal("Match")
	}
	r.RegisterRegular("bad", []string{"("})
	if err := r.Compile(); err == nil {
		t.Fatal("bad expression compiled")
	}
}
