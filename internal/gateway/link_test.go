package gateway

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

// linkRig joins an opening Link and a serving one with a pipe. stop ends the serving side's context.
func linkRig(t *testing.T, handle LinkHandler) (opener *Link, stop context.CancelFunc, ended chan error) {
	t.Helper()
	a, b := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	opener = NewLink(a, func() { a.Close() })
	server := NewLink(b, func() { b.Close() })
	ended = make(chan error, 2)
	go func() { ended <- opener.Serve(context.Background(), nil) }()
	go func() { ended <- server.Serve(ctx, handle) }()
	t.Cleanup(func() { cancel(); a.Close(); b.Close() })
	return opener, cancel, ended
}

func within(t *testing.T, what string, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(10 * time.Second):
		t.Fatalf("%s: timed out", what)
		return nil
	}
}

// echo answers each stream, after its half-close, with the target and everything it received.
func echo(_ context.Context, target string, accept func() (io.ReadWriteCloser, error)) error {
	conn, err := accept()
	if err != nil {
		return err
	}
	data, err := io.ReadAll(conn)
	if err != nil {
		return err
	}
	if _, err := io.WriteString(conn, target+":"); err != nil {
		return err
	}
	if _, err := conn.Write(data); err != nil {
		return err
	}
	closeWrite(conn)
	return nil
}

func TestLinkCarriesStreamsWithHalfClose(t *testing.T) {
	link, _, _ := linkRig(t, echo)
	done := make(chan error, 4)
	for i := range 4 {
		go func() {
			conn, err := link.Open(context.Background(), "t")
			if err != nil {
				done <- err
				return
			}
			defer conn.Close()
			sent := bytes.Repeat([]byte{byte('a' + i)}, 3*window+7) // more than the flow control lets go at once
			if _, err := conn.Write(sent); err != nil {
				done <- err
				return
			}
			closeWrite(conn)
			got, err := io.ReadAll(conn)
			if err == nil && !bytes.Equal(got, append([]byte("t:"), sent...)) {
				err = errors.New("the streams were mixed or cut")
			}
			done <- err
		}()
	}
	for range 4 {
		if err := within(t, "stream", done); err != nil {
			t.Fatal(err)
		}
	}
}

func TestLinkRefusalCarriesItsReason(t *testing.T) {
	link, _, _ := linkRig(t, func(_ context.Context, target string, _ func() (io.ReadWriteCloser, error)) error {
		return errors.New("not in the list: " + target)
	})
	var refused *Refused
	for range 2 { // the session goes on after a refusal
		if _, err := link.Open(context.Background(), "x:1"); !errors.As(err, &refused) || refused.Reason != "not in the list: x:1" {
			t.Fatalf("got %v", err)
		}
	}
}

func TestLinkLimitsTheStreamsAtOnce(t *testing.T) {
	link, _, _ := linkRig(t, echo)
	for range maxStreams {
		if _, err := link.Open(context.Background(), "t"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := link.Open(context.Background(), "t"); err == nil || !strings.Contains(err.Error(), "too many") {
		t.Fatalf("got %v", err)
	}
}

func TestLinkOpenStopsWaitingWhenCancelled(t *testing.T) {
	link, _, _ := linkRig(t, func(ctx context.Context, _ string, _ func() (io.ReadWriteCloser, error)) error {
		<-ctx.Done()
		return ctx.Err()
	})
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := link.Open(ctx, "t"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v", err)
	}
}

func TestLinkEndReachesTheStreamsAndTheHandlers(t *testing.T) {
	handler := make(chan error, 1)
	link, stop, ended := linkRig(t, func(ctx context.Context, _ string, accept func() (io.ReadWriteCloser, error)) error {
		conn, err := accept()
		if err == nil {
			_, err = conn.Read(make([]byte, 1))
		}
		<-ctx.Done()
		handler <- err
		return err
	})
	conn, err := link.Open(context.Background(), "t")
	if err != nil {
		t.Fatal(err)
	}
	stop()
	if err := within(t, "handler", handler); err == nil {
		t.Fatal("the handler's stream outlived the session")
	}
	for range 2 {
		if err := within(t, "session", ended); err != nil {
			t.Fatalf("a closed session is not a failure: %v", err)
		}
	}
	if _, err := conn.Read(make([]byte, 1)); err == nil {
		t.Fatal("the opener's stream outlived the session")
	}
	if _, err := link.Open(context.Background(), "t"); err == nil {
		t.Fatal("a stream was opened on an ended session")
	}
}
