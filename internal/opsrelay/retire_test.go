package opsrelay

import (
	"bufio"
	"io"
	"net"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/localauth"
	"github.com/ShizukaJiku/gitsi/internal/proto"
)

// A hub that changed answers "busy" and ends the session right after: the command goes through ssh, whichever the relay sees
// first. Seeing the end first is a matter of luck, hence the repetitions.
func TestBusyRightBeforeTheSessionEndsIsStillBusy(t *testing.T) {
	for range 40 {
		toHubR, toHubW := io.Pipe()
		toEdgeR, toEdgeW := io.Pipe()
		go func() {
			if _, err := proto.ReadFrame(toHubR); err == nil {
				_ = proto.WriteJSON(toEdgeW, proto.KindOpOut, outFrame{S: 1, Done: true, Busy: true})
			}
			toEdgeW.Close()
		}()
		r := &Relay{key: "test-key", sess: newSession(proto.ReadWriter{Reader: toEdgeR, Writer: toHubW})}
		server, client := net.Pipe()
		go r.client(t.Context(), loopbackConn{server})
		_ = client.SetDeadline(time.Now().Add(5 * time.Second))
		rd := bufio.NewReader(client)
		if err := localauth.Send(rd, client, r.key, role, []byte("request")); err != nil {
			t.Fatal(err)
		}
		<-r.sess.dead // the relay waits for "go" to be read: by now it has both the answer and the end
		var m message
		for m.T = "go"; m.T == "go"; {
			if err := localauth.ReadLine(rd, &m, 1024); err != nil {
				t.Fatal(err)
			}
		}
		client.Close()
		if m.T != "busy" {
			t.Fatalf("the hub ran nothing and the relay says %q", m.T)
		}
	}
}

// Told that the hub retires the session, the edge gives it no new operation and ends it once the ones it has are answered.
func TestARetiredSessionEndsOnceItsOperationsDo(t *testing.T) {
	toHubR, toHubW := io.Pipe()
	toEdgeR, toEdgeW := io.Pipe()
	defer toEdgeW.Close()
	go func() { _, _ = io.Copy(io.Discard, toHubR) }()
	s := newSession(proto.ReadWriter{Reader: toEdgeR, Writer: toHubW})
	id1, c1, err := s.start([]byte("a"))
	if err != nil {
		t.Fatal(err)
	}
	id2, c2, err := s.start([]byte("b"))
	if err != nil {
		t.Fatal(err)
	}
	if err := proto.WriteJSON(toEdgeW, proto.KindOpOut, outFrame{S: id2, Done: true, Busy: true, Retire: true}); err != nil {
		t.Fatal(err)
	}
	if o := <-c2.out; !o.Busy {
		t.Fatalf("%+v", o)
	}
	if _, _, err := s.start([]byte("c")); err == nil {
		t.Fatal("a retired session took an operation")
	}
	s.finish(id2, c2)
	select {
	case <-s.dead:
		t.Fatal("the session ended with an operation running")
	default:
	}
	s.finish(id1, c1)
	select {
	case <-s.dead:
	case <-time.After(5 * time.Second):
		t.Fatal("the retired session goes on")
	}
}
