package gateway

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/proto"
)

const chunkSize = 32 << 10

func newID() string { return rand.Text() }

func closeWrite(c net.Conn) {
	if half, ok := c.(interface{ CloseWrite() error }); ok {
		_ = half.CloseWrite()
	}
}

func relayTCP(ctx context.Context, a, b net.Conn) error {
	defer b.Close()
	stop := context.AfterFunc(ctx, func() { a.Close(); b.Close() })
	defer stop()
	done := make(chan error, 2)
	copySide := func(to, from net.Conn) {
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

func relayFrames(ctx context.Context, socket net.Conn, wire io.ReadWriter, channel io.Closer, hubSide bool) error {
	defer channel.Close()
	stop := context.AfterFunc(ctx, func() { socket.Close(); channel.Close() })
	defer stop()
	done := make(chan error, 2)
	go func() { done <- sendData(socket, wire) }()
	go func() { done <- receiveData(wire, socket) }()
	first := <-done
	if first != nil {
		socket.Close()
		channel.Close()
	}
	if err := errors.Join(first, <-done); err != nil {
		return err
	}
	// Closing the edge SSH process immediately after writing EOF can discard its queued stdout.
	// The hub acknowledges after it has delivered all bytes to the client and sent its own EOF.
	timer := time.AfterFunc(10*time.Second, func() { channel.Close() })
	defer timer.Stop()
	if hubSide {
		return proto.WriteFrame(wire, proto.Frame{Kind: proto.KindGatewayClose})
	}
	_, err := proto.Expect(wire, proto.KindGatewayClose)
	return err
}

func sendData(src io.Reader, out io.Writer) error {
	buffer := make([]byte, chunkSize)
	for {
		n, err := src.Read(buffer)
		if n > 0 {
			if err := proto.WriteFrame(out, proto.Frame{Kind: proto.KindGatewayData, Payload: buffer[:n]}); err != nil {
				return err
			}
		}
		if errors.Is(err, io.EOF) {
			return proto.WriteFrame(out, proto.Frame{Kind: proto.KindGatewayData})
		}
		if err != nil {
			return err
		}
	}
}

func receiveData(src io.Reader, dest net.Conn) error {
	for {
		f, err := proto.Expect(src, proto.KindGatewayData)
		if err != nil {
			return err
		}
		if len(f.Payload) > chunkSize {
			return errors.New("gateway data frame too large")
		}
		if len(f.Payload) == 0 {
			closeWrite(dest)
			return nil
		}
		if _, err := dest.Write(f.Payload); err != nil {
			return err
		}
	}
}
