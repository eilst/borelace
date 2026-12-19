// Package relay joins a namespace's live leases to outbound client sessions.
package relay

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/hashicorp/yamux"
	"golang.org/x/time/rate"

	"github.com/eilst/borelace/internal/tunnel"
)

type Lease struct {
	Host, Path, ClientHash, AccessHash string
	Expires                            time.Time
}

type route struct {
	Lease
	name    string
	session *yamux.Session
	limiter *rate.Limiter
	slots   chan struct{}
}

type Relay struct {
	// Release deletes a lease at the request of the client that holds its attachment credential.
	Release func(name string)
	mu      sync.Mutex
	names   map[string]string
	routes  map[string]*route
	slots   chan struct{}
}

func New() *Relay {
	return &Relay{names: map[string]string{}, routes: map[string]*route{}, slots: make(chan struct{}, 16)}
}

func (h *Relay) Put(name string, l Lease) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if old := h.routes[h.names[name]]; old != nil && old.Lease == l {
		return
	}
	h.remove(name)
	h.routes[l.Host] = &route{Lease: l, name: name, limiter: rate.NewLimiter(10, 20), slots: make(chan struct{}, 8)}
	h.names[name] = l.Host
}

func (h *Relay) Remove(name string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.remove(name)
}

func (h *Relay) remove(name string) {
	host := h.names[name]
	if old := h.routes[host]; old != nil && old.session != nil {
		go old.session.Close()
	}
	delete(h.names, name)
	delete(h.routes, host)
}

func (h *Relay) Close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for name := range h.names {
		h.remove(name)
	}
}

func (h *Relay) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	host := strings.ToLower(r.Host)
	if n, _, err := net.SplitHostPort(host); err == nil {
		host = n
	}
	h.mu.Lock()
	target := h.routes[host]
	var session *yamux.Session
	if target != nil {
		session = target.session
	}
	h.mu.Unlock()
	if target == nil || !time.Now().Before(target.Expires) {
		http.NotFound(w, r)
		return
	}
	if r.URL.EscapedPath() == tunnel.ConnectPath {
		h.connect(w, r, target)
		return
	}
	if !tunnel.Allowed(r, target.Path) {
		http.NotFound(w, r)
		return
	}
	if !target.limiter.Allow() {
		w.WriteHeader(http.StatusTooManyRequests)
		return
	}
	if target.AccessHash != "" && !tunnel.Matches(r.Header.Get(tunnel.AccessHeader), target.AccessHash) {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if session == nil || session.IsClosed() {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	select {
	case target.slots <- struct{}{}:
		defer func() { <-target.slots }()
	default:
		w.WriteHeader(http.StatusTooManyRequests)
		return
	}
	select {
	case h.slots <- struct{}{}:
		defer func() { <-h.slots }()
	default:
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	forward(w, r, session, target.Expires)
}

func (h *Relay) connect(w http.ResponseWriter, r *http.Request, target *route) {
	if r.Method != "GET" && r.Method != "DELETE" || r.Header.Get("Origin") != "" || !tunnel.Matches(r.Header.Get(tunnel.AccessHeader), target.ClientHash) {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if r.Method == "DELETE" {
		if h.Release == nil {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		h.Release(target.name)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer conn.CloseNow()
	ctx, cancel := context.WithDeadline(r.Context(), target.Expires)
	defer cancel()
	session, err := yamux.Client(websocket.NetConn(ctx, conn, websocket.MessageBinary), tunnel.MuxConfig())
	if err != nil {
		return
	}
	defer session.Close()
	h.mu.Lock()
	if h.routes[target.Host] != target || target.session != nil && !target.session.IsClosed() {
		h.mu.Unlock()
		return
	}
	target.session = session
	h.mu.Unlock()
	select {
	case <-ctx.Done():
	case <-session.CloseChan():
	}
	h.mu.Lock()
	if target.session == session {
		target.session = nil
	}
	h.mu.Unlock()
}

// One HTTP exchange per stream prevents connection reuse across lease changes.
func forward(w http.ResponseWriter, r *http.Request, session *yamux.Session, expires time.Time) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, tunnel.MaxBody))
	if err != nil {
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		return
	}
	ctx, cancel := context.WithDeadline(r.Context(), minDeadline(expires))
	defer cancel()
	req := r.Clone(ctx)
	tunnel.Clean(req.Header)
	req.Body = http.NoBody
	if len(body) > 0 {
		req.Body = io.NopCloser(bytes.NewReader(body))
	}
	req.ContentLength = int64(len(body))
	req.RequestURI = ""
	req.URL.Scheme = "http"
	req.URL.Host = "localhost"
	req.Host = "localhost"
	req.TransferEncoding = nil
	req.Trailer = nil
	tr := http.Transport{DisableKeepAlives: true, DisableCompression: true, MaxResponseHeaderBytes: tunnel.MaxHeaders,
		DialContext: func(context.Context, string, string) (net.Conn, error) { return session.Open() }}
	res, err := tr.RoundTrip(req)
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, tunnel.MaxResponse+1))
	if err != nil || len(data) > tunnel.MaxResponse || res.StatusCode == 101 {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	tunnel.Clean(res.Header)
	// A local handler cannot set a parent-domain cookie on sibling tunnels.
	for _, k := range []string{"Set-Cookie", "Cache-Control", "Alt-Svc", "Strict-Transport-Security", "Clear-Site-Data", "Service-Worker-Allowed", "X-Accel-Redirect"} {
		res.Header.Del(k)
	}
	for k, vs := range res.Header {
		w.Header()[k] = vs
	}
	w.WriteHeader(res.StatusCode)
	_, _ = w.Write(data)
}

func minDeadline(expiry time.Time) time.Time {
	if d := time.Now().Add(tunnel.Timeout); d.Before(expiry) {
		return d
	}
	return expiry
}
