package dubi

import (
	"compress/gzip"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/dubi-project/dubi-go/client"
)

// fakeDubi is a minimal TLS stand-in for the DUBI API Gateway: identity and
// the Cache entry operations, with request-ID replay like the real server.
type fakeDubi struct {
	t      *testing.T
	server *httptest.Server
	ca     []byte

	mu         sync.Mutex
	entries    map[string]fakeEntry // cachebase/key
	receipts   map[string]string    // request ID -> response body
	requestIDs []string
	cachebases map[string]string // key -> id
	// failNext makes the next n writes commit but answer outcome_unknown.
	failNext int
	// tick is the next logical Snowflake position leased by /v1/ids.
	tick uint64
	// logs holds appended Log records by Logbase name.
	logs map[string][]map[string]any
	// configs holds JSON documents by Config key, for /v1/config/resolve.
	configs map[string]string
}

type fakeEntry struct {
	value   []byte
	version int
}

func newFakeDubi(t *testing.T) *fakeDubi {
	f := &fakeDubi{t: t, entries: map[string]fakeEntry{}, receipts: map[string]string{}, cachebases: map[string]string{"sessions": "cachebase_7"}}
	f.server = httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.server.Close)
	f.ca = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: f.server.Certificate().Raw})
	return f
}

// connect points the default Runtime at the fake server.
func (f *fakeDubi) connect(t *testing.T) *process {
	rt := testRuntime(WithEndpoint(f.server.URL), WithToken("good-token"))
	rt.mu.Lock()
	rt.bootstrap.CA = f.ca
	rt.mu.Unlock()
	t.Cleanup(Reset)
	return rt
}

func mergeLayer(dst, src map[string]any) {
	for key, value := range src {
		if left, ok := dst[key].(map[string]any); ok {
			if right, ok := value.(map[string]any); ok {
				mergeLayer(left, right)
				continue
			}
		}
		dst[key] = value
	}
}

