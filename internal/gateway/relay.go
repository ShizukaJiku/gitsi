package gateway

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
)

func newID() string { return rand.Text() }

func closeWrite(c io.Closer) {
	if half, ok := c.(interface{ CloseWrite() error }); ok {
		_ = half.CloseWrite()
	}
}

// relayTCP copies both directions between two connections, carrying each side's half-close to the other. It closes b; a
// belongs to the caller.
func relayTCP(ctx context.Context, a, b io.ReadWriteCloser) error {
	defer b.Close()
	stop := context.AfterFunc(ctx, func() { a.Close(); b.Close() })
	defer stop()
	done := make(chan error, 2)
	copySide := func(to, from io.ReadWriteCloser) {
		_, err := io.Copy(to, from)
		if err == nil {
			closeWrite(to)
		}
		done <- err
	}
	go copySide(a, b)
	go copySide(b, a)
	first := <-done
	if first != nil {
		a.Close()
		b.Close()
	}
	return errors.Join(first, <-done)
}
