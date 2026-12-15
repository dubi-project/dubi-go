package web

import (
	"context"
	"net"
	"testing"
)

// A process whose startup fails after Open closes without having started.
func TestCloseBeforeStartReleasesThePort(t *testing.T) {
	server := newServerState(Config{Host: "127.0.0.1", Port: freePort(t)}, nil)
	if err := server.open(); err != nil {
		t.Fatal(err)
	}
	address := server.listener.Addr().String()
	if err := server.close(context.Background()); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", address)
	if err != nil {
		t.Fatalf("port still in use: %v", err)
	}
	listener.Close()
}

func TestTrustedProxyAddresses(t *testing.T) {
	proxies := compileTrustedProxies([]string{" 10.0.0.1 ", "192.0.2.0/24", "::1", "not an address"})
	for address, want := range map[string]bool{
		"10.0.0.1": true, "::ffff:10.0.0.1": true, "10.0.0.2": false, "192.0.2.77": true,
		"::1": true, "::2": false, "": false, "host": false,
	} {
		if got := proxies.trusts(address); got != want {
			t.Errorf("trusts(%q) = %v, want %v", address, got, want)
		}
	}
	if !compileTrustedProxies([]string{"*"}).trusts("203.0.113.1") {
		t.Error(`"*" does not trust every peer`)
	}
}
