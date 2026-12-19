package relay_test

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/eilst/borelace/internal/client"
	"github.com/eilst/borelace/internal/relay"
	"github.com/eilst/borelace/internal/tunnel"
)

const host = "lease.tunnels.example.com"

func TestRoundTrip(t *testing.T) {
	router := relay.New()
	defer router.Close()
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(tunnel.AccessHeader) != "" || r.Header.Get("X-Forwarded-For") != "" || r.URL.RawQuery != "key=a%2Fb" || r.Header.Get("X-Signature") != "signed" {
			t.Error("invalid upstream headers or query")
		}
		w.Header().Set("Set-Cookie", "session=bad; Domain=example.com")
		w.WriteHeader(202)
		_, _ = io.Copy(w, r.Body)
	}))
	defer local.Close()
	server := httptest.NewServer(router)
	defer server.Close()
	caller, attach := tunnel.Token(), tunnel.Token()
	lease := relay.Lease{Host: host, Path: "/event", ClientHash: tunnel.Hash(attach), AccessHash: tunnel.Hash(caller), Expires: time.Now().Add(time.Minute)}
	router.Put("lease", lease)
	payload := []byte{0, 10, 255, 128}
	check := func(t *testing.T, path, key string, want int, body []byte) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), "POST", server.URL+path, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Host = host
		req.Header.Set(tunnel.AccessHeader, key)
		req.Header.Set("X-Forwarded-For", "spoofed")
		req.Header.Set("X-Signature", "signed")
		res, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		data, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != want || res.Header.Get("Set-Cookie") != "" || want == 202 && !bytes.Equal(data, body) {
			t.Fatalf("status=%d want=%d len=%d err=%v", res.StatusCode, want, len(data), err)
		}
	}
	check(t, "/event", attach, 401, nil)
	check(t, "/other", caller, 404, nil)
	check(t, "/event", caller, 503, nil)
	check(t, tunnel.ConnectPath, caller, 401, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	// Destinations may be named hosts.
	_, port, _ := net.SplitHostPort(local.Listener.Addr().String())
	a := client.Client{Host: host, Path: "/event", Token: attach, ForwardPort: server.Listener.Addr().(*net.TCPAddr).Port, Target: net.JoinHostPort("localhost", port)}
	ready := make(chan struct{})
	done := make(chan error, 1)
	go func() { done <- a.Serve(ctx, func() { close(ready) }) }()
	select {
	case <-ready:
	case err := <-done:
		t.Fatal(err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	router.Put("lease", lease)
	// Handshake success can precede registration by one scheduler tick.
	for range 100 {
		req := httptest.NewRequest("POST", "/event", nil)
		req.Host = host
		req.Header.Set(tunnel.AccessHeader, caller)
		req.Header.Set("X-Signature", "signed")
		req.URL.RawQuery = "key=a%2Fb"
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code == 202 {
			break
		}
		if w.Code != 503 {
			t.Fatalf("connect: %d", w.Code)
		}
		time.Sleep(time.Millisecond)
	}
	check(t, "/event?key=a%2Fb", caller, 202, payload)
	check(t, "/event", caller, 413, make([]byte, tunnel.MaxBody+1))
	t.Run("concurrent", func(t *testing.T) {
		for i := range 5 {
			t.Run("stream", func(t *testing.T) {
				t.Parallel()
				check(t, "/event?key=a%2Fb", caller, 202, bytes.Repeat([]byte{byte(i)}, 96<<10))
			})
		}
	})
	router.Remove("lease")
	check(t, "/event", caller, 404, nil)
	select {
	case <-done:
	case <-time.After(6 * time.Second):
		t.Fatal("agent remained connected")
	}
}

func TestExpired(t *testing.T) {
	r := relay.New()
	r.Put("expired", relay.Lease{Path: "/", Host: host, Expires: time.Now().Add(-time.Second)})
	req := httptest.NewRequest("GET", "/", nil)
	req.Host = host
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != 404 {
		t.Fatalf("expired route returned %d", w.Code)
	}
}
