package main

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/eilst/borelace/internal/tunnel"
)

const maxAgentTunnels = 8

var protocolVersions = []string{"2025-11-25", "2025-06-18", "2025-03-26", "2024-11-05"}

// The person starting the server fixes every limit. Tool arguments can only narrow them.
const toolList = `{"tools":[
{"name":"open_tunnel","description":"Open a temporary HTTPS URL that forwards one exact path to an allowed destination. Callers must send the contents of token_file in the X-Borelace-Token header unless the tunnel is public. Close the tunnel when the test is finished.","inputSchema":{"type":"object","properties":{
"target":{"type":"string","description":"Allowed destination as HOST:PORT. Optional when only one is allowed."},
"path":{"type":"string","description":"Exact HTTP path to expose. Defaults to /."},
"ttl_seconds":{"type":"integer","description":"Lifetime in seconds, from 30 up to the server maximum. Defaults to 600."},
"name":{"type":"string","description":"Short lowercase DNS label used as the hostname prefix."},
"public":{"type":"boolean","description":"Accept callers without a token. Refused unless the server was started with --allow-public."}}}},
{"name":"list_tunnels","description":"List the tunnels this server has open and the destinations it may expose.","inputSchema":{"type":"object","properties":{}}},
{"name":"close_tunnel","description":"Close a tunnel and delete its lease and token file.","inputSchema":{"type":"object","properties":{"id":{"type":"string"}},"required":["id"]}}]}`

type running struct {
	ID        string    `json:"id"`
	URL       string    `json:"url"`
	Target    string    `json:"target"`
	Path      string    `json:"path"`
	ExpiresAt time.Time `json:"expires_at"`
	Public    bool      `json:"public"`
	TokenFile string    `json:"token_file,omitempty"`
	stop      func()
	done      <-chan struct{}
}

type mcpServer struct {
	base        options
	targets     []string
	maxTTL      time.Duration
	allowPublic bool
	start       func(context.Context, options) (*running, error)
	mu          sync.Mutex
	tunnels     map[string]*running
}

func mcp(ctx context.Context, args []string, in io.Reader, out io.Writer) error {
	fs := flag.NewFlagSet("borelace mcp", flag.ContinueOnError)
	s := &mcpServer{start: startTunnel, tunnels: map[string]*running{}}
	fs.StringVar(&s.base.namespace, "namespace", "borelace", "operator namespace")
	fs.StringVar(&s.base.context, "context", "", "kubeconfig context")
	fs.IntVar(&s.base.relayPort, "relay-port", 0, "use a trusted local kubectl port-forward instead of public DNS")
	fs.DurationVar(&s.maxTTL, "max-ttl", time.Hour, "longest lifetime an agent may request (30s to 24h)")
	fs.BoolVar(&s.allowPublic, "allow-public", false, "let the agent request tunnels without a caller token")
	if err := fs.Parse(args); err != nil {
		return err
	}
	for _, arg := range fs.Args() {
		target, ok := tunnel.Target(arg)
		if !ok {
			return fmt.Errorf("invalid destination %q", arg)
		}
		s.targets = append(s.targets, target)
	}
	if len(s.targets) == 0 || s.maxTTL < 30*time.Second || s.maxTTL > 24*time.Hour || !tunnel.ValidName(s.base.namespace) {
		return errors.New("supply flags followed by each PORT or HOST:PORT the agent may expose")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer s.closeAll()
	defer cancel()
	finished := make(chan error, 1)
	go func() { finished <- s.serve(ctx, in, out) }()
	select {
	case err := <-finished:
		return err
	case <-ctx.Done():
		return nil
	}
}

// serve answers newline-delimited JSON-RPC requests until the input ends.
func (s *mcpServer) serve(ctx context.Context, in io.Reader, out io.Writer) error {
	lines := bufio.NewScanner(in)
	lines.Buffer(make([]byte, 64<<10), 1<<20)
	enc := json.NewEncoder(out)
	for lines.Scan() {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		reply := map[string]any{"jsonrpc": "2.0"}
		if err := json.Unmarshal(lines.Bytes(), &req); err != nil {
			reply["id"], reply["error"] = nil, map[string]any{"code": -32700, "message": "parse error"}
		} else if len(req.ID) == 0 || req.Method == "" {
			continue // Notifications and stray responses need no answer.
		} else if result, ok := s.handle(ctx, req.Method, req.Params); ok {
			reply["id"], reply["result"] = req.ID, result
		} else {
			reply["id"], reply["error"] = req.ID, map[string]any{"code": -32601, "message": "method not found"}
		}
		if err := enc.Encode(reply); err != nil {
			return err
		}
	}
	return lines.Err()
}

func (s *mcpServer) handle(ctx context.Context, method string, params json.RawMessage) (any, bool) {
	switch method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(params, &p)
		if !slices.Contains(protocolVersions, p.ProtocolVersion) {
			p.ProtocolVersion = protocolVersions[0]
		}
		return map[string]any{"protocolVersion": p.ProtocolVersion, "capabilities": map[string]any{"tools": map[string]any{}},
			"serverInfo": map[string]any{"name": "borelace", "version": version}}, true
	case "ping":
		return map[string]any{}, true
	case "tools/list":
		return json.RawMessage(toolList), true
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		_ = json.Unmarshal(params, &p)
		result, err := s.call(ctx, p.Name, p.Arguments)
		text, _ := json.Marshal(result)
		if err != nil {
			text = []byte(err.Error())
		}
		return map[string]any{"content": []any{map[string]any{"type": "text", "text": string(text)}}, "isError": err != nil}, true
	}
	return nil, false
}

