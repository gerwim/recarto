// Package unixhttptest serves a test HTTP handler on a unix-domain socket.
//
// Some sandboxes refuse loopback TCP connections (a freshly bound 127.0.0.1
// port is unreachable even from the same process), so httptest.NewServer
// cannot be used there. A unix socket runs the same net/http server and
// client code without that restriction.
package unixhttptest

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"path/filepath"
	"sync/atomic"
	"testing"
)

var nextHost atomic.Int64

// Serve starts handler on a unix socket and returns a base URL for it.
// Clients that use http.DefaultTransport reach it, which covers the HTTP
// clients production code builds from RECARTO_SYNC_URL. Requests to other
// hosts pass through unchanged. The test must not call t.Parallel: Serve
// swaps http.DefaultTransport until the test ends.
func Serve(t testing.TB, handler http.Handler) string {
	t.Helper()
	sockPath := filepath.Join(t.TempDir(), "http.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: handler}
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve(ln) }()

	host := fmt.Sprintf("unix-%d", nextHost.Add(1))
	unixRT := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", sockPath)
		},
	}
	prev := http.DefaultTransport
	http.DefaultTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host == host {
			return unixRT.RoundTrip(req)
		}
		return prev.RoundTrip(req)
	})
	t.Cleanup(func() {
		http.DefaultTransport = prev
		unixRT.CloseIdleConnections()
		if err := srv.Close(); err != nil {
			t.Error(err)
		}
		// Close makes Serve return ErrServerClosed; anything else is a real failure.
		if err := <-serveErr; !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("unix socket server: %v", err)
		}
	})
	return "http://" + host
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }
