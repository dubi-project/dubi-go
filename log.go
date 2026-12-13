package dubi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	. "github.com/dubi-project/dubi-go/base"
	"github.com/dubi-project/dubi-go/client"
	"github.com/dubi-project/dubi-go/internal/config"
)

// Logging. ctx.Log.Debug, Info, Warn and Error write a record with the
// request's identity; dubi.Debug and friends write process records.
// Arguments follow log/slog: key-value pairs or slog.Attr values, and a Map
// adds its entries. ctx.Log.Logger() is the same output as a *slog.Logger.
//
// Records go to the console and, once the process is connected, to the DUBI
// Logbase in the background: a log call never waits for the network, and a
// record that finds the queue full is dropped and counted. End flushes.
//
// A record carries _msg, _time, level ("debug", "info", "warn" or "error"),
// node, and for a request request_id, trace_id, span_id and call.
//
//	log:
//	  level: info        # debug, info, warn or error; lower levels are skipped
//	  console: true      # also print records to stderr
//	  logbase: orders    # the Logbase records go to; the Project's by default

// Log is ctx.Log: the process's Logbase, and Base for any other.
//
//	ctx.Log.Info("order paid", "order", id)
//	ctx.Log.Base("audit").Warn("refund", "order", id)
//	page, err := ctx.Log.Query(client.LogQuery{Query: "level:error"})
//
// Query, FieldNames, FieldValues and Append are client.Logbase's, without
// the context argument.
type Log struct {
	LogBase // the process's Logbase: log.logbase, or the Project's
}

// LogBase is one Logbase, bound to the request.
type LogBase struct {
	m    *Context
	name string // empty: the process's
}

// Base returns a Logbase by name: the process's without one.
func (l Log) Base(name ...string) LogBase {
	if len(name) == 0 || name[0] == "" {
		return LogBase{m: l.m}
	}
	return LogBase{m: l.m, name: name[0]}
}

// Debug, Info, Warn and Error write a record for this request.
func (b LogBase) Debug(msg string, args ...any) { b.log(slog.LevelDebug, msg, args) }
func (b LogBase) Info(msg string, args ...any)  { b.log(slog.LevelInfo, msg, args) }
func (b LogBase) Warn(msg string, args ...any)  { b.log(slog.LevelWarn, msg, args) }
func (b LogBase) Error(msg string, args ...any) { b.log(slog.LevelError, msg, args) }

// Logger returns this request's records as a *slog.Logger.
func (b LogBase) Logger() *slog.Logger {
	m := b.m
	if m == nil && b.name == "" {
		return Logger()
	}
	if m != nil && b.name == "" {
		if m.logger == nil {
			m.logger = slog.New(&logHandler{c: m})
		}
		return m.logger
	}
	return slog.New(&logHandler{c: m, base: b.name})
}

func (b LogBase) log(level slog.Level, msg string, args []any) {
	if !logs.enabled(level) {
		return
	}
	var ctx context.Context = context.Background()
	if b.m != nil {
		ctx = b.m
	}
	b.Logger().Log(ctx, level, msg, expandArgs(args)...)
}

// Append adds records now and waits for the result, unlike Info and the
// other level methods. Options: client.WithRequestID; without it the ID is
// derived from the request.
func (b LogBase) Append(records []any, opts ...client.Option) (client.AppendResult, error) {
	l, ctx, err := b.open()
	if err != nil {
		return client.AppendResult{}, err
	}
	return l.Append(ctx, records, append([]client.Option{client.WithRequestID(writeIDFor(b.m))}, opts...)...)
}

// Query reads one page of records.
func (b LogBase) Query(q client.LogQuery) (client.LogPage, error) {
	l, ctx, err := b.open()
	if err != nil {
		return client.LogPage{}, err
	}
	return l.Query(ctx, q)
}

// FieldNames discovers field names among records matching q.
func (b LogBase) FieldNames(q client.LogQuery) (client.FieldResult, error) {
	l, ctx, err := b.open()
	if err != nil {
		return client.FieldResult{}, err
	}
	return l.FieldNames(ctx, q)
}

// FieldValues lists values of field among records matching q.
func (b LogBase) FieldValues(field string, q client.LogQuery) (client.FieldResult, error) {
	l, ctx, err := b.open()
	if err != nil {
		return client.FieldResult{}, err
	}
	return l.FieldValues(ctx, field, q)
}

