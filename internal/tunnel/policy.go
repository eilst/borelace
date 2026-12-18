// Package tunnel holds the policy shared by both ends of a connection.
package tunnel

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/hashicorp/yamux"
)

const (
	ConnectPath  = "/.well-known/borelace/connect"
	AccessHeader = "X-Borelace-Token"
	Timeout      = 30 * time.Second
	MaxBody      = 2 << 20
	MaxResponse  = 4 << 20
	MaxHeaders   = 32 << 10
)

var (
	validPath = regexp.MustCompile(`^/[a-zA-Z0-9._~/-]*$`)
	validHash = regexp.MustCompile(`^[0-9a-f]{64}$`)
	label     = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
)

func ValidDomain(s string) bool {
	if len(s) > 189 || !strings.Contains(s, ".") {
		return false
	}
	for part := range strings.SplitSeq(s, ".") {
		if !label.MatchString(part) {
			return false
		}
	}
	return true
}
func ValidName(s string) bool { return len(s) <= 40 && label.MatchString(s) }
func ValidHash(s string) bool { return validHash.MatchString(s) }
func ValidPath(s string) bool {
	if len(s) > 256 || !validPath.MatchString(s) || s == ConnectPath || strings.Contains(s, "//") {
		return false
	}
	for part := range strings.SplitSeq(s, "/") {
		if part == "." || part == ".." {
			return false
		}
	}
	return true
}

func Token() string {
	var b [32]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
func Hash(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }
func Matches(s, digest string) bool {
	return s != "" && subtle.ConstantTimeCompare([]byte(Hash(s)), []byte(digest)) == 1
}

func Allowed(r *http.Request, path string) bool {
	return (r.Method == "POST" || r.Method == "GET" || r.Method == "HEAD") &&
		!r.URL.IsAbs() && r.URL.Host == "" && r.URL.EscapedPath() == path && r.Header.Get("Upgrade") == ""
}

// Remove proxy credentials and any claimed identity before crossing a trust boundary.
func Clean(h http.Header) {
	for _, v := range h.Values("Connection") {
		for key := range strings.SplitSeq(v, ",") {
			h.Del(strings.TrimSpace(key))
		}
	}
	for key := range h {
		if strings.HasPrefix(strings.ToLower(key), "x-forwarded-") {
			h.Del(key)
		}
	}
	for _, key := range []string{AccessHeader, "Cookie", "Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization", "Te", "Trailer", "Transfer-Encoding", "Upgrade", "Forwarded", "X-Real-Ip", "X-Original-Url", "X-Rewrite-Url", "X-Http-Method-Override", "Expect"} {
		h.Del(key)
	}
}

func MuxConfig() *yamux.Config {
	c := yamux.DefaultConfig()
	c.LogOutput = io.Discard
	c.AcceptBacklog = 16
	c.StreamOpenTimeout = 10 * time.Second
	c.StreamCloseTimeout = 10 * time.Second
	return c
}
