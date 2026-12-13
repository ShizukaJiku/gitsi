package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
)

func TestCallHandlesAuthenticatedControlReplies(t *testing.T) {
	for _, tc := range []struct {
		name     string
		reply    message
		wantData string
		wantErr  string
	}{
		{name: "result", reply: message{Type: "result", Data: json.RawMessage(`{"revision":7}`)}, wantData: `{"revision":7}`},
		{name: "remote failure", reply: message{Type: "result", Failure: "listener not found"}, wantErr: "listener not found"},
		{name: "unexpected reply", reply: message{Type: "challenge"}, wantErr: "invalid gateway result"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "control.key"), []byte("0123456789abcdef0123456789abcdef\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			serverErr := make(chan error, 1)
			go func() {
				conn, err := listener.Accept()
				if err != nil {
					serverErr <- err
					return
				}
				defer conn.Close()
				request, err := read(conn)
				if err != nil {
					serverErr <- err
					return
				}
				if request.Type != "admin" || request.Key != "0123456789abcdef0123456789abcdef" || request.Command == nil || request.Command.Verb != "status" {
					serverErr <- errors.New("invalid authenticated admin request")
					return
				}
				serverErr <- write(conn, tc.reply)
			}()

			got, err := Call(context.Background(), Options{Directory: dir, Control: listener.Addr().String()}, Command{Verb: "status"})
			if tc.wantErr != "" {
				if err == nil || err.Error() != tc.wantErr {
					t.Fatalf("Call error = %v, want %q", err, tc.wantErr)
				}
			} else if err != nil || string(got) != tc.wantData {
				t.Fatalf("Call = %s, %v; want %s", got, err, tc.wantData)
			}
			if err := <-serverErr; err != nil {
				t.Fatalf("control server: %v", err)
			}
		})
	}
}
