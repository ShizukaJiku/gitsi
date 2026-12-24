package gateway

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Whoever has the port gets neither the key nor the command before proving that it has the key.
func TestCallTellsNothingToAnUnprovedListener(t *testing.T) {
	for name, c := range map[string]struct {
		answer func(first message) *message
		want   error
	}{
		"another program": {func(message) *message { return nil }, errNoGateway},
		"a made-up proof": {func(message) *message { return &message{Type: "proof", Key: "00"} }, errOtherGateway},
		"an older gateway": {func(first message) *message {
			if first.Type != "admin" {
				return nil
			}
			return &message{Type: "result", Failure: wrongKey}
		}, errOldGateway},
		"this one, too busy to prove itself": {func(first message) *message {
			if first.Type != "admin" {
				return nil
			}
			return &message{Type: "result", Failure: wrongKey, ID: provesItself}
		}, errNoGateway},
	} {
		t.Run(name, func(t *testing.T) {
			l, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer l.Close()
			o := Options{Directory: t.TempDir(), Control: l.Addr().String()}
			key, err := localKey(o.Directory, true)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(o.Directory, provesItself), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			got := make(chan message, 9)
			go func() {
				for {
					conn, err := l.Accept()
					if err != nil {
						return
					}
					first, err := read(conn)
					if err == nil {
						got <- first
						if m := c.answer(first); m != nil {
							_ = write(conn, *m)
							if next, err := read(conn); err == nil {
								got <- next
							}
						}
					}
					conn.Close()
				}
			}()
			_, err = Call(t.Context(), o, Command{Verb: "edge", Token: "the-token"})
			if !errors.Is(err, c.want) {
				t.Errorf("%v, want %v", err, c.want)
			}
			if Absent(err) != (c.want == errOtherGateway) {
				t.Errorf("absent: %v", err)
			}
			for len(got) > 0 {
				if m := <-got; m.Key == key || m.Command != nil && m.Command.Token != "" || strings.Contains(string(m.Data), "the-token") {
					t.Errorf("it was told %+v", m)
				}
			}
		})
	}
}
