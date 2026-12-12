package dubi

import (
	"context"
	"strconv"
	"testing"
	"time"
)

func TestNextIDLeasesClusterIDs(t *testing.T) {
	f := newFakeDubi(t)
	f.connect(t)
	ctx := context.Background()
	seen := map[int64]bool{}
	for i := 0; i < 600; i++ {
		id, err := NextID(ctx)
		if err != nil || id <= 0 || seen[id] || id>>10&(1<<11-1) != 9 {
			t.Fatalf("NextID = %d, %v", id, err)
		}
		seen[id] = true
	}
	id36, err := NextID36(ctx)
	if n, perr := strconv.ParseInt(id36, 36, 64); err != nil || perr != nil || seen[n] {
		t.Fatalf("NextID36 = %q, %v", id36, err)
	}
	id16, err := NextID16(ctx)
	if n, perr := strconv.ParseInt(id16, 16, 64); err != nil || perr != nil || len(id16) != 16 || seen[n] {
		t.Fatalf("NextID16 = %q, %v", id16, err)
	}
	// Once a block is at hand, request IDs are cluster IDs too.
	deadline := time.Now().Add(5 * time.Second)
	for {
		id := NewContext(context.Background()).Id()
		if n, err := strconv.ParseInt(id, 16, 64); err == nil && len(id) == 16 && n>>10&(1<<11-1) == 9 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("request ID %q is not a leased cluster ID", id)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestNextIDRequiresConnection(t *testing.T) {
	Reset()
	t.Cleanup(Reset)
	if _, err := NextID(context.Background()); err == nil {
		t.Fatal("NextID without DUBI succeeded")
	}
	if id := NewContext(context.Background()).Id(); id == "" {
		t.Fatal("request IDs must not depend on DUBI")
	}
}