func (b LogBase) open() (*client.Logbase, context.Context, error) {
	ctx := b.m.std()
	conn, res := proc().connect(ctx)
	if res.Fail() {
		return nil, ctx, res
	}
	return conn.client.Logbase(logs.baseName(b.name, proc().Identity().Project)), ctx, nil
}

// Debug, Info, Warn and Error write a process record, outside any request.
func Debug(msg string, args ...any) { processLog(slog.LevelDebug, msg, args) }
func Info(msg string, args ...any)  { processLog(slog.LevelInfo, msg, args) }
func Warn(msg string, args ...any)  { processLog(slog.LevelWarn, msg, args) }
func Error(msg string, args ...any) { processLog(slog.LevelError, msg, args) }

var processLogger = slog.New(&logHandler{})

// Logger returns process records as a *slog.Logger.
func Logger() *slog.Logger { return processLogger }

func processLog(level slog.Level, msg string, args []any) {
	if logs.enabled(level) {
		processLogger.Log(context.Background(), level, msg, expandArgs(args)...)
	}
}

// expandArgs turns a Map argument into one attribute per entry.
func expandArgs(args []any) []any {
	for _, arg := range args {
		if _, ok := arg.(Map); ok {
			out := make([]any, 0, len(args)+8)
			for _, arg := range args {
				if values, ok := arg.(Map); ok {
					for key, value := range values {
						out = append(out, slog.Any(key, value))
					}
				} else {
					out = append(out, arg)
				}
			}
			return out
		}
	}
	return args
}

// logHandler binds records to a request; c is nil for process records.
type logHandler struct {
	c      *Context
	base   string      // the Logbase; empty for the process's
	attrs  []slog.Attr // already qualified by their group
	prefix string      // the open group, "a.b."
}

func (h *logHandler) Enabled(_ context.Context, level slog.Level) bool { return logs.enabled(level) }

func (h *logHandler) Handle(_ context.Context, r slog.Record) error {
	logs.emit(h, r)
	return nil
}

func (h *logHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	next := *h
	next.attrs = append(append([]slog.Attr(nil), h.attrs...), qualify(h.prefix, attrs)...)
	return &next
}

func (h *logHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	next := *h
	next.prefix = h.prefix + name + "."
	return &next
}

func qualify(prefix string, attrs []slog.Attr) []slog.Attr {
	if prefix == "" {
		return attrs
	}
	out := make([]slog.Attr, len(attrs))
	for i, a := range attrs {
		out[i] = slog.Attr{Key: prefix + a.Key, Value: a.Value}
	}
	return out
}

// logModule holds the process log settings and the Logbase writer.
type logModule struct {
	level   slog.LevelVar
	console atomic.Bool
	node    atomic.Pointer[string]

	mu      sync.Mutex
	logbase string                    // empty: the Project's
	writers map[string]*client.Writer // by Logbase name
	conn    *connection               // the connection the writers belong to
	stopped bool                      // after End, records stay on the console

	dropped  atomic.Uint64
	lastWarn atomic.Int64
	stderr   sync.Mutex
}

var logs = newLogModule()

// consoleOutput receives console records; tests replace it.
var consoleOutput io.Writer = os.Stderr

func init() { Mount(logs) }

func newLogModule() *logModule {
	l := &logModule{}
	l.console.Store(true)
	return l
}

func (l *logModule) enabled(level slog.Level) bool { return level >= l.level.Level() }

func (*logModule) Register(string, any) {}

func (l *logModule) Config(global Map) error {
	section, _ := config.Section(global["log"])
	level, console, logbase := slog.LevelInfo, true, ""
	if value, ok := section["level"]; ok {
		parsed, ok := parseLevel(fmt.Sprint(value))
		if !ok {
			return fmt.Errorf("dubi: log.level must be debug, info, warn or error, not %q", fmt.Sprint(value))
		}
		level = parsed
	}
	if value, ok := section["console"]; ok {
		on, ok := value.(bool)
		if !ok {
			return fmt.Errorf("dubi: log.console must be true or false")
		}
		console = on
	}
	if value, ok := section["logbase"]; ok {
		if logbase = strings.TrimSpace(fmt.Sprint(value)); logbase == "" {
			return fmt.Errorf("dubi: log.logbase must not be empty")
		}
	}
	l.level.Set(level)
	l.console.Store(console)
	l.mu.Lock()
	if l.logbase != logbase {
		l.closeWriters(time.Second)
		l.logbase = logbase
	}
	l.mu.Unlock()
	return nil
}

