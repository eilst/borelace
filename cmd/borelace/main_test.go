package main

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestExclusiveTokenFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "token")
	if _, err := writeToken(p, "original"); err != nil {
		t.Fatal(err)
	}
	if _, err := writeToken(p, "second"); !errors.Is(err, os.ErrExist) {
		t.Fatal("expected exclusive creation")
	}
	data, err := os.ReadFile(p)
	if err != nil || string(data) != "original\n" {
		t.Fatal("token file changed")
	}
	info, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0 {
		t.Fatal("token file is shared")
	}
}

func TestInvalidFlags(t *testing.T) {
	for _, args := range [][]string{{"65536"}, {"--ttl", "29s", "8080"}, {"--public", "--token-file", "x", "8080"}, {"--path", "/../", "8080"}} {
		if err := run(t.Context(), args); err == nil {
			t.Errorf("accepted %v", args)
		}
	}
}
