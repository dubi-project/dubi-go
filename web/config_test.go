package web

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	stdhttp "net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	dubi "github.com/dubi-project/dubi-go"
	. "github.com/dubi-project/dubi-go/base"
)

func TestParseSingleHTTPConfig(t *testing.T) {
	config, err := parseConfig(Map{
		"port":     8080,
		"settings": Map{"gzip": true},
		"cross":    Map{"origins": []any{"https://example.com"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if config.Port != 8080 || config.Settings["gzip"] != true || config.Cross == nil {
		t.Fatalf("config = %#v", config)
	}
	if !reflect.DeepEqual(config.Options.TrustedProxies, []string{"127.0.0.1", "::1"}) {
		t.Fatalf("default trusted proxies = %#v", config.Options.TrustedProxies)
	}
}

func TestRemovedHTTPConfigIsRejected(t *testing.T) {
	for _, key := range []string{"servers", "server", "sites", "site", "domains", "domain", "hosts", "tls", "setting", "option", "max_body_bytes", "trusted_proxies"} {
		if _, err := parseConfig(Map{key: Map{}}); err == nil || !strings.Contains(err.Error(), "web."+key) {
			t.Fatalf("%s: err = %v", key, err)
		}
	}
	if _, err := parseConfig(Map{"port": 70000}); err == nil {
		t.Fatal("invalid port accepted")
	}
}

func TestHTTPConfigOnlyStartsWhenRequiredOrRegistered(t *testing.T) {
	instance := &Module{}
	if err := instance.Config(Map{"web": Map{"port": 8080}}); err != nil {
		t.Fatal(err)
	}
	if instance.enabled {
		t.Fatal("plain HTTP config should not enable an empty runtime")
	}
	instance.Register("index", Router{Uri: "/"})
	if !instance.enabled {
		t.Fatal("HTTP router should enable the runtime")
	}
	required := &Module{}
	if err := required.Config(Map{"web": Map{"port": 8080, "require": true}}); err != nil {
		t.Fatal(err)
	}
	if !required.enabled {
		t.Fatal("require=true should enable an empty HTTP runtime")
	}
}

func TestParseWebProductionOptions(t *testing.T) {
	config, err := parseConfig(Map{
		"options": Map{
			"read_timeout":        "2s",
			"read_header_timeout": "1500ms",
			"request_timeout":     "3s",
			"shutdown_timeout":    "4s",
			"max_header_bytes":    1024,
			"max_body_bytes":      2048,
			"max_concurrency":     16,
			"compress":            true,
			"trusted_proxies":     []any{"127.0.0.1", "10.0.0.0/8"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	server := config
	if server.Options.ReadTimeout != 2*time.Second || server.Options.ReadHeaderTimeout != 1500*time.Millisecond || server.Options.RequestTimeout != 3*time.Second || server.Options.ShutdownTimeout != 4*time.Second || server.Options.MaxBodyBytes != 2048 || server.Options.MaxConcurrency != 16 || !server.Options.Compress {
		t.Fatalf("server options = %#v", server)
	}
	if len(server.Options.TrustedProxies) != 2 {
		t.Fatalf("server security options = %#v", server)
	}
}

func TestCORSPreflightUsesServerPolicy(t *testing.T) {
	server := newServerState(Config{
		Cross: Map{
			"origins":     []any{"https://app.example.com"},
			"credentials": true,
		},
	}, nil)
	request := httptest.NewRequest(stdhttp.MethodOptions, "http://127.0.0.1/", nil)
	request.Header.Set("Origin", "https://app.example.com")
	request.Header.Set("Access-Control-Request-Headers", "Content-Type")
	writer := httptest.NewRecorder()
	if !server.pipelines[""].cors.apply(writer, request) {
		t.Fatal("expected preflight to be handled")
	}
	if writer.Code != stdhttp.StatusNoContent || writer.Header().Get("Access-Control-Allow-Origin") != "https://app.example.com" || writer.Header().Get("Access-Control-Allow-Credentials") != "true" {
		t.Fatalf("cors response = %d %#v", writer.Code, writer.Header())
	}
}

func TestHTTPRuntimeServesStaticFile(t *testing.T) {
	port := freePort(t)
	staticDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(staticDir, "index.html"), []byte("hello static"), 0600); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(t.TempDir(), "http-static.json")
	config := fmt.Sprintf(`{"web":{"port":%d,"static":%q}}`, port, staticDir)
	if err := os.WriteFile(configPath, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DUBI_CONFIG", configPath)
	dubi.Reset()
	if err := dubi.Launch(); err != nil {
		t.Fatal(err)
	}
	defer dubi.End()
	response, err := stdhttp.Get(fmt.Sprintf("http://127.0.0.1:%d/", port))
	if err != nil {
		t.Fatal(err)
	}
	body, readErr := io.ReadAll(response.Body)
	response.Body.Close()
	if readErr != nil {
		t.Fatal(readErr)
	}
	if response.StatusCode != stdhttp.StatusOK || string(body) != "hello static" {
		t.Fatalf("static response = %d %q", response.StatusCode, body)
	}
	etag := response.Header.Get("ETag")
	if etag == "" {
		t.Fatal("static response did not include ETag")
	}
	request, err := stdhttp.NewRequest(stdhttp.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/", port), nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("If-None-Match", etag)
	conditional, err := stdhttp.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	conditional.Body.Close()
	if conditional.StatusCode != stdhttp.StatusNotModified {
		t.Fatalf("conditional static response = %d", conditional.StatusCode)
	}
}

func TestHTTPResponseHelpers(t *testing.T) {
	port := freePort(t)
	configPath := filepath.Join(t.TempDir(), "http-response.json")
	if err := os.WriteFile(configPath, []byte(fmt.Sprintf(`{"web":{"port":%d}}`, port)), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DUBI_CONFIG", configPath)
	state := dubi.Result(77, "test.created", "created")
	dubi.Reset()
	dubi.Register("html", Router{Uri: "/html", Action: func(ctx *Context) { ctx.HTML("<h1>ok</h1>") }})
	dubi.Register("redirect", Router{Uri: "/redirect", Action: func(ctx *Context) { ctx.Redirect("/html", 301) }})
	dubi.Register("binary", Router{Uri: "/binary", Action: func(ctx *Context) { ctx.Binary([]byte("bytes"), "bytes.bin") }})
	dubi.Register("stream", Router{Uri: "/stream", Action: func(ctx *Context) {
		ctx.Stream(io.NopCloser(strings.NewReader("streamed")), -1)
	}})
	dubi.Register("answer", Router{Uri: "/answer", Action: func(ctx *Context) {
		ctx.Answer(state, Map{"ok": true})
	}})
	if err := dubi.Launch(); err != nil {
		t.Fatal(err)
	}
	defer dubi.End()
	client := &stdhttp.Client{CheckRedirect: func(*stdhttp.Request, []*stdhttp.Request) error { return stdhttp.ErrUseLastResponse }}
	cases := []struct {
		path, want, contentType string
		code                    int
	}{
		{path: "/html", want: "<h1>ok</h1>", contentType: "text/html; charset=utf-8", code: 200},
		{path: "/redirect", want: "", contentType: "", code: 301},
		{path: "/binary", want: "bytes", contentType: "application/octet-stream", code: 200},
		{path: "/stream", want: "streamed", contentType: "application/octet-stream", code: 200},
	}
	for _, item := range cases {
		response, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d%s", port, item.path))
		if err != nil {
			t.Fatal(err)
		}
		body, readErr := io.ReadAll(response.Body)
		response.Body.Close()
		if readErr != nil {
			t.Fatal(readErr)
		}
		if response.StatusCode != item.code || (item.want != "" && string(body) != item.want) {
			t.Fatalf("%s response = %d %q", item.path, response.StatusCode, body)
		}
		if item.contentType != "" && response.Header.Get("Content-Type") != item.contentType {
			t.Fatalf("%s content type = %q", item.path, response.Header.Get("Content-Type"))
		}
	}
	response, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/answer", port))
	if err != nil {
		t.Fatal(err)
	}
	body, readErr := io.ReadAll(response.Body)
	response.Body.Close()
	if readErr != nil {
		t.Fatal(readErr)
	}
	if response.StatusCode != 200 || !strings.Contains(string(body), `"code":77`) || !strings.Contains(string(body), `"ok":true`) {
		t.Fatalf("answer response = %d %q", response.StatusCode, body)
	}
}

func TestHTTPRuntimeServesRouterAction(t *testing.T) {
	port := freePort(t)
	configPath := filepath.Join(t.TempDir(), "http.json")
	if err := os.WriteFile(configPath, []byte(fmt.Sprintf(`{"web":{"port":%d}}`, port)), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DUBI_CONFIG", configPath)
	dubi.Reset()
	dubi.Register("index", Router{Uri: "/", Action: func(ctx *Context) {
		ctx.JSON(Map{"ok": true})
	}})
	if err := dubi.Launch(); err != nil {
		t.Fatal(err)
	}
	defer dubi.End()

	var response *stdhttp.Response
	var err error
	for attempt := 0; attempt < 20; attempt++ {
		response, err = stdhttp.Get(fmt.Sprintf("http://127.0.0.1:%d/", port))
		if err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != stdhttp.StatusOK {
		t.Fatalf("status = %d", response.StatusCode)
	}
}

func TestHTTPMethodMismatchReturns405(t *testing.T) {
	port := freePort(t)
	configPath := filepath.Join(t.TempDir(), "web-method.json")
	if err := os.WriteFile(configPath, []byte(fmt.Sprintf(`{"web":{"port":%d}}`, port)), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DUBI_CONFIG", configPath)
	dubi.Reset()
	dubi.Register("create", Router{Method: stdhttp.MethodPost, Uri: "/items", Action: func(ctx *Context) { ctx.Text("created") }})
	if err := dubi.Launch(); err != nil {
		t.Fatal(err)
	}
	defer dubi.End()
	response, err := stdhttp.Get(fmt.Sprintf("http://127.0.0.1:%d/items", port))
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != stdhttp.StatusMethodNotAllowed || response.Header.Get("Allow") != stdhttp.MethodPost {
		t.Fatalf("method mismatch = %d allow=%q", response.StatusCode, response.Header.Get("Allow"))
	}
}

func TestHTTPRequestBodyLimitReturns413(t *testing.T) {
	port := freePort(t)
	configPath := filepath.Join(t.TempDir(), "web-body-limit.json")
	data := fmt.Sprintf(`{"web":{"port":%d,"options":{"max_body_bytes":4}}}`, port)
	if err := os.WriteFile(configPath, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DUBI_CONFIG", configPath)
	dubi.Reset()
	dubi.Register("body", Router{Method: stdhttp.MethodPost, Uri: "/body", Action: func(ctx *Context) { ctx.Text("ok") }})
	if err := dubi.Launch(); err != nil {
		t.Fatal(err)
	}
	defer dubi.End()
	request, err := stdhttp.NewRequest(stdhttp.MethodPost, fmt.Sprintf("http://127.0.0.1:%d/body", port), strings.NewReader(`{"value":"too-large"}`))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := stdhttp.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != stdhttp.StatusRequestEntityTooLarge {
		t.Fatalf("body limit status = %d", response.StatusCode)
	}
}

func TestHTTPPanicRecoveryAddsRequestID(t *testing.T) {
	port := freePort(t)
	configPath := filepath.Join(t.TempDir(), "web-panic.json")
	if err := os.WriteFile(configPath, []byte(fmt.Sprintf(`{"web":{"port":%d}}`, port)), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DUBI_CONFIG", configPath)
	dubi.Reset()
	dubi.Register("panic", Router{Uri: "/panic", Action: func(*Context) { panic("boom") }})
	if err := dubi.Launch(); err != nil {
		t.Fatal(err)
	}
	defer dubi.End()
	response, err := stdhttp.Get(fmt.Sprintf("http://127.0.0.1:%d/panic", port))
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != stdhttp.StatusInternalServerError || response.Header.Get("X-Request-ID") == "" {
		t.Fatalf("panic response = %d request-id=%q", response.StatusCode, response.Header.Get("X-Request-ID"))
	}
}

func TestHTTPMultipartUploadsAndNestedValues(t *testing.T) {
	port := freePort(t)
	configPath := filepath.Join(t.TempDir(), "web-upload.json")
	if err := os.WriteFile(configPath, []byte(fmt.Sprintf(`{"web":{"port":%d}}`, port)), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DUBI_CONFIG", configPath)
	dubi.Reset()
	dubi.Register("upload", Router{Method: stdhttp.MethodPost, Uri: "/upload", Action: func(ctx *Context) {
		user, _ := ctx.Form["user"].(Map)
		file, ok := ctx.Upload("avatar")
		if !ok {
			ctx.Failed()
			return
		}
		ctx.JSON(Map{"name": user["name"], "file": file.Filename})
	}})
	if err := dubi.Launch(); err != nil {
		t.Fatal(err)
	}
	defer dubi.End()
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	_ = form.WriteField("user.name", "alice")
	part, err := form.CreateFormFile("avatar", "avatar.txt")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = part.Write([]byte("hello"))
	_ = form.Close()
	request, err := stdhttp.NewRequest(stdhttp.MethodPost, fmt.Sprintf("http://127.0.0.1:%d/upload", port), &body)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", form.FormDataContentType())
	response, err := stdhttp.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var got Map
	if err := json.NewDecoder(response.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != stdhttp.StatusOK || got["name"] != "alice" || got["file"] != "avatar.txt" {
		t.Fatalf("upload response = %d %#v", response.StatusCode, got)
	}
}

func TestHTTPTrustedProxyAndCompression(t *testing.T) {
	port := freePort(t)
	configPath := filepath.Join(t.TempDir(), "web-proxy.json")
	data := fmt.Sprintf(`{"web":{"port":%d,"options":{"compress":true,"trusted_proxies":["127.0.0.1"]}}}`, port)
	if err := os.WriteFile(configPath, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DUBI_CONFIG", configPath)
	dubi.Reset()
	dubi.Register("proxy", Router{Uri: "/proxy", Action: func(ctx *Context) {
		ctx.Text("a long response that should be compressed when the client supports gzip: " + ctx.ClientIP())
	}})
	if err := dubi.Launch(); err != nil {
		t.Fatal(err)
	}
	defer dubi.End()
	request, err := stdhttp.NewRequest(stdhttp.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/proxy", port), nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Accept-Encoding", "gzip")
	request.Header.Set("X-Forwarded-For", "203.0.113.9")
	response, err := stdhttp.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.Header.Get("Content-Encoding") != "gzip" {
		t.Fatalf("content encoding = %q", response.Header.Get("Content-Encoding"))
	}
	reader, err := gzip.NewReader(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := io.ReadAll(reader)
	reader.Close()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(decoded), "203.0.113.9") {
		t.Fatalf("proxy response = %q", decoded)
	}
}

func TestHTTPContextParsesPathAndQueryValues(t *testing.T) {
	port := freePort(t)
	configPath := filepath.Join(t.TempDir(), "http-params.json")
	if err := os.WriteFile(configPath, []byte(fmt.Sprintf(`{"web":{"port":%d}}`, port)), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DUBI_CONFIG", configPath)
	dubi.Reset()
	dubi.Register("user", Router{Uri: "/users/{id}", Action: func(ctx *Context) {
		ctx.JSON(Map{"id": ctx.Params["id"], "page": ctx.Query["page"]})
	}})
	if err := dubi.Launch(); err != nil {
		t.Fatal(err)
	}
	defer dubi.End()
	response, err := stdhttp.Get(fmt.Sprintf("http://127.0.0.1:%d/users/u-1?page=2", port))
	if err != nil {
		t.Fatal(err)
	}
	body, readErr := io.ReadAll(response.Body)
	response.Body.Close()
	if readErr != nil {
		t.Fatal(readErr)
	}
	if response.StatusCode != stdhttp.StatusOK || string(body) != `{"id":"u-1","page":"2"}` {
		t.Fatalf("params response = %d %q", response.StatusCode, body)
	}
}

func TestHTTPContextBuildsRouteURLs(t *testing.T) {
	port := freePort(t)
	configPath := filepath.Join(t.TempDir(), "http-url.json")
	if err := os.WriteFile(configPath, []byte(fmt.Sprintf(`{"web":{"port":%d}}`, port)), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DUBI_CONFIG", configPath)
	dubi.Reset()
	dubi.Register("user.show", Router{Uri: "/users/{id}", Action: func(ctx *Context) {
		ctx.JSON(Map{
			"uri": ctx.RouteUri("user.show", Map{"{id}": "u-1", "page": 2}),
			"url": ctx.RouteUrl("user.show", Map{"{id}": "u-1", "page": 2}),
		})
	}})
	if err := dubi.Launch(); err != nil {
		t.Fatal(err)
	}
	defer dubi.End()
	response, err := stdhttp.Get(fmt.Sprintf("http://127.0.0.1:%d/users/u-1", port))
	if err != nil {
		t.Fatal(err)
	}
	body, readErr := io.ReadAll(response.Body)
	response.Body.Close()
	if readErr != nil {
		t.Fatal(readErr)
	}
	var values Map
	if err := json.Unmarshal(body, &values); err != nil {
		t.Fatal(err)
	}
	if values["uri"] != "/users/u-1?page=2" || values["url"] != fmt.Sprintf("http://127.0.0.1:%d/users/u-1?page=2", port) {
		t.Fatalf("route urls = %#v", values)
	}
}

func TestHTTPRouterMapsVarsAndJSONBody(t *testing.T) {
	port := freePort(t)
	configPath := filepath.Join(t.TempDir(), "http-body.json")
	if err := os.WriteFile(configPath, []byte(fmt.Sprintf(`{"web":{"port":%d}}`, port)), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DUBI_CONFIG", configPath)
	dubi.Reset()
	dubi.Register("create", Router{
		Uri: "/users",
		Args: Vars{
			"name": {Type: "string", Required: true},
			"age":  {Type: "int", Required: true},
		},
		Action: func(ctx *Context) {
			ctx.JSON(Map{"name": ctx.Args["name"], "age": ctx.Args["age"]})
		},
	})
	if err := dubi.Launch(); err != nil {
		t.Fatal(err)
	}
	defer dubi.End()
	request, err := stdhttp.NewRequest(stdhttp.MethodPost, fmt.Sprintf("http://127.0.0.1:%d/users", port), bytes.NewBufferString(`{"name":"alice","age":"42"}`))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := stdhttp.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	body, readErr := io.ReadAll(response.Body)
	response.Body.Close()
	if readErr != nil {
		t.Fatal(readErr)
	}
	var decoded Map
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != stdhttp.StatusOK || decoded["name"] != "alice" || decoded["age"] != float64(42) {
		t.Fatalf("mapped body = %d %q", response.StatusCode, body)
	}
}

func TestHTTPRouteLoadingAndAnswerData(t *testing.T) {
	port := freePort(t)
	configPath := filepath.Join(t.TempDir(), "http-loading-answer.json")
	if err := os.WriteFile(configPath, []byte(fmt.Sprintf(`{"web":{"port":%d}}`, port)), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DUBI_CONFIG", configPath)
	dubi.Reset()
	dubi.Register("user.get", dubi.Method{Action: func(ctx *dubi.Context) Map {
		return Map{"id": ctx.Args["id"], "name": "alice"}
	}})
	dubi.Register("user.show", Router{
		Uri: "/users/{id}",
		Loading: Loading{
			"user": {Invoke: "user.get", Required: true},
		},
		Data: Vars{
			"id":   {Type: "string", Required: true},
			"name": {Type: "string", Required: true},
		},
		Action: func(ctx *Context) {
			ctx.Answer(dubi.OK, ctx.Locals["user"].(Map))
		},
	})
	if err := dubi.Launch(); err != nil {
		t.Fatal(err)
	}
	defer dubi.End()

	var response *stdhttp.Response
	var err error
	for attempt := 0; attempt < 20; attempt++ {
		response, err = stdhttp.Get(fmt.Sprintf("http://127.0.0.1:%d/users/u-1", port))
		if err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	body, readErr := io.ReadAll(response.Body)
	response.Body.Close()
	if readErr != nil {
		t.Fatal(readErr)
	}
	var decoded Map
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatal(err)
	}
	data, ok := decoded["data"].(map[string]any)
	if response.StatusCode != stdhttp.StatusOK || !ok || data["id"] != "u-1" || data["name"] != "alice" {
		t.Fatalf("loaded answer = %d %#v", response.StatusCode, decoded)
	}
	if decoded["code"] != float64(0) || decoded["text"] != "成功" {
		t.Fatalf("answer result = %#v", decoded)
	}
}

func TestHTTPFailuresUseFailedResultPipeline(t *testing.T) {
	port := freePort(t)
	configPath := filepath.Join(t.TempDir(), "http-failures.json")
	if err := os.WriteFile(configPath, []byte(fmt.Sprintf(`{"web":{"port":%d}}`, port)), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DUBI_CONFIG", configPath)
	dubi.Reset()
	failed := Handler{Failed: func(ctx *Context) {
		ctx.Answer(ctx.Result())
	}}
	dubi.Register("errors", failed)
	dubi.Register("required", Router{
		Uri:  "/required",
		Args: Vars{"name": {Type: "string", Required: true}},
		Action: func(ctx *Context) {
			ctx.Text("unexpected")
		},
	})
	dubi.Register("json", Router{
		Uri:  "/json",
		Args: Vars{"name": {Type: "string", Required: true}},
		Action: func(ctx *Context) {
			ctx.Text("unexpected")
		},
	})
	dubi.Register("loading", Router{
		Uri: "/loading",
		Loading: Loading{
			"user": {Invoke: "missing.user", Required: true},
		},
		Action: func(ctx *Context) {
			ctx.Text("unexpected")
		},
	})
	if err := dubi.Launch(); err != nil {
		t.Fatal(err)
	}
	defer dubi.End()

	tests := []struct {
		name       string
		request    func() *stdhttp.Request
		status     int
		resultCode float64
		resultText string
	}{
		{
			name: "missing argument",
			request: func() *stdhttp.Request {
				request, _ := stdhttp.NewRequest(stdhttp.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/required", port), nil)
				return request
			},
			status:     stdhttp.StatusBadRequest,
			resultCode: 400,
			resultText: "missing argument: name",
		},
		{
			name: "invalid json",
			request: func() *stdhttp.Request {
				request, _ := stdhttp.NewRequest(stdhttp.MethodPost, fmt.Sprintf("http://127.0.0.1:%d/json", port), strings.NewReader("{"))
				request.Header.Set("Content-Type", "application/json")
				return request
			},
			status:     stdhttp.StatusBadRequest,
			resultCode: 1,
		},
		{
			name: "required loading",
			request: func() *stdhttp.Request {
				request, _ := stdhttp.NewRequest(stdhttp.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/loading?id=u-1", port), nil)
				return request
			},
			status:     stdhttp.StatusBadRequest,
			resultCode: 1,
			resultText: "resource could not be loaded",
		},
	}
	for _, item := range tests {
		t.Run(item.name, func(t *testing.T) {
			response, err := stdhttp.DefaultClient.Do(item.request())
			if err != nil {
				t.Fatal(err)
			}
			body, readErr := io.ReadAll(response.Body)
			response.Body.Close()
			if readErr != nil {
				t.Fatal(readErr)
			}
			var decoded Map
			if err := json.Unmarshal(body, &decoded); err != nil {
				t.Fatalf("response = %d %q: %v", response.StatusCode, body, err)
			}
			if response.StatusCode != item.status || decoded["code"] != item.resultCode {
				t.Fatalf("failure response = %d %#v", response.StatusCode, decoded)
			}
			if item.resultText != "" && decoded["text"] != item.resultText {
				t.Fatalf("failure text = %#v, want %q", decoded["text"], item.resultText)
			}
		})
	}
}

func TestHTTPNotFoundCarriesResult(t *testing.T) {
	port := freePort(t)
	configPath := filepath.Join(t.TempDir(), "http-notfound.json")
	if err := os.WriteFile(configPath, []byte(fmt.Sprintf(`{"web":{"port":%d}}`, port)), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DUBI_CONFIG", configPath)
	dubi.Reset()
	dubi.Register("errors", Handler{NotFound: func(ctx *Context) {
		ctx.Answer(ctx.Result())
	}})
	if err := dubi.Launch(); err != nil {
		t.Fatal(err)
	}
	defer dubi.End()

	response, err := stdhttp.Get(fmt.Sprintf("http://127.0.0.1:%d/missing", port))
	if err != nil {
		t.Fatal(err)
	}
	body, readErr := io.ReadAll(response.Body)
	response.Body.Close()
	if readErr != nil {
		t.Fatal(readErr)
	}
	var decoded Map
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != stdhttp.StatusNotFound || decoded["code"] != float64(1) || decoded["text"] != "Not Found" {
		t.Fatalf("not found response = %d %#v", response.StatusCode, decoded)
	}
}

func TestHTTPRuntimeSelectsSiteByHost(t *testing.T) {
	port := freePort(t)
	configPath := filepath.Join(t.TempDir(), "http-sites.json")
	data := fmt.Sprintf(`{"web":{"port":%d}}`, port)
	if err := os.WriteFile(configPath, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DUBI_CONFIG", configPath)
	dubi.Reset()
	dubi.Register("www", Site{})
	dubi.Register("api", Site{})
	dubi.Register("www.index", Router{Uri: "/", Action: func(ctx *Context) { ctx.Text("www") }})
	dubi.Register("api.index", Router{Uri: "/", Action: func(ctx *Context) { ctx.Text("api") }})
	if err := dubi.Launch(); err != nil {
		t.Fatal(err)
	}
	defer dubi.End()
	for host, want := range map[string]string{"www.example.test": "www", "api.example.test": "api"} {
		request := httptest.NewRequest(stdhttp.MethodGet, "/", nil)
		request.URL.Scheme = "http"
		request.URL.Host = fmt.Sprintf("127.0.0.1:%d", port)
		request.RequestURI = ""
		request.Host = host
		response, err := stdhttp.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		body, readErr := io.ReadAll(response.Body)
		response.Body.Close()
		if readErr != nil {
			t.Fatal(readErr)
		}
		if response.StatusCode != stdhttp.StatusOK {
			t.Fatalf("host %q status = %d", host, response.StatusCode)
		}
		if string(body) != want {
			t.Fatalf("host %q body = %q, want %q", host, body, want)
		}
	}
	request := httptest.NewRequest(stdhttp.MethodGet, "/", nil)
	request.URL.Scheme = "http"
	request.URL.Host = fmt.Sprintf("127.0.0.1:%d", port)
	request.RequestURI = ""
	request.Host = "abc.example.test"
	response, err := stdhttp.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != stdhttp.StatusNotFound {
		t.Fatalf("unmatched host status = %d, want 404", response.StatusCode)
	}
}

func TestHTTPContextMergesWebSiteAndRouterSettings(t *testing.T) {
	port := freePort(t)
	configPath := filepath.Join(t.TempDir(), "web-settings.json")
	data := fmt.Sprintf(`{"web":{"port":%d,"settings":{"web":true,"shared":"web"}}}`, port)
	if err := os.WriteFile(configPath, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DUBI_CONFIG", configPath)
	dubi.Reset()
	dubi.Register("www", Site{Settings: Map{"site": true, "shared": "site"}})
	dubi.Register("www.index", Router{
		Uri:      "/",
		Settings: Map{"router": true, "shared": "router"},
		Action: func(ctx *Context) {
			ctx.JSON(ctx.Settings)
		},
	})
	if err := dubi.Launch(); err != nil {
		t.Fatal(err)
	}
	defer dubi.End()

	request := httptest.NewRequest(stdhttp.MethodGet, "/", nil)
	request.URL.Scheme = "http"
	request.URL.Host = fmt.Sprintf("127.0.0.1:%d", port)
	request.RequestURI = ""
	request.Host = "www.settings.test"
	response, err := stdhttp.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var got Map
	if err := json.NewDecoder(response.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != stdhttp.StatusOK || got["web"] != true || got["site"] != true || got["router"] != true || got["shared"] != "router" {
		t.Fatalf("settings response = %d %#v", response.StatusCode, got)
	}
}

func TestHTTPFilterAndHandlerChains(t *testing.T) {
	port := freePort(t)
	configPath := filepath.Join(t.TempDir(), "http-chain.json")
	if err := os.WriteFile(configPath, []byte(fmt.Sprintf(`{"web":{"port":%d}}`, port)), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DUBI_CONFIG", configPath)
	steps := make([]string, 0, 4)
	actionSteps := make([]string, 0, 3)
	dubi.Reset()
	dubi.Register("access", Filter{
		Serve: func(ctx *Context) {
			steps = append(steps, "before")
			ctx.Next()
			steps = append(steps, "after")
		},
	})
	dubi.Register("errors", Handler{
		Error: func(ctx *Context) {
			ctx.JSON(Map{"handled": true}, 500)
		},
		Unsigned: func(ctx *Context) {
			ctx.JSON(Map{"signed": false}, 401)
		},
	})
	dubi.Register("ok", Router{Uri: "/ok", Action: func(ctx *Context) {
		steps = append(steps, "action")
		ctx.Text("ok")
	}})
	dubi.Register("fail", Router{Uri: "/fail", Action: func(ctx *Context) {
		ctx.Error(dubi.ErrorResult(errors.New("failed")))
	}})
	dubi.Register("unsigned", Router{Uri: "/unsigned", Action: func(ctx *Context) {
		ctx.Unsigned(dubi.ErrorResult(errors.New("signature required")))
	}})
	dubi.Register("actions", Router{
		Uri: "/actions",
		Actions: []func(*Context){func(ctx *Context) {
			actionSteps = append(actionSteps, "before")
			ctx.Next()
			actionSteps = append(actionSteps, "after")
		}},
		Action: func(ctx *Context) {
			actionSteps = append(actionSteps, "action")
			ctx.Text("actions")
		},
	})
	if err := dubi.Launch(); err != nil {
		t.Fatal(err)
	}
	defer dubi.End()
	response, err := stdhttp.Get(fmt.Sprintf("http://127.0.0.1:%d/ok", port))
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if !reflect.DeepEqual(steps, []string{"before", "action", "after"}) {
		t.Fatalf("filter chain = %v", steps)
	}
	response, err = stdhttp.Get(fmt.Sprintf("http://127.0.0.1:%d/actions", port))
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if !reflect.DeepEqual(actionSteps, []string{"before", "action", "after"}) {
		t.Fatalf("router action chain = %v", actionSteps)
	}
	response, err = stdhttp.Get(fmt.Sprintf("http://127.0.0.1:%d/fail", port))
	if err != nil {
		t.Fatal(err)
	}
	body, readErr := io.ReadAll(response.Body)
	response.Body.Close()
	if readErr != nil {
		t.Fatal(readErr)
	}
	if response.StatusCode != stdhttp.StatusInternalServerError || string(body) != `{"handled":true}` {
		t.Fatalf("handled error = %d %q", response.StatusCode, body)
	}
	response, err = stdhttp.Get(fmt.Sprintf("http://127.0.0.1:%d/unsigned", port))
	if err != nil {
		t.Fatal(err)
	}
	body, readErr = io.ReadAll(response.Body)
	response.Body.Close()
	if readErr != nil {
		t.Fatal(readErr)
	}
	if response.StatusCode != stdhttp.StatusUnauthorized || string(body) != `{"signed":false}` {
		t.Fatalf("handled unsigned = %d %q", response.StatusCode, body)
	}
}

func freePort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	return listener.Addr().(*net.TCPAddr).Port
}

func TestPortOverride(t *testing.T) {
	env := func(value string) func(string) string {
		return func(name string) string {
			if name == "DUBI_WEB_PORT" {
				return value
			}
			return ""
		}
	}
	cases := []struct {
		args []string
		env  string
		port int
		ok   bool
		err  bool
	}{
		{nil, "", 0, false, false},
		{nil, " 9000 ", 9000, true, false},
		{[]string{"--web-port", "9100"}, "9000", 9100, true, false},
		{[]string{"--web-port=9200"}, "", 9200, true, false},
		{nil, "abc", 0, false, true},
		{[]string{"--web-port=0"}, "", 0, false, true},
		{[]string{"--web-port=70000"}, "", 0, false, true},
	}
	for _, c := range cases {
		port, ok, err := portOverride(c.args, env(c.env))
		if port != c.port || ok != c.ok || (err != nil) != c.err {
			t.Errorf("args %v env %q: got %d %v %v", c.args, c.env, port, ok, err)
		}
	}
}
