package mcp

import (
	"net"
	"strings"
	"testing"
)

// closedAddr returns a loopback host:port nothing listens on.
func closedAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	return addr
}

func assertNoInternalAddress(t *testing.T, what, text, addr string) {
	t.Helper()
	if strings.Contains(text, "http://") || strings.Contains(text, addr) || strings.Contains(text, "dial tcp") {
		t.Fatalf("%s leaks the internal address: %q", what, text)
	}
	if text != errBackendUnavailable {
		t.Fatalf("%s: got %q, want %q", what, text, errBackendUnavailable)
	}
}

// A tool error must not hand a chat model or console user the URL and address
// of an internal service when that service is down (MCP-06).
func TestToolErrorsHideInternalAddresses(t *testing.T) {
	auth := NewStaticAuthenticator(map[string]Principal{"tok": {UserID: "alice", Roles: []string{RolePersist}}})

	gw := closedAddr(t)
	s := NewServer(auth, NewGatewayBackend("http://"+gw, "", "k", ""), "test")
	text, isErr := toolText(t, toolCall(t, s, "tok", "list_sessions", nil))
	if !isErr {
		t.Fatalf("list_sessions against a closed gateway should fail, got %q", text)
	}
	assertNoInternalAddress(t, "list_sessions", text, gw)
}
