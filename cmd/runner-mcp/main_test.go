package main

import (
	"strings"
	"testing"
)

func TestListenAddressMustBeLoopback(t *testing.T) {
	for _, tc := range []struct {
		addr string
		ok   bool
	}{
		{"127.0.0.1:8090", true}, {"[::1]:8090", true}, {":8090", false}, {"0.0.0.0:8090", false}, {"100.64.0.1:8090", false}, {"localhost:8090", false}, {"bad", false},
	} {
		if got := validateListenAddress(tc.addr) == nil; got != tc.ok {
			t.Errorf("%q: accepted=%v, want %v", tc.addr, got, tc.ok)
		}
	}
}

func TestRejectsRemovedRepositoryAllowlist(t *testing.T) {
	t.Setenv("MCP_ALLOWED_REPOSITORIES", "https://example.com/repo")
	if err := run(); err == nil || !strings.Contains(err.Error(), "has been removed") {
		t.Fatalf("expected migration error, got %v", err)
	}
}
