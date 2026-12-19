package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestAgentLimits(t *testing.T) {
	stopped := 0
	s := &mcpServer{base: options{namespace: "borelace"}, targets: []string{"127.0.0.1:3000", "app:8080"}, maxTTL: 10 * time.Minute, tunnels: map[string]*running{}}
	s.start = func(_ context.Context, o options) (*running, error) {
		done := make(chan struct{})
		return &running{ID: "agent-1", URL: "https://agent-1.tunnels.example.com" + o.path, Target: o.target, Path: o.path, done: done,
			stop: func() { stopped++; close(done) }}, nil
	}
	call := func(name, arguments string) (string, bool) {
		t.Helper()
		request := `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"` + name + `","arguments":` + arguments + `}}` + "\n"
		var out bytes.Buffer
		if err := s.serve(t.Context(), strings.NewReader(request), &out); err != nil {
			t.Fatal(err)
		}
		var reply struct {
			ID     int
			Result struct {
				Content []struct{ Text string }
				IsError bool
			}
		}
		if err := json.Unmarshal(out.Bytes(), &reply); err != nil || reply.ID != 7 || len(reply.Result.Content) != 1 {
			t.Fatalf("invalid reply %s", out.String())
		}
		return reply.Result.Content[0].Text, reply.Result.IsError
	}
	for _, refused := range []string{`{}`, `{"target":"127.0.0.1:22"}`, `{"target":"db:5432"}`, `{"target":"app:8080","public":true}`,
		`{"target":"app:8080","ttl_seconds":601}`, `{"target":"app:8080","ttl_seconds":-1}`, `{"target":"app:8080","ttl_seconds":9223372036854775807}`,
		`{"target":"app:8080","ttl_seconds":29}`, `{"target":"app:8080","path":"/../admin"}`, `{"target":"app:8080","name":"Bad_Name"}`, `[]`} {
		if text, failed := call("open_tunnel", refused); !failed {
			t.Errorf("accepted %s: %s", refused, text)
		}
	}
	if len(s.tunnels) != 0 {
		t.Fatal("a refused request opened a tunnel")
	}
	text, failed := call("open_tunnel", `{"target":"APP:8080","path":"/hooks"}`)
	if failed || !strings.Contains(text, `"url":"https://agent-1.tunnels.example.com/hooks"`) || !strings.Contains(text, `"target":"app:8080"`) {
		t.Fatalf("open failed: %s", text)
	}
	if text, failed = call("list_tunnels", `{}`); failed || !strings.Contains(text, `"id":"agent-1"`) || !strings.Contains(text, `"max_ttl_seconds":600`) {
		t.Fatalf("list failed: %s", text)
	}
	if _, failed = call("close_tunnel", `{"id":"other"}`); !failed {
		t.Fatal("closed an unknown tunnel")
	}
	if _, failed = call("close_tunnel", `{"id":"agent-1"}`); failed || stopped != 1 {
		t.Fatal("close failed")
	}
	for range 100 {
		s.mu.Lock()
		n := len(s.tunnels)
		s.mu.Unlock()
		if n == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("closed tunnel is still listed")
}

func TestProtocol(t *testing.T) {
	s := &mcpServer{targets: []string{"127.0.0.1:3000"}, maxTTL: time.Hour, tunnels: map[string]*running{}}
	in := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":"a","method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"resources/list"}`,
		`not json`,
		`{"jsonrpc":"2.0","id":4,"method":"initialize","params":{"protocolVersion":"1999-01-01"}}`,
	}, "\n")
	var out bytes.Buffer
	if err := s.serve(t.Context(), strings.NewReader(in), &out); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 5 {
		t.Fatalf("expected five single-line replies, got %d: %s", len(lines), out.String())
	}
	for i, want := range []string{`"protocolVersion":"2025-06-18"`, `"id":"a"`, `"code":-32601`, `"code":-32700`, `"protocolVersion":"` + protocolVersions[0] + `"`} {
		if !json.Valid([]byte(lines[i])) || !strings.Contains(lines[i], want) {
			t.Errorf("reply %d lacks %s: %s", i, want, lines[i])
		}
	}
	var tools struct {
		Result struct {
			Tools []struct {
				Name        string
				InputSchema map[string]any
			}
		}
	}
	if err := json.Unmarshal([]byte(lines[1]), &tools); err != nil || len(tools.Result.Tools) != 3 || tools.Result.Tools[0].InputSchema["type"] != "object" {
		t.Fatalf("invalid tool list: %s", lines[1])
	}
}

func TestInvalidAgentFlags(t *testing.T) {
	for _, args := range [][]string{{}, {"app"}, {"--max-ttl", "25h", "3000"}, {"--max-ttl", "5s", "3000"}, {"--namespace", "Bad", "3000"}} {
		if err := mcp(t.Context(), args, strings.NewReader(""), &bytes.Buffer{}); err == nil {
			t.Errorf("accepted %v", args)
		}
	}
	if err := mcp(t.Context(), []string{"3000", "app:8080"}, strings.NewReader(""), &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
}
