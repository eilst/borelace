// Package operator translates immutable, namespaced requests into relay leases.
package operator

import (
	"context"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	api "github.com/eilst/borelace/api/v1alpha1"
	"github.com/eilst/borelace/internal/relay"
	"github.com/eilst/borelace/internal/tunnel"
)

type Directory interface {
	Put(string, relay.Lease)
	Remove(string)
}

type Controller struct {
	Client      client.Client
	Routes      Directory
	Domain      string
	MaxTTL      time.Duration
	AllowPublic bool
}

func (c *Controller) reject(t *api.Tunnel) string {
	s := t.Spec
	switch {
	case !tunnel.ValidName(t.Name) || !tunnel.ValidPath(s.Path) || !tunnel.ValidHash(s.ClientHash):
		return "InvalidRequest"
	case s.Public && !c.AllowPublic:
		return "PublicDisabled"
	case s.Public && s.AccessHash != "" || !s.Public && (!tunnel.ValidHash(s.AccessHash) || s.AccessHash == s.ClientHash):
		return "InvalidAccess"
	case s.TTLSeconds < 30 || time.Duration(s.TTLSeconds)*time.Second > c.MaxTTL:
		return "TTLExceeded"
	}
	return ""
}

func (c *Controller) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var t api.Tunnel
	if err := c.Client.Get(ctx, req.NamespacedName, &t); err != nil {
		c.Routes.Remove(req.Name)
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	return c.apply(ctx, &t)
}

// Release deletes a lease by name and drops its route without waiting for the watch.
func (c *Controller) Release(ctx context.Context, namespace, name string) error {
	c.Routes.Remove(name)
	t := api.Tunnel{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name}}
	return client.IgnoreNotFound(c.Client.Delete(ctx, &t))
}

func (c *Controller) apply(ctx context.Context, t *api.Tunnel) (ctrl.Result, error) {
	ttl := min(c.MaxTTL, time.Duration(t.Spec.TTLSeconds)*time.Second)
	expiry := metav1.NewTime(t.CreationTimestamp.Add(ttl))
	left := time.Until(expiry.Time)
	if !t.DeletionTimestamp.IsZero() || left <= 0 {
		c.Routes.Remove(t.Name)
		if !t.DeletionTimestamp.IsZero() {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, client.IgnoreNotFound(c.Client.Delete(ctx, t, client.Preconditions{UID: &t.UID}))
	}
	// A recreated name must not inherit the previous URL or session.
	host := t.Name + "-" + tunnel.Hash(string(t.UID))[:16] + "." + c.Domain
	status := api.TunnelStatus{ExpiresAt: &expiry, Phase: "Ready", URL: "https://" + host + t.Spec.Path}
	if reason := c.reject(t); reason != "" {
		c.Routes.Remove(t.Name)
		status.Phase = "Rejected"
		status.Reason = reason
		status.URL = ""
	} else {
		c.Routes.Put(t.Name, relay.Lease{Host: host, Path: t.Spec.Path, Expires: expiry.Time, ClientHash: t.Spec.ClientHash, AccessHash: t.Spec.AccessHash})
	}
	old := t.Status
	if old.URL != status.URL || old.Phase != status.Phase || old.Reason != status.Reason || !expiry.Equal(old.ExpiresAt) {
		t.Status = status
		if err := c.Client.Status().Update(ctx, t); err != nil {
			return ctrl.Result{}, err
		}
	}
	return ctrl.Result{RequeueAfter: left}, nil
}
