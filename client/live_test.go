package client

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

// TestLive runs the SDK against a real DUBI API Gateway. It is skipped unless
// DUBI_LIVE=1, with DUBI_ENDPOINT, DUBI_TOKEN and optionally DUBI_CA set.
func TestLive(t *testing.T) {
	if os.Getenv("DUBI_LIVE") != "1" {
		t.Skip("set DUBI_LIVE=1 with DUBI_ENDPOINT and DUBI_TOKEN")
	}
	c, err := FromEnv()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	run := strings.ToLower(NewRequestID()[2:10])

	t.Run("me", func(t *testing.T) {
		me, err := c.Me(ctx)
		if err != nil || me.TenantID == "" {
			t.Fatalf("Me = %+v, %v", me, err)
		}
		bad, _ := New(Options{Endpoints: c.Endpoints(), Token: "not-a-token", CA: mustCA(t)})
		if _, err := bad.Me(ctx); !errors.Is(err, ErrUnauthorized) {
			t.Fatalf("bad Token = %v", err)
		}
	})

	t.Run("config", func(t *testing.T) {
		cfg := c.Config()
		key := "sdk-" + run
		w, err := cfg.Put(ctx, key, []byte(`{"a":1}`), IfAbsent())
		if err != nil || w.Version == "" {
			t.Fatalf("Put = %+v, %v", w, err)
		}
		if _, err := cfg.Put(ctx, key, []byte("x"), IfAbsent()); !errors.Is(err, ErrVersionConflict) {
			t.Fatalf("second IfAbsent = %v", err)
		}
		e, err := cfg.Get(ctx, key)
		if err != nil || string(e.Value) != `{"a":1}` || e.Version != w.Version {
			t.Fatalf("Get = %+v, %v", e, err)
		}
		if _, err := cfg.Put(ctx, key, []byte("y"), IfVersion("stale")); !errors.Is(err, ErrVersionConflict) {
			t.Fatalf("stale IfVersion = %v", err)
		}
		if _, err := cfg.Put(ctx, key, []byte("y"), IfVersion(e.Version)); err != nil {
			t.Fatal(err)
		}
		items, err := cfg.GetMany(ctx, []string{key, "missing-" + run}, Consistency("lease"))
		if err != nil || len(items) != 2 || string(items[0].Entry.Value) != "y" || !errors.Is(items[1].Err, ErrNotFound) {
			t.Fatalf("GetMany = %+v, %v", items, err)
		}
		// Same request ID and body replays the first result.
		id := NewRequestID()
		first, err := cfg.Delete(ctx, key, WithRequestID(id))
		if err != nil || !first.Deleted {
			t.Fatalf("Delete = %+v, %v", first, err)
		}
		again, err := cfg.Delete(ctx, key, WithRequestID(id))
		if err != nil || !again.Replayed || again.Version != first.Version {
			t.Fatalf("replayed Delete = %+v, %v", again, err)
		}
		if _, err := cfg.Get(ctx, key); !errors.Is(err, ErrNotFound) {
			t.Fatalf("Get after delete = %v", err)
		}
	})

	t.Run("cache", func(t *testing.T) {
		cache := c.Cache()
		key := "sdk-" + run
		w, err := cache.Put(ctx, key, []byte("hello"), TTL(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		e, err := cache.Get(ctx, key, NoMemoryCache())
		if err != nil || string(e.Value) != "hello" || e.Version != w.Version || e.TTL <= 0 || e.TTL > time.Hour {
			t.Fatalf("Get = %+v, %v", e, err)
		}
		if _, err := cache.Put(ctx, key, []byte("x"), IfAbsent()); !errors.Is(err, ErrVersionConflict) {
			t.Fatalf("IfAbsent on existing = %v", err)
		}
		if _, err := cache.Put(ctx, key, []byte("x"), IfVersion(e.Version), TTL(time.Hour)); err != nil {
			t.Fatal(err)
		}
		if _, err := cache.Expire(ctx, key, 0); err != nil {
			t.Fatal(err)
		}
		if ttl, err := cache.TTL(ctx, key); err != nil || ttl != -1 {
			t.Fatalf("TTL after persist = %v, %v", ttl, err)
		}
		counter := key + "-n"
		if n, err := cache.Increment(ctx, counter, 40); err != nil || n.Value != 40 {
			t.Fatalf("Increment = %+v, %v", n, err)
		}
		if n, err := cache.Increment(ctx, counter, 2); err != nil || n.Value != 42 {
			t.Fatalf("Increment = %+v, %v", n, err)
		}
		puts := []CachePut{{Key: key + "-a", Value: []byte("A")}, {Key: key + "-b", Value: []byte("B"), TTL: time.Minute}}
		written, err := cache.PutMany(ctx, puts)
		if err != nil || len(written) != 2 || written[0].Err != nil || written[1].Err != nil || puts[0].RequestID == "" || puts[1].ExpiresAt.IsZero() {
			t.Fatalf("PutMany = %+v, %v", written, err)
		}
		// Resending the same slice replays every item.
		replayed, err := cache.PutMany(ctx, puts)
		if err != nil || !replayed[0].Result.Replayed {
			t.Fatalf("PutMany replay = %+v, %v", replayed, err)
		}
		items, err := cache.GetMany(ctx, []string{key + "-a", "missing", key + "-b"})
		if err != nil || string(items[0].Entry.Value) != "A" || !errors.Is(items[1].Err, ErrNotFound) || string(items[2].Entry.Value) != "B" {
			t.Fatalf("GetMany = %+v, %v", items, err)
		}
		page, err := cache.List(ctx, ListOptions{Prefix: key, Limit: 100})
		if err != nil || len(page.Items) != 4 {
			t.Fatalf("List = %+v, %v", page, err)
		}
		deleted, err := cache.DeleteMany(ctx, []CacheDelete{{Key: key + "-a"}, {Key: key + "-b"}, {Key: counter}})
		if err != nil || deleted[0].Err != nil || !deleted[0].Result.Deleted {
			t.Fatalf("DeleteMany = %+v, %v", deleted, err)
		}
		if r, err := cache.Delete(ctx, key); err != nil || !r.Deleted {
			t.Fatalf("Delete = %+v, %v", r, err)
		}
		if _, err := cache.Get(ctx, key); !errors.Is(err, ErrNotFound) {
			t.Fatalf("Get after delete = %v", err)
		}
	})

	t.Run("cachebase", func(t *testing.T) {
		name := "sdk_" + run
		if _, err := c.CreateCachebase(ctx, name, "SDK 测试"); err != nil {
			t.Fatal(err)
		}
		fresh, _ := New(Options{Endpoints: c.Endpoints(), Token: os.Getenv("DUBI_TOKEN"), CA: mustCA(t)})
		named := fresh.Cachebase(name) // resolves the key on first use
		if _, err := named.Put(ctx, "k", []byte("v")); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Cache().Get(ctx, "k"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("named value leaked into default: %v", err)
		}
		info, err := named.Info(ctx)
		if err != nil || info.Key != name {
			t.Fatalf("Info = %+v, %v", info, err)
		}
		if _, err := named.Drop(ctx, info.Version); err != nil {
			t.Fatal(err)
		}
		if _, err := fresh.Cachebase("nope_"+run).Get(ctx, "k"); err == nil || !strings.Contains(err.Error(), "cachebase_not_found") {
			t.Fatalf("unknown Cachebase = %v", err)
		}
	})

	t.Run("file", func(t *testing.T) {
		key := "sdk" + run
		if _, err := c.CreateBucket(ctx, key, "SDK 测试"); err != nil {
			t.Fatal(err)
		}
		b := c.Bucket(key)
		content := []byte("hello file")
		w, err := b.Put(ctx, "docs/hello.txt", bytes.NewReader(content), ContentType("text/plain; charset=utf-8"), Metadata(map[string]string{"owner": "sdk"}))
		if err != nil || w.Size != int64(len(content)) || w.Revision == "" {
			t.Fatalf("Put = %+v, %v", w, err)
		}
		if _, err := b.Put(ctx, "docs/hello.txt", bytes.NewReader(content), IfAbsent()); !errors.Is(err, ErrVersionConflict) {
			t.Fatalf("IfAbsent = %v", err)
		}
		reader, err := b.Get(ctx, "docs/hello.txt")
		if err != nil {
			t.Fatal(err)
		}
		got, _ := io.ReadAll(reader)
		reader.Close()
		if string(got) != string(content) || reader.Info.Mimetype != "text/plain" || reader.Info.Charset != "utf-8" || reader.Info.Revision != w.Revision {
			t.Fatalf("Get = %q %+v", got, reader.Info)
		}
		info, err := b.Stat(ctx, "docs/hello.txt")
		if err != nil || info.Metadata["owner"] != "sdk" {
			t.Fatalf("Stat = %+v, %v", info, err)
		}
		if _, err := b.Copy(ctx, "docs/copy.txt", CopySource{File: "docs/hello.txt"}); err != nil {
			t.Fatal(err)
		}
		if _, err := b.Rename(ctx, "docs/copy.txt", "docs/moved.txt", "stale"); !errors.Is(err, ErrVersionConflict) {
			t.Fatalf("Rename with stale revision = %v", err)
		}
		copied, _ := b.Stat(ctx, "docs/copy.txt")
		if _, err := b.Rename(ctx, "docs/copy.txt", "docs/moved.txt", copied.Revision); err != nil {
			t.Fatal(err)
		}
		page, err := b.List(ctx, FileListOptions{Prefix: "docs/"})
		if err != nil || len(page.Items) != 2 {
			t.Fatalf("List = %+v, %v", page, err)
		}
		dirs, err := b.List(ctx, FileListOptions{Delimiter: "/"})
		if err != nil || len(dirs.Prefixes) != 1 || dirs.Prefixes[0] != "docs/" {
			t.Fatalf("List with delimiter = %+v, %v", dirs, err)
		}
		status, err := c.FileRequest(ctx, w.RequestID)
		if err != nil || status.State != "committed" {
			t.Fatalf("FileRequest = %+v, %v", status, err)
		}
		for _, f := range []string{"docs/hello.txt", "docs/moved.txt"} {
			if _, err := b.Delete(ctx, f); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := b.Stat(ctx, "docs/hello.txt"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("Stat after delete = %v", err)
		}
		bucket, err := b.Info(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := b.Drop(ctx, bucket.Revision); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("log", func(t *testing.T) {
		lb := c.Logbase("")
		records := []any{
			map[string]any{"_msg": "sdk request failed", "service": "sdk-" + run, "level": "error", "status": 503},
			map[string]any{"_msg": "sdk ok", "service": "sdk-" + run, "level": "info"},
		}
		r, err := lb.Append(ctx, records)
		if err != nil || !r.Complete || len(r.Items) != 2 || r.Items[0].ID == "" {
			t.Fatalf("Append = %+v, %v", r, err)
		}
		again, err := lb.Append(ctx, records, WithRequestID(r.RequestID))
		if err != nil || again.Items[0].ID != r.Items[0].ID {
			t.Fatalf("replayed Append = %+v, %v", again, err)
		}
		status, err := lb.AppendStatus(ctx, r.RequestID)
		if err != nil || !status.Complete {
			t.Fatalf("AppendStatus = %+v, %v", status, err)
		}
		// Appends become searchable once indexed; poll briefly.
		var page LogPage
		deadline := time.Now().Add(30 * time.Second)
		for {
			page, err = lb.Query(ctx, LogQuery{Query: `service:="sdk-` + run + `"`, Start: time.Now().Add(-time.Hour)})
			if err == nil && len(page.Records) == 2 || time.Now().After(deadline) {
				break
			}
			time.Sleep(500 * time.Millisecond)
		}
		if err != nil || len(page.Records) != 2 {
			t.Fatalf("Query = %+v, %v", page, err)
		}
		names, err := lb.FieldNames(ctx, LogQuery{Query: `service:="sdk-` + run + `"`, Start: time.Now().Add(-time.Hour)})
		if err != nil || !contains(names.Values, "level") {
			t.Fatalf("FieldNames = %+v, %v", names, err)
		}
		values, err := lb.FieldValues(ctx, "level", LogQuery{Query: `service:="sdk-` + run + `"`, Start: time.Now().Add(-time.Hour)})
		if err != nil || !contains(values.Values, "error") || !contains(values.Values, "info") {
			t.Fatalf("FieldValues = %+v, %v", values, err)
		}
		if info, err := lb.Info(ctx); err != nil || info.Name != "default" {
			t.Fatalf("Info = %+v, %v", info, err)
		}
	})
}

func mustCA(t *testing.T) []byte {
	path := os.Getenv("DUBI_CA")
	if path == "" {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func contains(values []string, want string) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}
