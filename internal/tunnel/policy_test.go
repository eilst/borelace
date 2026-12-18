package tunnel

import (
	"net/http/httptest"
	"testing"
)

func TestExactRoute(t *testing.T) {
	for _, path := range []string{"", "/../event", "/./event", "//event", "/event?x", "/%65vent", ConnectPath} {
		if ValidPath(path) {
			t.Errorf("unsafe route %q accepted", path)
		}
	}
	for _, tc := range []struct {
		method, url string
		want        bool
	}{
		{"POST", "/event?arg=a%20b", true}, {"HEAD", "/event", true}, {"PUT", "/event", false},
		{"GET", "/events", false}, {"GET", "/%65vent", false}, {"POST", "http://elsewhere.example/event", false},
	} {
		r := httptest.NewRequest(tc.method, tc.url, nil)
		if Allowed(r, "/event") != tc.want {
			t.Errorf("%s %s", tc.method, tc.url)
		}
	}
}
func TestDomain(t *testing.T) {
	if !ValidDomain("hooks.example.com") {
		t.Fatal("invalid suffix")
	}
	for _, bad := range []string{"", "local", "*.example.com", "bad:80", "x.-bad", "bad/host.example", "foo..example"} {
		if ValidDomain(bad) {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestHeaderBoundary(t *testing.T) {
	h := httptest.NewRequest("POST", "/event", nil).Header
	for _, key := range []string{AccessHeader, "Cookie", "X-Forwarded-Host", "X-Real-IP", "Proxy-Authorization", "X-Hop", "Authorization"} {
		h.Set(key, "value")
	}
	h.Set("Connection", "X-Hop")
	Clean(h)
	if len(h) != 1 || h.Get("Authorization") != "value" {
		t.Fatal("unexpected forwarded headers")
	}
}
