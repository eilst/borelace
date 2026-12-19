package operator

import (
	"context"
	"encoding/json"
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
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	api "github.com/eilst/borelace/api/v1alpha1"
	"github.com/eilst/borelace/internal/tunnel"
)

// testJoin serves the join endpoint over an in-memory cluster with one token named "ci".
func testJoin(t *testing.T, routes Directory, token string, maxLeases int) (*Join, client.Client) {
	s := runtime.NewScheme()
	api.AddToScheme(s)
	// The in-memory cluster leaves identity fields empty, unlike a real API server.
	k := fake.NewClientBuilder().WithScheme(s).WithStatusSubresource(&api.Tunnel{}).WithInterceptorFuncs(interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			obj.SetUID(types.UID("uid-" + tunnel.Token()[:12]))
			obj.SetCreationTimestamp(metav1.Now())
			return c.Create(ctx, obj, opts...)
		}}).Build()
	dir := t.TempDir()
	for name, content := range map[string]string{"ci": tunnel.Hash(token) + "\n", "..data": "ignored", "broken": "not-a-digest"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	c := &Controller{Client: k, Routes: routes, Domain: "tunnels.example.com", MaxTTL: time.Hour}
	return NewJoin(c, k, "one", dir, maxLeases), k
}

func TestJoin(t *testing.T) {
	token := tunnel.Token()
	r := routes{}
	j, k := testJoin(t, r, token, 2)
	handler := j.Route(http.NotFoundHandler())
	valid := `{"name":"hooks","path":"/event","ttlSeconds":120,"clientHash":"` + tunnel.Hash("a") + `","accessHash":"` + tunnel.Hash("b") + `"}`
	post := func(host, path, key, body string) (int, tunnel.LeaseReply) {
		req := httptest.NewRequest("POST", "http://"+host+path, strings.NewReader(body))
		req.Header.Set("Authorization", key)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		var reply tunnel.LeaseReply
		_ = json.Unmarshal(w.Body.Bytes(), &reply)
		return w.Code, reply
	}
	const host = "join.tunnels.example.com"
	for _, tc := range []struct {
		host, path, key, body string
		code                  int
		reason                string
	}{
		{"other.tunnels.example.com", tunnel.JoinPath, "Bearer " + token, valid, 404, ""},
		{host, "/", "Bearer " + token, valid, 404, ""},
		{host, tunnel.JoinPath, "", valid, 401, "InvalidJoinToken"},
		{host, tunnel.JoinPath, token, valid, 401, "InvalidJoinToken"},
		{host, tunnel.JoinPath, "Bearer " + tunnel.Token(), valid, 401, "InvalidJoinToken"},
		{host, tunnel.JoinPath, "Bearer not-a-digest", valid, 401, "InvalidJoinToken"},
		{host, tunnel.JoinPath, "Bearer " + token, `{"name":"Bad"}`, 400, "InvalidRequest"},
		{host, tunnel.JoinPath, "Bearer " + token, strings.Replace(valid, `"name"`, `"namespace":"kube-system","name"`, 1), 400, "InvalidRequest"},
		{host, tunnel.JoinPath, "Bearer " + token, strings.Replace(valid, "120", "7200", 1), 422, "TTLExceeded"},
		{host, tunnel.JoinPath, "Bearer " + token, strings.Replace(valid, `"path"`, `"public":true,"path"`, 1), 422, "PublicDisabled"},
	} {
		if code, reply := post(tc.host, tc.path, tc.key, tc.body); code != tc.code || reply.Reason != tc.reason {
			t.Errorf("%s %s %q returned %d %q", tc.host, tc.path, tc.body, code, reply.Reason)
		}
	}
	if len(r) != 0 {
		t.Fatal("a refused request registered a route")
	}
	code, reply := post(strings.ToUpper(host)+":443", tunnel.JoinPath, "Bearer "+token, valid)
	want := "https://" + reply.Name + "-" + tunnel.Hash(reply.UID)[:16] + ".tunnels.example.com/event"
	if code != 201 || !strings.HasPrefix(reply.Name, "hooks-") || reply.URL != want || time.Until(reply.ExpiresAt) > 2*time.Minute || time.Until(reply.ExpiresAt) < time.Minute {
		t.Fatalf("join returned %d %+v", code, reply)
	}
	var stored api.Tunnel
	if err := k.Get(t.Context(), client.ObjectKey{Namespace: "one", Name: reply.Name}, &stored); err != nil ||
		stored.Labels[JoinTokenLabel] != "ci" || stored.Status.Phase != "Ready" || r[reply.Name].ClientHash != tunnel.Hash("a") {
		t.Fatalf("stored %+v with routes %v: %v", stored, r, err)
	}
	if code, _ = post(host, tunnel.JoinPath, "Bearer "+token, valid); code != 201 {
		t.Fatalf("second lease returned %d", code)
	}
	if code, reply = post(host, tunnel.JoinPath, "Bearer "+token, valid); code != 429 || reply.Reason != "LeaseQuota" {
		t.Fatalf("quota returned %d %q", code, reply.Reason)
	}
	if err := j.Controller.Release(t.Context(), "one", stored.Name); err != nil || len(r) != 1 {
		t.Fatal("release left the route behind")
	}
	if code, _ = post(host, tunnel.JoinPath, "Bearer "+token, valid); code != 201 {
		t.Fatalf("lease after release returned %d", code)
	}
}
