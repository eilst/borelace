// Package client forwards one HTTP endpoint from a relay session to a chosen destination.
package client

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"time"

	"github.com/coder/websocket"
	"github.com/eilst/borelace/internal/tunnel"
	"github.com/hashicorp/yamux"
)

// ErrGone means the relay has no route for this lease or rejects its credential.
var ErrGone = errors.New("the relay no longer holds this lease")

type Client struct {
	// Target is the host:port that receives forwarded requests.
	Target string
	Path   string
	Token  string
	Host   string
	// ForwardPort connects through a local Kubernetes port-forward.
	ForwardPort int
}

func (a Client) handler() http.Handler {
	dst := &url.URL{Scheme: "http", Host: a.Target}
	tr := &http.Transport{DisableCompression: true, MaxResponseHeaderBytes: tunnel.MaxHeaders, DisableKeepAlives: true}
	proxy := httputil.ReverseProxy{
		Transport: tr,
		Rewrite: func(p *httputil.ProxyRequest) {
			tunnel.Clean(p.Out.Header)
			p.Out.URL.Scheme = dst.Scheme
			p.Out.URL.Host = dst.Host
			p.Out.Host = dst.Host
		},
		ErrorLog: log.New(io.Discard, "", 0),
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !tunnel.Allowed(r, a.Path) {
			http.NotFound(w, r)
			return
		}
		if r.ContentLength < 0 || r.ContentLength > tunnel.MaxBody {
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), tunnel.Timeout)
		defer cancel()
		proxy.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (a Client) Serve(ctx context.Context, ready func()) error {
	address := "wss://" + a.Host + tunnel.ConnectPath
	if a.ForwardPort != 0 {
		address = fmt.Sprintf("ws://127.0.0.1:%d%s", a.ForwardPort, tunnel.ConnectPath)
	}
	opts := websocket.DialOptions{
		Host: a.Host, HTTPHeader: http.Header{tunnel.AccessHeader: {a.Token}},
		HTTPClient: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}
	dial, cancel := context.WithTimeout(ctx, 10*time.Second)
	conn, res, err := websocket.Dial(dial, address, &opts)
	cancel()
	if err != nil && res != nil && (res.StatusCode == http.StatusNotFound || res.StatusCode == http.StatusUnauthorized) {
		return fmt.Errorf("relay handshake: %w", ErrGone)
	}
	if err != nil {
		return fmt.Errorf("relay handshake: %w", err)
	}
	defer conn.CloseNow()
	session, err := yamux.Server(websocket.NetConn(ctx, conn, websocket.MessageBinary), tunnel.MuxConfig())
	if err != nil {
		return err
	}
	defer session.Close()
	srv := &http.Server{Handler: a.handler(), MaxHeaderBytes: tunnel.MaxHeaders, ReadTimeout: 15 * time.Second,
		WriteTimeout: tunnel.Timeout, IdleTimeout: 15 * time.Second, ErrorLog: log.New(io.Discard, "", 0)}
	defer srv.Close()
	ready()
	err = srv.Serve(session)
	if ctx.Err() != nil || errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return fmt.Errorf("relay disconnected: %w", err)
}
