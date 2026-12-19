package services

import (
	"io/fs"
	"net"
	"strings"
	"testing"
)

// A port below 1024 is refused for lack of rights, not because something uses it: the message says what listen said.
func TestPortErrorIsReportedAsItIs(t *testing.T) {
	old := listen
	defer func() { listen = old }()
	listen = func(string, string) (net.Listener, error) { return nil, fs.ErrPermission }
	if err := portFree(80); err == nil || !strings.Contains(err.Error(), "local port 80") || !strings.Contains(err.Error(), "permission denied") {
		t.Fatalf("%v", err)
	}
}
