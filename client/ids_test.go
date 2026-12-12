package client

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// idServer leases blocks the way a DUBI Node does: worker 5, consecutive
// logical positions.
type idServer struct {
	tick   atomic.Uint64
	leases atomic.Int32
	fail   atomic.Bool
	sizes  sync.Map
}

func (s *idServer) client(t *testing.T, random bool) *Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/v1/ids" {
			_, _ = io.WriteString(w, `{"request_id":"x","version":"1"}`)
			return
		}
		if s.fail.Load() {
			w.WriteHeader(404)
			_, _ = io.WriteString(w, `{"code":"not_found"}`)
			return
		}
		body, _ := io.ReadAll(r.Body)
		count, _ := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(string(body), `{"count":`), `}`))
		s.leases.Add(1)
		s.sizes.Store(count, true)
		end := s.tick.Add(uint64(count))
		tick := end - uint64(count) + 1<<20
		first := tick>>idSequenceBits<<(idWorkerBits+idSequenceBits) | 5<<idSequenceBits | tick&(1<<idSequenceBits-1)
		_, _ = io.WriteString(w, `{"first":"`+FormatID(int64(first))+`","count":`+strconv.Itoa(count)+`}`)
	}))
	t.Cleanup(server.Close)
	c, err := New(Options{Endpoints: []string{server.URL}, Token: "tok", MaxAttempts: 1, RandomRequestIDs: random})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestNextIDIsUniqueAndLeasesInBlocks(t *testing.T) {
	s := &idServer{}
	c := s.client(t, true)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var mu sync.Mutex
	seen := map[int64]bool{}
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 1000; i++ {
				id, err := c.NextID(ctx)
				if err != nil {
					t.Error(err)
					return
				}
				mu.Lock()
				if id <= 0 || seen[id] || id>>idSequenceBits&(1<<idWorkerBits-1) != 5 {
					t.Errorf("bad or repeated ID %d", id)
				}
				seen[id] = true
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if n := s.leases.Load(); n < 4 || n > 40 {
		t.Fatalf("8000 IDs took %d leases", n)
	}
	if _, grew := s.sizes.Load(512); !grew {
		t.Fatal("lease size did not grow under load")
	}
	id36, err := c.NextID36(ctx)
	if n, perr := strconv.ParseInt(id36, 36, 64); err != nil || perr != nil || seen[n] {
		t.Fatalf("NextID36 = %q, %v", id36, err)
	}
	id16, err := c.NextID16(ctx)
	if n, perr := strconv.ParseInt(id16, 16, 64); err != nil || perr != nil || len(id16) != 16 || seen[n] {
		t.Fatalf("NextID16 = %q, %v", id16, err)
	}
}

func TestBlockValueCrossesSequenceIntoTime(t *testing.T) {
	// The last sequence slot of a millisecond is followed by the first of the
	// next one; the worker bits stay in place.
	first := int64(7<<(idWorkerBits+idSequenceBits) | 3<<idSequenceBits | (1<<idSequenceBits - 1))
	b := idBlock{first: first, count: 2}
	if b.value(0) != first || b.value(1) != 8<<(idWorkerBits+idSequenceBits)|3<<idSequenceBits {
		t.Fatalf("values = %x %x", b.value(0), b.value(1))
	}
	if !b.valid() || (idBlock{first: 7 << (idWorkerBits + idSequenceBits), count: 1}).valid() {
		t.Fatal("a block from worker 0 must be rejected")
	}
}

func TestRequestIDsComeFromLeasesWithoutWaiting(t *testing.T) {
	s := &idServer{}
	c := s.client(t, false)
	ctx := context.Background()
	first, err := c.Config().Put(ctx, "k", []byte(`1`))
	if err != nil || !strings.HasPrefix(first.RequestID, "r-") && first.RequestID != "x" {
		t.Fatalf("first write = %+v, %v", first, err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		o, err := c.collect(nil, optRequestID)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(o.requestID, "r-") {
			if _, err := strconv.ParseInt(o.requestID, 16, 64); err != nil || !ValidRequestID(o.requestID) {
				t.Fatalf("request ID %q", o.requestID)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no leased request ID")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestIDLeaseFailure(t *testing.T) {
	s := &idServer{}
	s.fail.Store(true)
	c := s.client(t, false)
	if _, err := c.NextID(context.Background()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("NextID = %v", err)
	}
	for i := 0; i < 100; i++ {
		if o, _ := c.collect(nil, optRequestID); !strings.HasPrefix(o.requestID, "r-") {
			t.Fatalf("request ID %q", o.requestID)
		}
	}
	if n := s.leases.Load(); n != 0 {
		t.Fatalf("failed leases counted %d", n)
	}
	s.fail.Store(false)
	if id, err := c.NextID(context.Background()); err != nil || id <= 0 {
		t.Fatalf("NextID after recovery = %d, %v", id, err)
	}
}