func (f *fakeDubi) reply(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func (f *fakeDubi) fail(w http.ResponseWriter, status int, code string) {
	f.reply(w, status, map[string]string{"code": code, "message": code})
}

func (f *fakeDubi) serve(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer good-token" {
		f.fail(w, 401, "unauthorized")
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.URL.Path == "/v1/ids" {
		var in struct {
			Count uint64 `json:"count"`
		}
		if json.NewDecoder(r.Body).Decode(&in) != nil || in.Count == 0 || in.Count > 2048 {
			f.fail(w, 400, "invalid_request")
			return
		}
		tick := f.tick + 1<<20
		f.tick += in.Count
		first := tick>>10<<21 | 9<<10 | tick&0x3ff // worker 9 (11 worker, 10 sequence bits)
		f.reply(w, 200, map[string]any{"first": client.FormatID(int64(first)), "count": in.Count})
		return
	}
	q := r.URL.Query()
	space := q.Get("cachebase_id")
	id := r.Header.Get("Dubi-Request-ID")
	if r.Method != "GET" {
		if id == "" {
			f.fail(w, 400, "invalid_request")
			return
		}
		f.requestIDs = append(f.requestIDs, id)
		if body, ok := f.receipts[id]; ok {
			if f.failNext > 0 {
				f.failNext--
				f.fail(w, 503, "outcome_unknown")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(body))
			return
		}
	}
	var status int
	var out any
	switch {
	case r.URL.Path == "/v1/me":
		status, out = 200, map[string]string{"tenant_id": "tenant_fake"}
	case r.URL.Path == "/v1/config/resolve":
		merged, sources := map[string]any{}, []map[string]string{}
		for i, key := 1, q.Get("key"); i <= len(key); i++ {
			if i < len(key) && key[i] != '/' {
				continue
			}
			if raw, ok := f.configs[key[:i]]; ok {
				var layer map[string]any
				if json.Unmarshal([]byte(raw), &layer) != nil {
					f.fail(w, 400, "invalid_request")
					return
				}
				mergeLayer(merged, layer)
				sources = append(sources, map[string]string{"key": key[:i]})
			}
		}
		if len(sources) == 0 {
			f.fail(w, 404, "not_found")
			return
		}
		status, out = 200, map[string]any{"key": q.Get("key"), "value": merged, "sources": sources}
	case r.URL.Path == "/v1/cache/cachebases":
		items := []map[string]string{}
		for key, id := range f.cachebases {
			items = append(items, map[string]string{"id": id, "key": key})
		}
		status, out = 200, map[string]any{"items": items, "next_cursor": ""}
	case r.URL.Path == "/v1/cache":
		items := []map[string]string{}
		for name := range f.entries {
			s, key, _ := strings.Cut(name, "/")
			if s == space && strings.HasPrefix(key, q.Get("prefix")) {
				items = append(items, map[string]string{"key": key})
			}
		}
		status, out = 200, map[string]any{"items": items, "next_cursor": ""}
	case r.URL.Path == "/v1/cache/entry":
		name := space + "/" + q.Get("key")
		entry, exists := f.entries[name]
		switch r.Method {
		case "GET":
			if !exists {
				f.fail(w, 404, "not_found")
				return
			}
			status, out = 200, map[string]any{"version": strconv.Itoa(entry.version), "value": entry.value, "expires_at": 0, "ttl_ms": -1}
		case "PUT":
			var m struct {
				Value    []byte `json:"value"`
				Version  string `json:"version"`
				IfAbsent bool   `json:"if_absent"`
			}
			if json.NewDecoder(r.Body).Decode(&m) != nil {
				f.fail(w, 400, "invalid_request")
				return
			}
			if m.IfAbsent && exists || m.Version != "" && (!exists || m.Version != strconv.Itoa(entry.version)) {
				f.fail(w, 409, "version_conflict")
				return
			}
			f.entries[name] = fakeEntry{value: m.Value, version: entry.version + 1}
			status, out = 200, map[string]any{"request_id": id, "version": strconv.Itoa(entry.version + 1)}
		case "DELETE":
			delete(f.entries, name)
			status, out = 200, map[string]any{"request_id": id, "deleted": exists}
		}
	case strings.HasPrefix(r.URL.Path, "/v1/log/logbases/") && strings.HasSuffix(r.URL.Path, "/append"):
		name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/log/logbases/"), "/append")
		var body io.Reader = r.Body
		if r.Header.Get("Content-Encoding") == "gzip" {
			z, err := gzip.NewReader(r.Body)
			if err != nil {
				f.fail(w, 400, "invalid_request")
				return
			}
			body = z
		}
		raw, _ := io.ReadAll(body)
		items := []map[string]any{}
		for i, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
			var record map[string]any
			if json.Unmarshal([]byte(line), &record) != nil {
				f.fail(w, 400, "invalid_request")
				return
			}
			if f.logs == nil {
				f.logs = map[string][]map[string]any{}
			}
			f.logs[name] = append(f.logs[name], record)
			items = append(items, map[string]any{"index": i, "id": id + "-" + strconv.Itoa(i), "status": "committed"})
		}
		status, out = 200, map[string]any{"logbase_id": "lb_" + name, "items": items, "complete": true}
	case r.URL.Path == "/v1/cache/increment":
		var m struct {
			Delta string `json:"delta"`
		}
		_ = json.NewDecoder(r.Body).Decode(&m)
		name := space + "/" + q.Get("key")
		delta, _ := strconv.ParseInt(m.Delta, 10, 64)
		current, _ := strconv.ParseInt(string(f.entries[name].value), 10, 64)
		next := strconv.FormatInt(current+delta, 10)
		f.entries[name] = fakeEntry{value: []byte(next), version: f.entries[name].version + 1}
		status, out = 200, map[string]any{"request_id": id, "value": next}
	default:
		f.fail(w, 404, "not_found")
		return
	}
	body, _ := json.Marshal(out)
	if r.Method != "GET" {
		f.receipts[id] = string(body)
		if f.failNext > 0 {
			f.failNext--
			f.fail(w, 503, "outcome_unknown")
			return
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}