func (s *mcpServer) call(ctx context.Context, name string, arguments json.RawMessage) (any, error) {
	var a struct {
		ID, Target, Path, Name string
		TTLSeconds             int64 `json:"ttl_seconds"`
		Public                 bool
	}
	if len(arguments) > 0 {
		if err := json.Unmarshal(arguments, &a); err != nil {
			return nil, errors.New("invalid arguments")
		}
	}
	switch name {
	case "open_tunnel":
		limit := int64(s.maxTTL / time.Second)
		if a.TTLSeconds == 0 {
			a.TTLSeconds = min(600, limit)
		}
		if a.TTLSeconds < 0 || a.TTLSeconds > limit {
			return nil, fmt.Errorf("ttl_seconds must not exceed %d", limit)
		}
		if a.Public && !s.allowPublic {
			return nil, errors.New("public tunnels are not permitted by this server")
		}
		if a.Target == "" && len(s.targets) == 1 {
			a.Target = s.targets[0]
		}
		target, ok := tunnel.Target(a.Target)
		if !ok || !slices.Contains(s.targets, target) {
			return nil, fmt.Errorf("target must be one of %v", s.targets)
		}
		o := s.base
		o.name, o.path, o.target = cmp.Or(a.Name, "agent"), cmp.Or(a.Path, "/"), target
		o.public, o.ttl = a.Public, time.Duration(a.TTLSeconds)*time.Second
		if err := o.validate(); err != nil {
			return nil, err
		}
		s.mu.Lock()
		full := len(s.tunnels) >= maxAgentTunnels
		s.mu.Unlock()
		if full {
			return nil, fmt.Errorf("this server holds at most %d tunnels. Close one first", maxAgentTunnels)
		}
		r, err := s.start(ctx, o)
		if err != nil {
			return nil, err
		}
		s.mu.Lock()
		s.tunnels[r.ID] = r
		s.mu.Unlock()
		go func() {
			<-r.done
			s.mu.Lock()
			delete(s.tunnels, r.ID)
			s.mu.Unlock()
		}()
		return r, nil
	case "list_tunnels":
		s.mu.Lock()
		open := make([]*running, 0, len(s.tunnels))
		for _, r := range s.tunnels {
			open = append(open, r)
		}
		s.mu.Unlock()
		sort.Slice(open, func(i, j int) bool { return open[i].ID < open[j].ID })
		return map[string]any{"tunnels": open, "allowed_targets": s.targets, "max_ttl_seconds": int64(s.maxTTL / time.Second), "public_allowed": s.allowPublic}, nil
	case "close_tunnel":
		s.mu.Lock()
		r := s.tunnels[a.ID]
		s.mu.Unlock()
		if r == nil {
			return nil, errors.New("no open tunnel has that id")
		}
		r.stop()
		return map[string]any{"closed": a.ID}, nil
	}
	return nil, errors.New("unknown tool")
}

func (s *mcpServer) closeAll() {
	s.mu.Lock()
	open := make([]*running, 0, len(s.tunnels))
	for _, r := range s.tunnels {
		open = append(open, r)
	}
	s.mu.Unlock()
	for _, r := range open {
		r.stop()
	}
}

// startTunnel opens a lease and returns once the relay accepts the client, so the URL is usable.
func startTunnel(ctx context.Context, o options) (*running, error) {
	l, err := open(ctx, o, func(string) {})
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	done, ready := make(chan struct{}), make(chan struct{})
	var once sync.Once
	go func() {
		defer close(done)
		defer l.close()
		_ = l.serve(ctx, func() { once.Do(func() { close(ready) }) })
	}()
	stop := func() { cancel(); <-done }
	select {
	case <-ready:
	case <-done:
		return nil, errors.New("the lease ended before the relay accepted a connection")
	case <-time.After(20 * time.Second):
		stop()
		return nil, errors.New("the relay did not accept a connection. Check DNS, TLS and --relay-port")
	}
	return &running{ID: l.created.Name, URL: l.url.String(), Target: o.target, Path: o.path, ExpiresAt: l.expires().UTC(),
		Public: o.public, TokenFile: l.tokenFile, stop: stop, done: done}, nil
}
