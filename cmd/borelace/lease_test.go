package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	api "github.com/eilst/borelace/api/v1alpha1"
	"github.com/eilst/borelace/internal/relay"
	"github.com/eilst/borelace/internal/tunnel"
)

// A stand-in for the Kubernetes API and controller: it stores one Tunnel and registers its route.
func fakeCluster(t *testing.T, router *relay.Relay) (deleted func() bool) {
	var mu sync.Mutex
	var stored *api.Tunnel
	gone := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		const base = "/apis/borelace.io/v1alpha1/namespaces/borelace/tunnels"
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "POST" && r.URL.Path == base:
			var created api.Tunnel
			if err := json.NewDecoder(r.Body).Decode(&created); err != nil {
				t.Error(err)
			}
			created.APIVersion, created.Kind = "borelace.io/v1alpha1", "Tunnel"
			created.Name, created.Namespace, created.UID = created.GenerateName+"x7k2p", "borelace", "3f6c1d1e-uid"
			created.CreationTimestamp.Time = time.Now()
			host := created.Name + "-" + tunnel.Hash(string(created.UID))[:16] + ".tunnels.example.com"
			created.Status = api.TunnelStatus{Phase: "Ready", URL: "https://" + host + created.Spec.Path}
			router.Put(created.Name, relay.Lease{Host: host, Path: created.Spec.Path, ClientHash: created.Spec.ClientHash,
				AccessHash: created.Spec.AccessHash, Expires: time.Now().Add(time.Duration(created.Spec.TTLSeconds) * time.Second)})
			stored = &created
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(stored)
		case stored != nil && !gone && r.Method == "GET" && r.URL.Path == base+"/"+stored.Name:
			_ = json.NewEncoder(w).Encode(stored)
		case stored != nil && !gone && r.Method == "DELETE" && r.URL.Path == base+"/"+stored.Name:
			body, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(body), string(stored.UID)) {
				t.Error("delete lacks the UID precondition")
			}
			router.Remove(stored.Name)
			gone = true
			fmt.Fprint(w, `{"kind":"Status","apiVersion":"v1","status":"Success"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"NotFound","code":404}`)
		}
	}))
	t.Cleanup(server.Close)
	config := filepath.Join(t.TempDir(), "kubeconfig")
	content := "apiVersion: v1\nkind: Config\ncurrent-context: test\nclusters:\n- name: test\n  cluster:\n    server: " + server.URL +
		"\ncontexts:\n- name: test\n  context:\n    cluster: test\n    user: test\nusers:\n- name: test\n  user:\n    token: synthetic\n"
	if err := os.WriteFile(config, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUBECONFIG", config)
	return func() bool { mu.Lock(); defer mu.Unlock(); return gone }
}

func TestAgentTunnelLifecycle(t *testing.T) {
	router := relay.New()
	defer router.Close()
	edge := httptest.NewServer(router)
	defer edge.Close()
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.Copy(w, r.Body) }))
	defer local.Close()
	deleted := fakeCluster(t, router)

	_, port, _ := net.SplitHostPort(local.Listener.Addr().String())
	s := &mcpServer{base: options{namespace: "borelace", relayPort: edge.Listener.Addr().(*net.TCPAddr).Port},
		targets: []string{"localhost:" + port}, maxTTL: time.Minute, start: startTunnel, tunnels: map[string]*running{}}
	defer s.closeAll()
	result, err := s.call(t.Context(), "open_tunnel", json.RawMessage(`{"path":"/event","ttl_seconds":45}`))
	if err != nil {
		t.Fatal(err)
	}
	r := result.(*running)
	if r.ID != "agent-x7k2p" || !strings.HasPrefix(r.URL, "https://agent-x7k2p-") || !strings.HasSuffix(r.URL, ".tunnels.example.com/event") ||
		time.Until(r.ExpiresAt) > 45*time.Second || time.Until(r.ExpiresAt) < 30*time.Second {
		t.Fatalf("unexpected tunnel %+v", r)
	}
	token, err := os.ReadFile(r.TokenFile)
	if err != nil {
		t.Fatal(err)
	}
	send := func(key string) (int, string) {
		req, _ := http.NewRequestWithContext(t.Context(), "POST", edge.URL+"/event", strings.NewReader("hello"))
		req.Host = strings.TrimSuffix(strings.TrimPrefix(r.URL, "https://"), "/event")
		req.Header.Set(tunnel.AccessHeader, key)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		body, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(body)
	}
	if code, _ := send("wrong"); code != 401 {
		t.Fatalf("wrong token returned %d", code)
	}
	if code, body := send(strings.TrimSpace(string(token))); code != 200 || body != "hello" {
		t.Fatalf("delivery returned %d %q", code, body)
	}
	if _, err := s.call(t.Context(), "close_tunnel", json.RawMessage(`{"id":"agent-x7k2p"}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(r.TokenFile); !os.IsNotExist(err) || !deleted() {
		t.Fatal("closing left the token file or the lease behind")
	}
	if code, _ := send(strings.TrimSpace(string(token))); code != 404 {
		t.Fatalf("closed tunnel returned %d", code)
	}
}