func parseLevel(value string) (slog.Level, bool) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "debug":
		return slog.LevelDebug, true
	case "info":
		return slog.LevelInfo, true
	case "warn", "warning":
		return slog.LevelWarn, true
	case "error":
		return slog.LevelError, true
	}
	return 0, false
}

func (l *logModule) Setup(*Context) error {
	node := proc().Identity().Node
	l.node.Store(&node)
	l.mu.Lock()
	l.stopped = false
	l.mu.Unlock()
	return nil
}
func (*logModule) Open(*Context) error  { return nil }
func (*logModule) Start(*Context) error { return nil }
func (*logModule) Stop(*Context) error  { return nil }

// Close keeps the writer: other modules may still log while they close.
// The process flushes it after every module has closed.
func (*logModule) Close(*Context) error { return nil }

// Reset restores the defaults for a fresh process.
func (l *logModule) Reset() {
	l.flush(time.Second)
	l.level.Set(slog.LevelInfo)
	l.console.Store(true)
	l.node.Store(nil)
	l.dropped.Store(0)
	l.mu.Lock()
	l.logbase, l.stopped = "", false
	l.mu.Unlock()
}

// flush sends what is queued, waiting at most timeout, and stops sending to
// DUBI until the next Setup.
func (l *logModule) flush(timeout time.Duration) {
	l.mu.Lock()
	l.stopped = true
	l.closeWriters(timeout)
	l.mu.Unlock()
	if n := l.dropped.Swap(0); n > 0 {
		l.warnConsole(fmt.Sprintf("dubi: %d log records were dropped because the queue was full", n))
	}
}

// closeWriters is called with l.mu held.
func (l *logModule) closeWriters(timeout time.Duration) {
	if len(l.writers) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	for _, writer := range l.writers {
		_ = writer.Close(ctx)
	}
	cancel()
	l.writers, l.conn = nil, nil
}

// baseName resolves a Logbase name: empty means log.logbase, or project.
func (l *logModule) baseName(name, project string) string {
	if name != "" {
		return name
	}
	l.mu.Lock()
	name = l.logbase
	l.mu.Unlock()
	if name == "" {
		name = project
	}
	return name
}

// writerFor returns the writer of a Logbase for the current connection, or
// nil before the process connects or after End.
func (l *logModule) writerFor(base string) *client.Writer {
	conn := proc().link.ready.Load()
	if conn == nil {
		return nil
	}
	project := proc().Identity().Project // before l.mu: Identity takes the process lock
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.stopped {
		return nil
	}
	if l.conn != conn {
		l.closeWriters(time.Second) // the connection changed
	}
	name := base
	if name == "" {
		name = l.logbase
	}
	if name == "" {
		name = project
	}
	if writer := l.writers[name]; writer != nil {
		return writer
	}
	writer, err := conn.client.Logbase(name).NewWriter(client.WriterOptions{Gzip: true})
	if err != nil {
		return nil
	}
	if l.writers == nil {
		l.writers = map[string]*client.Writer{}
	}
	l.writers[name], l.conn = writer, conn
	return writer
}

func (l *logModule) emit(h *logHandler, r slog.Record) {
	fields := make(map[string]any, 8+len(h.attrs)+r.NumAttrs())
	for _, a := range h.attrs {
		addAttr(fields, "", a)
	}
	r.Attrs(func(a slog.Attr) bool {
		addAttr(fields, h.prefix, a)
		return true
	})
	at := r.Time
	if at.IsZero() {
		at = time.Now()
	}
	fields["_msg"] = r.Message
	fields["_time"] = at.UTC().Format(time.RFC3339Nano)
	fields["level"] = levelName(r.Level)
	if node := l.node.Load(); node != nil && *node != "" {
		fields["node"] = *node
	}
	if c := h.c; c != nil && c.request != nil {
		fields["request_id"] = c.id
		if c.traceID != "" {
			fields["trace_id"] = c.traceID
		}
		if c.spanID != "" {
			fields["span_id"] = c.spanID
		}
		if c.Name != "" {
			fields["call"] = c.Name
		}
	}
	if l.console.Load() {
		l.printConsole(at, r.Level, r.Message, fields)
	}
	writer := l.writerFor(h.base)
	if writer == nil {
		return
	}
	raw, err := json.Marshal(fields)
	if err != nil {
		return
	}
	if _, err := writer.Submit(context.Background(), json.RawMessage(raw)); errors.Is(err, client.ErrBackpressure) {
		if l.dropped.Add(1) == 1 || time.Now().UnixNano()-l.lastWarn.Load() > int64(10*time.Second) {
			l.lastWarn.Store(time.Now().UnixNano())
			l.warnConsole("dubi: log queue is full; dropping records")
		}
	}
}

