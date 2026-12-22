package devstackcmd

import (
	"net"
	"testing"
)

func TestFreeLoopbackPortFallsBack(t *testing.T) {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	busy := l.Addr().(*net.TCPAddr).Port
	got, err := freeLoopbackPort(busy)
	if err != nil || got == busy || got == 0 {
		t.Fatalf("a busy port must give another: %d %v", got, err)
	}
}
