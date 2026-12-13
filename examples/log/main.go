// Log example: writes records through ctx.Log inside a Method and reads them
// back from the Logbase.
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
//	DUBI_TOKEN=<tenant token> go run ./examples/log
package main

import (
	"fmt"
	"log"
	"time"

	dubi "github.com/dubi-project/dubi-go"
	. "github.com/dubi-project/dubi-go/base"
	"github.com/dubi-project/dubi-go/client"
)

func init() {
	dubi.Register("example.log", dubi.Method{Action: func(ctx *dubi.Context) error {
		run := ctx.Id()

		// Level methods return at once: records print to the console and go
		// to the Project's Logbase in the background. Each carries the
		// request_id of this call.
		ctx.Log.Info("order paid", "order", "A-1001", "amount", 99)
		ctx.Log.Warn("payment slow", Map{"order": "A-1001", "ms": 1800})
		ctx.Log.Error("payment failed", "order", "A-1002", "err", "card declined")
		ctx.Log.Logger().With("user", "u-7").Info("login")

		// Another Logbase, created on first write.
		ctx.Log.Base("audit").Info("refund", "order", "A-1001", "run", run)

		// Append waits for the node and returns the result.
		result, err := ctx.Log.Append([]any{Map{
			"_msg":       "appended synchronously",
			"_time":      time.Now().UTC().Format(time.RFC3339Nano),
			"level":      "info",
			"request_id": run,
		}})
		if err != nil {
			return fmt.Errorf("append: %w", err)
		}
		fmt.Printf("append: logbase=%s items=%d complete=%v\n", result.LogbaseID, len(result.Items), result.Complete)

		// Read this call's records back. The level-method records arrive
		// asynchronously, so poll for a few seconds.
		query := client.LogQuery{
			Query: "request_id:" + run,
			Start: time.Now().Add(-time.Minute),
			End:   time.Now().Add(time.Minute),
			Limit: 20,
		}
		var page client.LogPage
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(500 * time.Millisecond) {
			if page, err = ctx.Log.Query(query); err != nil {
				return fmt.Errorf("query: %w", err)
			}
			if len(page.Records) >= 5 {
				break
			}
		}
		fmt.Printf("query %q: %d records\n", query.Query, len(page.Records))
		for _, record := range page.Records {
			fmt.Printf("  %s  %-5s %s  %v\n", record.Time, record.Fields["level"], record.Fields["_msg"], record.Fields)
		}

		errors, err := ctx.Log.Query(client.LogQuery{Query: "level:error request_id:" + run, Start: query.Start, End: query.End})
		if err != nil {
			return fmt.Errorf("query errors: %w", err)
		}
		fmt.Printf("errors in this call: %d\n", len(errors.Records))

		names, err := ctx.Log.FieldNames(query)
		if err != nil {
			return fmt.Errorf("field names: %w", err)
		}
		fmt.Printf("field names: %v\n", names.Values)
		return nil
	}})
}

func main() {
	if err := dubi.Launch(); err != nil {
		log.Fatal(err)
	}
	// End flushes the background log writers.
	defer dubi.End()

	if _, res := dubi.Invoke("example.log"); res != nil && res.Fail() {
		log.Printf("example.log: %v", res)
	}
}