// addAttr stores one attribute; groups are flattened with dots, the way the
// Log module flattens nested objects.
func addAttr(fields map[string]any, prefix string, a slog.Attr) {
	a.Value = a.Value.Resolve()
	if a.Equal(slog.Attr{}) {
		return
	}
	if a.Value.Kind() == slog.KindGroup {
		group := prefix
		if a.Key != "" {
			group += a.Key + "."
		}
		for _, member := range a.Value.Group() {
			addAttr(fields, group, member)
		}
		return
	}
	fields[prefix+a.Key] = attrValue(a.Value)
}

func attrValue(v slog.Value) any {
	switch v.Kind() {
	case slog.KindTime:
		return v.Time().UTC().Format(time.RFC3339Nano)
	case slog.KindDuration:
		return v.Duration().String()
	case slog.KindAny:
		switch value := v.Any().(type) {
		case error:
			return value.Error()
		case fmt.Stringer:
			return value.String()
		}
	}
	return v.Any()
}

func levelName(level slog.Level) string {
	switch {
	case level < slog.LevelInfo:
		return "debug"
	case level < slog.LevelWarn:
		return "info"
	case level < slog.LevelError:
		return "warn"
	}
	return "error"
}

// printConsole writes one line: time, level, message, then the fields in
// key order.
func (l *logModule) printConsole(at time.Time, level slog.Level, msg string, fields map[string]any) {
	var line bytes.Buffer
	line.WriteString(at.Local().Format("2006-01-02 15:04:05.000 "))
	line.WriteString(strings.ToUpper(levelName(level)))
	line.WriteString(strings.Repeat(" ", 6-len(levelName(level))))
	line.WriteString(msg)
	keys := make([]string, 0, len(fields))
	for key := range fields {
		switch key {
		case "_msg", "_time", "level", "node":
		default:
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	for _, key := range keys {
		line.WriteByte(' ')
		line.WriteString(key)
		line.WriteByte('=')
		line.WriteString(consoleValue(fields[key]))
	}
	line.WriteByte('\n')
	l.stderr.Lock()
	_, _ = consoleOutput.Write(line.Bytes())
	l.stderr.Unlock()
}

func consoleValue(value any) string {
	var text string
	switch v := value.(type) {
	case string:
		text = v
	default:
		raw, err := json.Marshal(v)
		if err != nil {
			text = fmt.Sprint(v)
		} else {
			text = string(raw)
		}
	}
	if text == "" || strings.ContainsAny(text, " \t\n\"=") {
		return strconv.Quote(text)
	}
	return text
}

func (l *logModule) warnConsole(message string) {
	l.stderr.Lock()
	_, _ = consoleOutput.Write([]byte(time.Now().Format("2006-01-02 15:04:05.000 ") + "WARN  " + message + "\n"))
	l.stderr.Unlock()
}

// logStartup reports readiness only after every module has started. The
// standard Go logger lets applications redirect output with log.SetOutput.
func (rt *process) logStartup(moduleCount int) {
	rt.mu.Lock()
	identity, entries, started := rt.identity, len(rt.entries), rt.startupAt
	rt.mu.Unlock()
	elapsed := time.Duration(0)
	if !started.IsZero() {
		elapsed = time.Since(started).Round(time.Microsecond)
	}
	var message strings.Builder
	fmt.Fprintf(&message, "dubi: ready modules=%d entries=%d elapsed=%s", moduleCount, entries, elapsed)
	for _, field := range []struct{ name, value string }{
		{"tenant", identity.Tenant},
		{"project", identity.Project},
		{"profile", identity.Profile},
		{"node", identity.Node},
	} {
		if field.value != "" {
			fmt.Fprintf(&message, " %s=%q", field.name, field.value)
		}
	}
	log.Print(message.String())
}
