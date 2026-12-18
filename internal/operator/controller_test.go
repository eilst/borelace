package operator

import (
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	api "github.com/eilst/borelace/api/v1alpha1"
	"github.com/eilst/borelace/internal/relay"
	"github.com/eilst/borelace/internal/tunnel"
)

type routes map[string]relay.Lease

func (r routes) Put(k string, l relay.Lease) { r[k] = l }
func (r routes) Remove(k string)             { delete(r, k) }

func fixture() *api.Tunnel {
	return &api.Tunnel{ObjectMeta: metav1.ObjectMeta{Name: "demo", Namespace: "one", UID: "uid", CreationTimestamp: metav1.Now()},
		Spec: api.TunnelSpec{Path: "/event", ClientHash: tunnel.Hash("a"), AccessHash: tunnel.Hash("b"), TTLSeconds: 120}}
}
func TestPolicy(t *testing.T) {
	c := Controller{MaxTTL: time.Hour}
	for _, tc := range []struct {
		edit   func(*api.TunnelSpec)
		reason string
	}{
		{func(s *api.TunnelSpec) { s.Public = true; s.AccessHash = "" }, "PublicDisabled"},
		{func(s *api.TunnelSpec) { s.AccessHash = s.ClientHash }, "InvalidAccess"},
		{func(s *api.TunnelSpec) { s.AccessHash = "" }, "InvalidAccess"},
		{func(s *api.TunnelSpec) { s.TTLSeconds = 3601 }, "TTLExceeded"},
		{func(s *api.TunnelSpec) { s.Path = "//" }, "InvalidRequest"},
	} {
		item := fixture()
		tc.edit(&item.Spec)
		if got := c.reject(item); got != tc.reason {
			t.Errorf("got %q, want %s", got, tc.reason)
		}
	}
}
func TestReconcile(t *testing.T) {
	for _, mode := range []string{"live", "expired", "rejected", "revoked"} {
		t.Run(mode, func(t *testing.T) {
			s := runtime.NewScheme()
			api.AddToScheme(s)
			item := fixture()
			if mode == "expired" {
				item.CreationTimestamp = metav1.NewTime(time.Now().Add(-time.Hour))
			}
			if mode == "rejected" {
				item.Spec.TTLSeconds = 5000
			}
			k := fake.NewClientBuilder().WithScheme(s).WithStatusSubresource(item).WithObjects(item).Build()
			r := routes{"demo": {}}
			c := Controller{Client: k, Routes: r, Domain: "tunnels.example.com", MaxTTL: time.Hour}
			key := client.ObjectKeyFromObject(item)
			ctx := t.Context()
			if mode == "revoked" {
				if err := k.Delete(ctx, item); err != nil {
					t.Fatal(err)
				}
			}
			for range 2 {
				if _, err := c.Reconcile(ctx, ctrl.Request{NamespacedName: key}); err != nil {
					t.Fatal(err)
				}
			}
			err := k.Get(ctx, key, item)
			if mode == "live" {
				if err != nil || item.Status.Phase != "Ready" || item.Status.URL != "https://"+r["demo"].Host+"/event" {
					t.Fatalf("unexpected status %+v %v", item.Status, err)
				}
				return
			}
			if len(r) > 0 {
				t.Fatal("route retained")
			}
			if mode == "rejected" {
				if err != nil || item.Status.Reason != "TTLExceeded" {
					t.Fatal("missing rejection")
				}
			} else if !apierrors.IsNotFound(err) {
				t.Fatal("expired object retained")
			}
		})
	}
}
