// Cache example: reads and writes the Project's Cachebase through ctx.Cache
// inside a Method.
//
// Start a development node (dubi dev) on this machine and run it with a
// tenant token (not the admin token dev prints); the endpoint defaults to
// http://127.0.0.1:7714:
//
//	dubi tenant create demo --store ~/.dubi/dev
//	dubi tenant token create demo --store ~/.dubi/dev
//
// For another node, set DUBI_ENDPOINT (and DUBI_CA for a private CA).
//
//	DUBI_TOKEN=<tenant token> go run ./examples/cache
package main

import (
	"errors"
	"fmt"
	"log"
	"time"

	dubi "github.com/dubi-project/dubi-go"
	"github.com/dubi-project/dubi-go/client"
)

func init() {
	dubi.Register("example.cache", dubi.Method{Action: func(ctx *dubi.Context) error {
		prefix := "example:" + ctx.Id() + ":"
		key := prefix + "greeting"

		// Put and Get. Writes carry a request ID derived from this call, so
		// a retried write is not applied twice.
		put, err := ctx.Cache.Put(key, []byte("hello"), client.TTL(time.Minute))
		if err != nil {
			return fmt.Errorf("put: %w", err)
		}
		fmt.Printf("put %s: version=%s request=%s\n", key, put.Version, put.RequestID)

		entry, err := ctx.Cache.Get(key)
		if err != nil {
			return fmt.Errorf("get: %w", err)
		}
		fmt.Printf("get %s: %q version=%s ttl=%s\n", key, entry.Value, entry.Version, entry.TTL.Round(time.Second))

		// TTL.
		if _, err := ctx.Cache.Expire(key, 10*time.Minute); err != nil {
			return fmt.Errorf("expire: %w", err)
		}
		ttl, err := ctx.Cache.TTL(key)
		if err != nil {
			return fmt.Errorf("ttl: %w", err)
		}
		fmt.Printf("ttl after Expire(10m): %s\n", ttl.Round(time.Second))

		// Counter.
		counter := prefix + "visits"
		for range 3 {
			result, err := ctx.Cache.Increment(counter, 1)
			if err != nil {
				return fmt.Errorf("increment: %w", err)
			}
			fmt.Printf("increment %s: %d\n", counter, result.Value)
		}

		// Batch writes and reads.
		writes, err := ctx.Cache.PutMany([]client.CachePut{
			{Key: prefix + "a", Value: []byte("1"), TTL: time.Minute},
			{Key: prefix + "b", Value: []byte("2"), TTL: time.Minute},
		})
		if err != nil {
			return fmt.Errorf("put many: %w", err)
		}
		fmt.Printf("put many: %d writes\n", len(writes))
		items, err := ctx.Cache.GetMany([]string{prefix + "a", prefix + "b", prefix + "missing"})
		if err != nil {
			return fmt.Errorf("get many: %w", err)
		}
		for _, item := range items {
			if item.Err != nil {
				fmt.Printf("  %s: %v\n", item.Key, item.Err)
				continue
			}
			fmt.Printf("  %s: %q\n", item.Key, item.Entry.Value)
		}

		// List this run's keys.
		page, err := ctx.Cache.List(client.ListOptions{Prefix: prefix, Limit: 20})
		if err != nil {
			return fmt.Errorf("list: %w", err)
		}
		fmt.Printf("list %s*: %d keys\n", prefix, len(page.Items))
		for _, k := range page.Items {
			fmt.Printf("  %s\n", k.Key)
		}

		// Delete, then Get fails with ErrNotFound.
		if _, err := ctx.Cache.Delete(key); err != nil {
			return fmt.Errorf("delete: %w", err)
		}
		if _, err := ctx.Cache.Get(key); errors.Is(err, client.ErrNotFound) {
			fmt.Printf("get after delete: not found\n")
		} else {
			return fmt.Errorf("get after delete: %v", err)
		}

		// Another Cachebase, created on first write.
		other := ctx.Cache.Base("example")
		if _, err := other.Put("shared", []byte("in another base"), client.TTL(time.Minute)); err != nil {
			return fmt.Errorf("put in base example: %w", err)
		}
		info, err := other.Info()
		if err != nil {
			return fmt.Errorf("info: %w", err)
		}
		fmt.Printf("base %s: id=%s version=%s\n", info.Name, info.ID, info.Version)
		return nil
	}})
}

func main() {
	if err := dubi.Launch(); err != nil {
		log.Fatal(err)
	}
	defer dubi.End()

	if _, res := dubi.Invoke("example.cache"); res != nil && res.Fail() {
		log.Printf("example.cache: %v", res)
	}
}
