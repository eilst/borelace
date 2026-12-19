package operator

import (
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"golang.org/x/time/rate"

	api "github.com/eilst/borelace/api/v1alpha1"
	"github.com/eilst/borelace/internal/tunnel"
)

// JoinTokenLabel records which join token created a Tunnel.
const JoinTokenLabel = "borelace.io/join-token"

// Join creates leases for clients that hold a join token instead of Kubernetes credentials.
type Join struct {
	Controller *Controller
	Namespace  string
	// Tokens is a directory. Each file name is a token name and its content the token's SHA-256 digest.
	Tokens    string
	MaxLeases int
	// Leases counts a token's leases. It must read the API server, because a cache lags behind creation.
	Leases  client.Reader
	mu      sync.Mutex
	limiter *rate.Limiter
}

func NewJoin(c *Controller, leases client.Reader, namespace, tokens string, maxLeases int) *Join {
	return &Join{Controller: c, Leases: leases, Namespace: namespace, Tokens: tokens, MaxLeases: maxLeases, limiter: rate.NewLimiter(5, 20)}
}

// Route sends the reserved join hostname to j and every other request to next.
func (j *Join) Route(next http.Handler) http.Handler {
	joinHost := tunnel.JoinLabel + "." + j.Controller.Domain
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := strings.ToLower(r.Host)
		if n, _, err := net.SplitHostPort(host); err == nil {
			host = n
		}
		if host == joinHost {
			j.ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// tokenName returns the name of the stored digest that matches a presented token.
func (j *Join) tokenName(presented string) string {
	if len(presented) < 32 {
		return ""
	}
	entries, _ := os.ReadDir(j.Tokens)
	found := ""
	for _, e := range entries {
		// Kubernetes projects Secret keys beside hidden bookkeeping entries.
		if !tunnel.ValidName(e.Name()) {
			continue
		}
		data, err := os.ReadFile(filepath.Join(j.Tokens, e.Name()))
		if digest := strings.TrimSpace(string(data)); err == nil && tunnel.ValidHash(digest) && tunnel.Matches(presented, digest) {
			found = e.Name()
		}
	}
	return found
}

func refuse(w http.ResponseWriter, code int, reason string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(tunnel.LeaseReply{Reason: reason})
}

func (j *Join) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != "POST" || r.URL.Path != tunnel.JoinPath || r.Header.Get("Origin") != "" {
		http.NotFound(w, r)
		return
	}
	presented, bearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	token := j.tokenName(presented)
	if !bearer || token == "" {
		refuse(w, http.StatusUnauthorized, "InvalidJoinToken")
		return
	}
	// Token holders share the budget for Kubernetes writes. Anonymous callers cannot spend it.
	if !j.limiter.Allow() {
		refuse(w, http.StatusTooManyRequests, "Busy")
		return
	}
	var req tunnel.LeaseRequest
	body := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10))
	body.DisallowUnknownFields()
	if err := body.Decode(&req); err != nil || !tunnel.ValidName(req.Name) || len(req.Name) > 34 {
		refuse(w, http.StatusBadRequest, "InvalidRequest")
		return
	}
	t := api.Tunnel{ObjectMeta: metav1.ObjectMeta{Name: req.Name, Namespace: j.Namespace, Labels: map[string]string{JoinTokenLabel: token}},
		Spec: api.TunnelSpec{TTLSeconds: req.TTLSeconds, ClientHash: req.ClientHash, AccessHash: req.AccessHash, Public: req.Public, Path: req.Path}}
	if reason := j.Controller.reject(&t); reason != "" {
		refuse(w, http.StatusUnprocessableEntity, reason)
		return
	}
	// One request at a time keeps the count and the creation consistent.
	j.mu.Lock()
	defer j.mu.Unlock()
	var held api.TunnelList
	if err := j.Leases.List(r.Context(), &held, client.InNamespace(j.Namespace), client.MatchingLabels{JoinTokenLabel: token}); err != nil {
		refuse(w, http.StatusServiceUnavailable, "Unavailable")
		return
	}
	if len(held.Items) >= j.MaxLeases {
		refuse(w, http.StatusTooManyRequests, "LeaseQuota")
		return
	}
	t.Name, t.GenerateName = "", req.Name+"-"
	if err := j.Controller.Client.Create(r.Context(), &t); err != nil {
		refuse(w, http.StatusServiceUnavailable, "Unavailable")
		return
	}
	// Register the route now so the URL works as soon as the client reads the reply.
	if _, err := j.Controller.apply(r.Context(), &t); err != nil && !apierrors.IsConflict(err) || t.Status.Phase != "Ready" {
		_ = j.Controller.Release(r.Context(), j.Namespace, t.Name)
		refuse(w, http.StatusServiceUnavailable, "Unavailable")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(tunnel.LeaseReply{Name: t.Name, UID: string(t.UID), URL: t.Status.URL, ExpiresAt: t.Status.ExpiresAt.Time})
}
