package gateway

import (
	"net"
	"strings"
	"testing"
)

// Another gateway and another program are told apart, and whoever holds the port is named.
func TestBlockedTellsWhoHoldsTheControlPort(t *testing.T) {
	for want, reply := range map[string]*message{
		"another gateway of gitsi":             {Type: "result", Failure: wrongKey},
		"did not answer as a gateway of gitsi": nil,
	} {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		go func() {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			defer conn.Close()
			_, _ = read(conn)
			if reply != nil {
				_ = write(conn, *reply)
			}
		}()
		o := Options{Directory: t.TempDir(), Control: l.Addr().String()}
		if _, err := localKey(o.Directory, true); err != nil {
			t.Fatal(err)
		}
		_, err = Call(t.Context(), o, Command{Verb: "status"})
		err = Blocked(o, err)
		if err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), portOwner(o.Control)) {
			t.Errorf("%v, want %q", err, want)
		}
	}
}
