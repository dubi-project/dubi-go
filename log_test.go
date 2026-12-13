package dubi

import (
	"bytes"
	"context"
	"errors"
	"log"
	"log/slog"
	"strings"
	"sync"
	"testing"

	. "github.com/dubi-project/dubi-go/base"
)

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func captureConsole(t *testing.T) *syncBuffer {
	t.Helper()
	previous := consoleOutput
	out := &syncBuffer{}
	consoleOutput = out
	t.Cleanup(func() { consoleOutput = previous })
	return out
}

func TestLogsReachTheLogbaseWithRequestFields(t *testing.T) {
	console := captureConsole(t)
	f := newFakeDubi(t)
	f.connect(t)
	var callID string
	Register("order.pay", Method{Action: func(ctx *Context) Map {
		callID = ctx.Id()
		ctx.Log.Warn("payment slow", "order", 7, Map{"amount": 99}, "err", errors.New("timeout"))
		ctx.Log.Logger().WithGroup("db").Info("query", "rows", 3)
		return nil
	}})
	if err := Launch(); err != nil {
		t.Fatal(err)
	}
	node := proc().Identity().Node
	if !strings.HasPrefix(node, "node-") || len(node) != len("node-")+6 {
		t.Fatalf("node = %q, want node-<6 random characters>", node)
	}
	ctx := NewContext(context.Background())
	ctx.TraceId("trace-1")
	ctx.Log.Debug("skipped below info")
	ctx.Invoke("order.pay")
	Info("process started", "workers", 4)
	if err := End(); err != nil {
		t.Fatal(err)
	}

	f.mu.Lock()
	records := f.logs["default"]
	f.mu.Unlock()
	if len(records) != 3 {
		t.Fatalf("records = %v", records)
	}
	byMsg := map[string]map[string]any{}
	for _, r := range records {
		byMsg[r["_msg"].(string)] = r
	}
	slow := byMsg["payment slow"]
	if slow["level"] != "warn" || slow["order"] != float64(7) || slow["amount"] != float64(99) || slow["err"] != "timeout" ||
		slow["request_id"] != callID || slow["trace_id"] != "trace-1" || slow["call"] != "order.pay" || slow["node"] != node || slow["_time"] == nil {
		t.Fatalf("warn record = %v", slow)
	}
	if q := byMsg["query"]; q["db.rows"] != float64(3) || q["level"] != "info" {
		t.Fatalf("grouped record = %v", q)
	}
	if p := byMsg["process started"]; p["workers"] != float64(4) || p["request_id"] != nil {
		t.Fatalf("process record = %v", p)
	}
	text := console.String()
	if !strings.Contains(text, "WARN  payment slow") || !strings.Contains(text, "call=order.pay") || strings.Contains(text, "skipped below info") {
		t.Fatalf("console = %q", text)
	}
}

func TestLogConfig(t *testing.T) {
	console := captureConsole(t)
	Reset()
	t.Cleanup(Reset)
	if err := logs.Config(Map{"log": Map{"level": "loud"}}); err == nil {
		t.Fatal("an unknown level was accepted")
	}
	if err := logs.Config(Map{"log": map[string]any{"level": "warn", "console": true}}); err != nil {
		t.Fatal(err)
	}
	ctx := NewContext(context.Background())
	ctx.Log.Info("hidden")
	ctx.Log.Error("shown")
	if text := console.String(); strings.Contains(text, "hidden") || !strings.Contains(text, "ERROR shown") {
		t.Fatalf("console = %q", text)
	}
	if !ctx.Log.Logger().Enabled(ctx, slog.LevelError) || ctx.Log.Logger().Enabled(ctx, slog.LevelInfo) {
		t.Fatal("Logger ignores log.level")
	}
	if err := logs.Config(Map{"log": Map{"console": false}}); err != nil {
		t.Fatal(err)
	}
	ctx.Log.Error("quiet")
	if strings.Contains(console.String(), "quiet") {
		t.Fatal("console: false still prints")
	}
}

func TestLogBaseWritesToNamedLogbase(t *testing.T) {
	captureConsole(t)
	f := newFakeDubi(t)
	f.connect(t)
	if err := Launch(); err != nil {
		t.Fatal(err)
	}
	ctx := NewContext(context.Background())
	ctx.Log.Base("audit").Info("refund", "order", 7)
	ctx.Log.Base().Info("normal")
	if err := End(); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	audit, normal := f.logs["audit"], f.logs["default"]
	if len(audit) != 1 || audit[0]["_msg"] != "refund" || audit[0]["request_id"] != ctx.Id() || len(normal) != 1 || normal[0]["_msg"] != "normal" {
		t.Fatalf("audit = %v, default = %v", audit, normal)
	}
}

func captureStartupLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	previous := log.Writer()
	var output bytes.Buffer
	log.SetOutput(&output)
	t.Cleanup(func() { log.SetOutput(previous) })
	return &output
}

func TestStartupLogReportsEffectiveIdentityAndProfileSelection(t *testing.T) {
	output := captureStartupLog(t)
	rt := testRuntime(withTenant("example"), WithProject("api"), WithProfile("web"), WithNode("worker-1"))
	t.Cleanup(Reset)
	Register("web", Profile{Include: []string{"core:method:*"}})
	Register("user.get", Method{Action: func(*Context) Map { return Map{} }})
	Register("excluded", "not selected by profile")
	if err := rt.Run(); err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"dubi: ready", "modules=", "entries=1", "elapsed=", `tenant="example"`, `project="api"`, `profile="web"`, `node="worker-1"`} {
		if !strings.Contains(output.String(), expected) {
			t.Fatalf("startup log missing %q: %s", expected, output)
		}
	}
	if err := rt.Start(context.Background()); err == nil {
		t.Fatal("second Start succeeded")
	}
	if count := strings.Count(output.String(), "dubi: ready"); count != 1 {
		t.Fatalf("readiness logged %d times: %s", count, output)
	}
}

func TestStartupFailureDoesNotReportReady(t *testing.T) {
	for _, phase := range []string{"open", "start"} {
		t.Run(phase, func(t *testing.T) {
			output := captureStartupLog(t)
			rt := testRuntime()
			t.Cleanup(Reset)
			failure := errors.New("test startup failure")
			if phase == "open" {
				testLifecycleModule.openError = failure
			} else {
				testLifecycleModule.startError = failure
			}
			if err := rt.Run(""); !errors.Is(err, failure) {
				t.Fatalf("startup failure = %v", err)
			}
			if strings.Contains(output.String(), "dubi: ready") {
				t.Fatalf("failed startup reported ready: %s", output)
			}
		})
	}
}
