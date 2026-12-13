package dubi

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	. "github.com/dubi-project/dubi-go/base"
)

func receiveBus[T any](t *testing.T, channel <-chan T) T {
	t.Helper()
	select {
	case value := <-channel:
		return value
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for BUS execution")
	}
	var zero T
	return zero
}

func startTestBus(t *testing.T, rt *process, profile ...string) {
	t.Helper()
	if err := rt.Run(profile...); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := rt.End(); err != nil {
			t.Error(err)
		}
	})
}

func waitMemoryJobs() { bus.memory.active.Wait() }

func TestBusRequestAndInvokeRouting(t *testing.T) {
	rt := testRuntime()
	Register("same", Method{Action: func(*Context) Map { return Map{"kind": "method"} }})
	Register("same", Service{Action: func(*Context) Map { return Map{"kind": "service"} }})
	for _, name := range []string{"a", "b"} {
		Register(name, Service{Listen: "topic", Action: func(ctx *Context) Map { return Map{"name": ctx.Name} }})
	}
	startTestBus(t, rt)
	if got, _ := Invoke("same"); got["kind"] != "method" {
		t.Fatalf("Invoke = %v", got)
	}
	if got, _ := Request("same"); got["kind"] != "service" {
		t.Fatalf("Request = %v", got)
	}
	for i := 0; i < 4; i++ {
		name := []string{"a", "b"}[i%2]
		got, res := Request(name)
		if (res != nil && res.Fail()) || got["name"] != []string{"a", "b"}[i%2] {
			t.Fatalf("round robin = %v, %v", got, res)
		}
	}
	meta := NewContext(context.Background())
	if got := meta.Request("same"); got["kind"] != "service" || meta.Result().Fail() {
		t.Fatalf("Meta.Request = %v", got)
	}
	if got := meta.Invoke("topic"); got != nil || meta.Result() == nil || meta.Result().OK() {
		t.Fatal("Invoke treated Listen as a service alias")
	}
	if _, res := Request("missing"); res == nil || res.OK() {
		t.Fatal("missing request succeeded")
	}
	if _, _, found := deliverLocal(meta, "topic", nil); found {
		t.Fatal("local delivery recursed into BUS")
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	meta.WithContext(cancelled)
	if meta.Request("same") != nil || meta.Result() == nil || meta.Result().OK() {
		t.Fatal("cancelled Request succeeded")
	}
}

func TestBusBroadcastAndDispatch(t *testing.T) {
	rt := testRuntime(WithProject("worker"), withTenant("tenant"))
	seen := make(chan string, 16)
	for name, group := range map[string]string{"mail.a": "mail", "mail.b": "mail", "audit": "audit", "default": ""} {
		Register(name, Service{Listen: "created", Group: group, Action: func(ctx *Context) { seen <- ctx.Name }})
	}
	startTestBus(t, rt)
	if core.services["default"].Group != "worker" {
		t.Fatal("default Project group not resolved")
	}
	meta := NewContext(context.Background())
	meta.Result(Fail)
	for _, name := range []string{"mail.a", "mail.b", "audit", "default"} {
		if err := meta.Broadcast(name); err != nil {
			t.Fatal(err)
		}
	}
	waitMemoryJobs()
	counts := map[string]int{}
	for len(seen) > 0 {
		counts[<-seen]++
	}
	if len(counts) != 4 {
		t.Fatalf("broadcast recipients = %v", counts)
	}
	for i := 0; i < 2; i++ {
		if err := meta.Dispatch("mail.a"); err != nil {
			t.Fatal(err)
		}
	}
	waitMemoryJobs()
	counts = map[string]int{}
	for len(seen) > 0 {
		counts[<-seen]++
	}
	if !reflect.DeepEqual(counts, map[string]int{"mail.a": 2}) {
		t.Fatalf("dispatch recipients = %v", counts)
	}
	if meta.Result() != Fail {
		t.Fatal("async notification changed caller result")
	}
	if err := Broadcast("no.listeners"); err != nil {
		t.Fatal(err)
	}
	if err := Dispatch("no.listeners"); err != nil {
		t.Fatal(err)
	}
	if err := Enqueue("no.listeners"); !errors.Is(err, ErrBusNoService) {
		t.Fatalf("missing queue consumer = %v", err)
	}
}

func TestServiceEffectiveGroup(t *testing.T) {
	for _, tc := range []struct{ group, project, want string }{
		{"explicit", "shop", "explicit"}, {"", "shop", "shop"}, {"", "", "default"},
	} {
		if got := serviceGroup(tc.group, Identity{Project: tc.project}); got != tc.want {
			t.Fatalf("group = %q, want %q", got, tc.want)
		}
	}
}

func TestBusQueueSelectsOneAndBroadcastIsolatesRecipients(t *testing.T) {
	rt := testRuntime()
	type observation struct {
		name, value string
		attempt     int
	}
	seen := make(chan observation, 8)
	for _, name := range []string{"a", "b"} {
		Register(name, Service{Listen: "shared", Group: name, Action: func(ctx *Context) {
			payload := ctx.Input["nested"].(Map)
			seen <- observation{ctx.Name, payload["value"].(string), ctx.Attempt()}
			payload["value"] = ctx.Name
		}})
	}
	startTestBus(t, rt)
	value := Map{"nested": Map{"value": "original"}}
	for _, name := range []string{"a", "b"} {
		if err := Enqueue(name, value); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"a", "b"} {
		if err := Broadcast(name, value); err != nil {
			t.Fatal(err)
		}
	}
	waitMemoryJobs()
	counts := map[observation]int{}
	for len(seen) > 0 {
		counts[<-seen]++
	}
	for _, name := range []string{"a", "b"} {
		for _, attempt := range []int{0, 1} {
			if counts[observation{name, "original", attempt}] != 1 {
				t.Fatalf("deliveries = %v", counts)
			}
		}
	}
	if len(counts) != 4 || value["nested"].(Map)["value"] != "original" {
		t.Fatalf("unexpected deliveries/payload: %v, %v", counts, value)
	}
}

func TestBusQueueRetriesAndSnapshots(t *testing.T) {
	rt := testRuntime()
	type attempt struct {
		id       string
		number   int
		language string
		payload  string
		at       time.Time
	}
	seen := make(chan attempt, 4)
	gate := make(chan struct{})
	Register("job", Service{Retry: []time.Duration{10 * time.Millisecond, 15 * time.Millisecond}, Action: func(ctx *Context) (Map, Res) {
		<-gate
		payload := ctx.Input["nested"].(Map)
		seen <- attempt{ctx.Id(), ctx.Attempt(), ctx.Language(), payload["value"].(string), time.Now()}
		payload["value"] = "mutated by handler"
		if ctx.Attempt() < 3 {
			return nil, Retry
		}
		return Map{"ok": true}, OK
	}})
	startTestBus(t, rt)
	ctx, cancel := context.WithCancel(context.Background())
	meta := NewContext(ctx)
	meta.Language("original")
	value := Map{"nested": Map{"value": "original"}}
	if err := meta.Enqueue("job", value); err != nil {
		t.Fatal(err)
	}
	cancel() // Accepted jobs outlive their HTTP/entry request.
	meta.Reset(context.Background())
	meta.Language("reused")
	value["nested"].(Map)["value"] = "caller mutation"
	close(gate)
	first := receiveBus(t, seen)
	second := receiveBus(t, seen)
	third := receiveBus(t, seen)
	waitMemoryJobs()
	for i, item := range []attempt{first, second, third} {
		if item.id == "" || item.id != first.id || item.number != i+1 || item.language != "original" || item.payload != "original" {
			t.Fatalf("attempt snapshot = %#v", item)
		}
	}
	if second.at.Sub(first.at) < 10*time.Millisecond || third.at.Sub(second.at) < 15*time.Millisecond {
		t.Fatal("retry delays were skipped")
	}
	if failures := BusFailures(); len(failures) != 0 {
		t.Fatalf("successful job recorded as failed: %v", failures)
	}
}

func TestBusPanicIsTerminalForQueuesAndNotifications(t *testing.T) {
	rt := testRuntime()
	seen := make(chan int, 16)
	Register("broken", Service{Retry: []time.Duration{0}, Action: func(ctx *Context) {
		seen <- ctx.Attempt()
		panic("broken")
	}})
	startTestBus(t, rt)
	if err := Broadcast("broken"); err != nil {
		t.Fatal(err)
	}
	if err := Dispatch("broken"); err != nil {
		t.Fatal(err)
	}
	if err := Enqueue("broken", Map{"v": "saved"}); err != nil {
		t.Fatal(err)
	}
	waitMemoryJobs()
	counts := map[int]int{}
	for len(seen) > 0 {
		counts[<-seen]++
	}
	if !reflect.DeepEqual(counts, map[int]int{0: 2, 1: 1}) {
		t.Fatalf("attempts = %v", counts)
	}
	failures := BusFailures()
	if len(failures) != 1 || failures[0].Attempts != 1 || failures[0].ID == "" || failures[0].Error == "" {
		t.Fatalf("failures = %#v", failures)
	}
	failures[0].Value["v"] = "changed"
	if BusFailures()[0].Value["v"] != "saved" {
		t.Fatal("failure payload leaked")
	}
}

func TestBusCapacityAndShutdown(t *testing.T) {
	rt := testRuntime()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"bus":{"options":{"workers":1,"capacity":1}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DUBI_CONFIG", path)
	started := make(chan struct{}, 1)
	finished := make(chan struct{}, 1)
	Register("fan", Notification{})
	for _, name := range []string{"fan.a", "fan.b"} {
		Register(name, Service{Listen: "fan", Group: name, Action: func(*Context) { t.Error("partial fan-out despite rejected admission") }})
	}
	Register("block", Service{Action: func(ctx *Context) { started <- struct{}{}; <-ctx.Done(); finished <- struct{}{} }})
	startTestBus(t, rt)
	if err := Notify("fan"); !errors.Is(err, ErrBusFull) {
		t.Fatalf("fan-out capacity = %v", err)
	}
	if err := Enqueue("block"); err != nil {
		t.Fatal(err)
	}
	receiveBus(t, started)
	if err := Enqueue("block"); !errors.Is(err, ErrBusFull) {
		t.Fatalf("capacity = %v", err)
	}
	if err := rt.End(); err != nil {
		t.Fatal(err)
	}
	receiveBus(t, finished)
	if err := Enqueue("block"); !errors.Is(err, ErrBusNotReady) {
		t.Fatalf("enqueue after stop = %v", err)
	}
	if _, res := Request("block"); res == nil || res.OK() {
		t.Fatal("request after stop succeeded")
	}
}

func TestBusShutdownCancelsRetry(t *testing.T) {
	rt := testRuntime()
	seen := make(chan int, 4)
	Register("retry", Service{Retry: []time.Duration{time.Hour}, Action: func(ctx *Context) Res { seen <- ctx.Attempt(); return Retry }})
	startTestBus(t, rt)
	if err := Enqueue("retry"); err != nil {
		t.Fatal(err)
	}
	receiveBus(t, seen)
	done := make(chan error, 1)
	go func() { done <- rt.End() }()
	if err := receiveBus(t, done); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 0 {
		t.Fatal("retry ran after stop")
	}
}

func TestBusStartupRetryRebuildsSelectedSubscriptions(t *testing.T) {
	rt := testRuntime()
	Register("keep", Service{Listen: "shared", Action: func(*Context) Map { return Map{"keep": true} }})
	Register("removed", Service{Listen: "removed", Action: func(*Context) Map { return Map{"wrong": true} }})
	Register("selected", Profile{Include: []string{"core:service:keep"}})
	testLifecycleModule.startError = errors.New("startup failure")
	if err := rt.Run(""); err == nil {
		t.Fatal("startup unexpectedly succeeded")
	}
	if err := Broadcast("shared"); !errors.Is(err, ErrBusNotReady) {
		t.Fatalf("BUS active after rollback: %v", err)
	}
	testLifecycleModule.startError = nil
	startTestBus(t, rt, "selected")
	if data, _ := Request("keep"); data["keep"] != true {
		t.Fatalf("selected subscription = %v", data)
	}
	if _, result := Invoke("removed"); result == nil || result.OK() {
		t.Fatal("old subscription survived startup retry")
	}
}

func TestBusConcurrentDispatchAndStop(t *testing.T) {
	rt := testRuntime()
	Register("hello", Service{Action: func(*Context) {}})
	startTestBus(t, rt)
	var calls sync.WaitGroup
	for i := 0; i < 8; i++ {
		calls.Add(1)
		go func() {
			defer calls.Done()
			for j := 0; j < 30; j++ {
				if err := Dispatch("hello"); err != nil && !errors.Is(err, ErrBusNotReady) && !errors.Is(err, context.Canceled) && !errors.Is(err, ErrBusFull) {
					t.Error(err)
				}
			}
		}()
	}
	if err := rt.End(); err != nil {
		t.Fatal(err)
	}
	calls.Wait()
}

func TestBusRejectsInvalidRetryAndOptions(t *testing.T) {
	rt := testRuntime()
	Register("invalid", Service{Retry: []time.Duration{-time.Second}})
	if err := rt.Run(""); err == nil {
		t.Fatal("negative retry accepted")
	}
	for _, options := range []Map{{"workers": 0}, {"capacity": -1}, {"workers": 1.5}, {"unknown": 1}} {
		if _, err := parseMemoryBusOptions(Map{"bus": Map{"options": options}}); err == nil {
			t.Fatalf("invalid options accepted: %v", options)
		}
	}
}
