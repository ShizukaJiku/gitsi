package gateway

import (
	"net"
	"testing"
)

// freePort is a port nothing listens on: the tests that really listen must not depend on what else runs on the machine.
func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}
