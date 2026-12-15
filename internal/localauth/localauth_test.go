package localauth

import (
	"bufio"
	"errors"
	"net"
	"strings"
	"testing"
	"time"
)

// exchange runs both sides over a pipe with their own keys and roles.
func exchange(t *testing.T, clientKey, serverKey, clientRole, serverRole, body string, limit int) (got []byte, sendErr, receiveErr error) {
	t.Helper()
	c, s := net.Pipe()
	defer c.Close()
	deadline := time.Now().Add(5 * time.Second)
	_, _ = c.SetDeadline(deadline), s.SetDeadline(deadline)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer s.Close()
		got, receiveErr = Receive(bufio.NewReader(s), s, serverKey, serverRole, limit)
	}()
	sendErr = Send(bufio.NewReader(c), c, clientKey, clientRole, []byte(body))
	c.Close()
	<-done
	return got, sendErr, receiveErr
}

func TestExchange(t *testing.T) {
	key := NewKey()
	if got, sendErr, err := exchange(t, key, key, "r", "r", "hello", 100); sendErr != nil || err != nil || string(got) != "hello" {
		t.Fatalf("got %q, %v, %v", got, sendErr, err)
	}
	// the client sends nothing to a server that does not know the key or is something else
	for _, c := range [][2]string{{NewKey(), "r"}, {key, "other"}} {
		if got, sendErr, _ := exchange(t, key, c[0], "r", c[1], "hello", 100); !errors.Is(sendErr, ErrDenied) || got != nil {
			t.Fatalf("got %q, %v", got, sendErr)
		}
	}
	if got, _, err := exchange(t, key, key, "r", "r", strings.Repeat("x", 101), 100); err == nil || got != nil {
		t.Fatalf("an oversized request was accepted: %v", err)
	}
}

func TestReceiveRefusesAnUnsignedRequest(t *testing.T) {
	c, s := net.Pipe()
	defer c.Close()
	go func() {
		_, _ = c.Write([]byte(`{"nonce":"0123456789abcdef"}` + "\n"))
		_, _ = bufio.NewReader(c).ReadString('\n')
		_, _ = c.Write([]byte(`{"body":"aGk=","mac":"00"}` + "\n"))
	}()
	_ = s.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := Receive(bufio.NewReader(s), s, NewKey(), "r", 100); !errors.Is(err, ErrDenied) {
		t.Fatalf("got %v", err)
	}
}
