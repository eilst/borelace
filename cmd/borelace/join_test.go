package main

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	kube "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	api "github.com/eilst/borelace/api/v1alpha1"
	"github.com/eilst/borelace/internal/operator"
	"github.com/eilst/borelace/internal/relay"
	"github.com/eilst/borelace/internal/tunnel"
)

// A client with a join token and no kubeconfig opens, uses and releases a lease.
func TestJoinLifecycle(t *testing.T) {
	t.Setenv("KUBECONFIG", filepath.Join(t.TempDir(), "absent"))
	scheme := runtime.NewScheme()
	api.AddToScheme(scheme)
	cluster := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&api.Tunnel{}).WithInterceptorFuncs(interceptor.Funcs{
		Create: func(ctx context.Context, c kube.WithWatch, obj kube.Object, opts ...kube.CreateOption) error {
			obj.SetUID(types.UID("uid-" + tunnel.Token()[:12]))
			obj.SetCreationTimestamp(metav1.Now())
			return c.Create(ctx, obj, opts...)
		}}).Build()
	router := relay.New()
	defer router.Close()
	controller := &operator.Controller{Client: cluster, Routes: router, Domain: "tunnels.example.com", MaxTTL: time.Hour}
	router.Release = func(name string) { _ = controller.Release(context.Background(), "borelace", name) }
	joinToken := tunnel.Token()
	digests := t.TempDir()
	if err := os.WriteFile(filepath.Join(digests, "ci"), []byte(tunnel.Hash(joinToken)), 0600); err != nil {
		t.Fatal(err)
	}
	edge := httptest.NewServer(operator.NewJoin(controller, cluster, "borelace", digests, 4).Route(router))
	defer edge.Close()
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.Copy(w, r.Body) }))
	defer local.Close()

	o := options{namespace: "borelace", name: "ci", path: "/event", target: local.Listener.Addr().String(), ttl: time.Minute,
		relayPort: edge.Listener.Addr().(*net.TCPAddr).Port, relay: "tunnels.example.com", joinToken: joinToken}
	wrong := o
	wrong.joinToken = tunnel.Token()
	if _, err := startTunnel(t.Context(), wrong); err == nil || !strings.Contains(err.Error(), "InvalidJoinToken") {
		t.Fatalf("a wrong join token returned %v", err)
	}
	r, err := startTunnel(t.Context(), o)
	if err != nil {
		t.Fatal(err)
	}
	var held api.TunnelList
	if err := cluster.List(t.Context(), &held); err != nil || len(held.Items) != 1 || held.Items[0].Name != r.ID || time.Until(r.ExpiresAt) < 30*time.Second {
		t.Fatalf("cluster holds %d leases for %+v: %v", len(held.Items), r, err)
	}
	token, _ := os.ReadFile(r.TokenFile)
	send := func(method, path, key string) (int, string) {
		req, _ := http.NewRequestWithContext(t.Context(), method, edge.URL+path, strings.NewReader("hello"))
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
	if code, body := send("POST", "/event", strings.TrimSpace(string(token))); code != 200 || body != "hello" {
		t.Fatalf("delivery returned %d %q", code, body)
	}
	// The caller token admits requests. It must not be able to release the lease.
	if code, _ := send("DELETE", tunnel.ConnectPath, strings.TrimSpace(string(token))); code != 401 {
		t.Fatalf("caller token release returned %d", code)
	}
	r.stop()
	if err := cluster.List(t.Context(), &held); err != nil || len(held.Items) != 0 {
		t.Fatalf("stopping left %d leases: %v", len(held.Items), err)
	}
	if _, err := os.Stat(r.TokenFile); !os.IsNotExist(err) {
		t.Fatal("stopping left the token file behind")
	}
	if code, _ := send("POST", "/event", strings.TrimSpace(string(token))); code != 404 {
		t.Fatalf("released tunnel returned %d", code)
	}
}

func TestJoinSettings(t *testing.T) {
	for _, tc := range []struct {
		relay, token string
		ok           bool
	}{{"", "", true}, {"tunnels.example.com", tunnel.Token(), true}, {"tunnels.example.com", "", false}, {"", tunnel.Token(), false},
		{"tunnels.example.com", "short", false}, {"https://tunnels.example.com", tunnel.Token(), false}} {
		t.Setenv("BORELACE_JOIN_TOKEN", tc.token)
		o := options{relay: tc.relay}
		if err := o.join(); (err == nil) != tc.ok {
			t.Errorf("relay %q with a %d character token returned %v", tc.relay, len(tc.token), err)
		}
	}
	file := filepath.Join(t.TempDir(), "join")
	fromFile := tunnel.Token()
	if err := os.WriteFile(file, []byte(fromFile+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	o := options{relay: "tunnels.example.com", joinTokenFile: file}
	if err := o.join(); err != nil || o.joinToken != fromFile {
		t.Fatal("the token file was not preferred")
	}
}
