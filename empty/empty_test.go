package empty

import (
	"context"
	"testing"

	dubi "github.com/dubi-project/dubi-go"
)

func TestEmptyCanBeRegisteredAndLoaded(t *testing.T) {
	dubi.Reset()
	dubi.Register("filter", Filter{})
	dubi.Register("handler", Handler{})

	ctx, cancel := context.WithCancel(context.Background())
	if err := dubi.Setup(ctx); err != nil {
		t.Fatal(err)
	}
	if err := dubi.Open(ctx); err != nil {
		t.Fatal(err)
	}
	if err := dubi.Start(ctx); err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := dubi.End(); err != nil {
		t.Fatal(err)
	}
	filters, handlers := Counts()
	if filters == 0 || handlers == 0 {
		t.Fatalf("components were not delivered to the mounted module: filters=%d handlers=%d", filters, handlers)
	}
}
