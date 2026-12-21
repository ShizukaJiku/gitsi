// Package wstunnel connects ssh to a hub behind a tunnel that carries TCP inside a WebSocket (the way Cloudflare Access does),
// so an edge needs no tunnel client of its own: `hub.tunnel_command` can be `gitsi tunnel-proxy %h` (D49). Standard library
// only: TLS to the host, the HTTP upgrade with the access headers, and RFC 6455 frames carrying the bytes both ways.
package wstunnel

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Header names of an access service token, as Cloudflare Access reads them.
const (
	headerClientID     = "CF-Access-Client-Id"
	headerClientSecret = "CF-Access-Client-Secret"
)

const (
	opContinuation = 0x0
	opText         = 0x1
	opBinary       = 0x2
	opClose        = 0x8
	opPing         = 0x9
	opPong         = 0xA

	acceptGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11" // RFC 6455, 1.3
	// maxControl is the payload limit of a control frame (RFC 6455, 5.5).
	maxControl = 125
	// dialTimeout bounds reaching the host and the upgrade, as ssh's ConnectTimeout bounds a direct connection.
	dialTimeout = 10 * time.Second
)

// RefusedError is an upgrade the tunnel answered with Status instead of 101: a missing or expired token, a policy that leaves this
// machine out, or the hub's side of the tunnel down.
type RefusedError struct{ Status int }

func (e *RefusedError) Error() string {
	return fmt.Sprintf("the tunnel refused the connection (HTTP %d)", e.Status)
}

// HubDown says the tunnel's provider answered but the hub's side of the tunnel did not (Cloudflare: 502, 530).
func (e *RefusedError) HubDown() bool { return e.Status >= 500 }

// Conn is a client WebSocket whose binary messages are one byte stream: Read returns the payloads in order, Write sends each
// call as one binary message. Pings are answered while reading.
type Conn struct {
	conn net.Conn
	br   *bufio.Reader
	wmu  sync.Mutex
	wbuf []byte // the frame being sent, reused under wmu
	shut bool   // this side sent its close: it sends nothing more (RFC 6455, 5.5.1)
	left int64  // bytes of the current data frame not read yet
	done bool   // the peer closed
}

// Dial opens a WebSocket to https://host/ (host may carry a port; 443 otherwise) with header added to the upgrade request. tlsc,
// when not nil, replaces the TLS configuration (tests); the server name is always the host's.
func Dial(ctx context.Context, host string, header http.Header, tlsc *tls.Config) (*Conn, error) {
	name, addr := host, host
	if h, _, err := net.SplitHostPort(host); err == nil {
		name = h
	} else {
		addr = net.JoinHostPort(host, "443")
	}
	cfg := &tls.Config{}
	if tlsc != nil {
		cfg = tlsc.Clone()
	}
	cfg.ServerName = name
	cfg.NextProtos = []string{"http/1.1"} // the upgrade is HTTP/1.1
	dctx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()
	raw, err := (&tls.Dialer{Config: cfg}).DialContext(dctx, "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("reach %s: %w", addr, err)
	}
	dl, _ := dctx.Deadline()
	_ = raw.SetDeadline(dl)
	c, err := upgrade(raw, name, header)
	if err != nil {
		raw.Close()
		return nil, err
	}
	_ = raw.SetDeadline(time.Time{})
	return c, nil
}

// upgrade sends the HTTP upgrade and checks the answer (RFC 6455, 4.1).
func upgrade(raw net.Conn, host string, header http.Header) (*Conn, error) {
	nonce := make([]byte, 16)
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	key := base64.StdEncoding.EncodeToString(nonce)
	req := &http.Request{Method: http.MethodGet, URL: &url.URL{Scheme: "https", Host: host, Path: "/"}, Host: host, Header: http.Header{}, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1}
	for k, vs := range header {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	req.Header.Set("Upgrade", "websocket")
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Sec-WebSocket-Key", key)
	req.Header.Set("Sec-WebSocket-Version", "13")
	if err := req.Write(raw); err != nil {
		return nil, fmt.Errorf("upgrade request: %w", err)
	}
	br := bufio.NewReader(raw)
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		return nil, fmt.Errorf("upgrade answer: %w", err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		resp.Body.Close()
		return nil, &RefusedError{Status: resp.StatusCode}
	}
	if !strings.EqualFold(resp.Header.Get("Upgrade"), "websocket") || resp.Header.Get("Sec-WebSocket-Accept") != acceptKey(key) {
		return nil, errors.New("the tunnel answered the upgrade without a valid WebSocket handshake")
	}
	return &Conn{conn: raw, br: br}, nil
}

func acceptKey(key string) string {
	sum := sha1.Sum([]byte(key + acceptGUID))
	return base64.StdEncoding.EncodeToString(sum[:])
}

// Read returns the next bytes of the stream, skipping control frames (a ping is answered). It returns io.EOF once the peer closed.
func (c *Conn) Read(p []byte) (int, error) {
	for c.left == 0 {
		if c.done {
			return 0, io.EOF
		}
		if err := c.next(); err != nil {
			return 0, err
		}
	}
	if int64(len(p)) > c.left {
		p = p[:c.left]
	}
	n, err := c.br.Read(p)
	c.left -= int64(n)
	if err == io.EOF && c.left > 0 {
		err = io.ErrUnexpectedEOF
	}
	return n, err
}

// next reads frame headers until a data frame with payload begins (left > 0) or the peer closes.
func (c *Conn) next() error {
	var h [2]byte
	if _, err := io.ReadFull(c.br, h[:]); err != nil {
		return err
	}
	op, masked := h[0]&0x0f, h[1]&0x80 != 0
	n := int64(h[1] & 0x7f)
	switch n {
	case 126:
		var e [2]byte
		if _, err := io.ReadFull(c.br, e[:]); err != nil {
			return err
		}
		n = int64(binary.BigEndian.Uint16(e[:]))
	case 127:
		var e [8]byte
		if _, err := io.ReadFull(c.br, e[:]); err != nil {
			return err
		}
		v := binary.BigEndian.Uint64(e[:])
		if v > 1<<62 {
			return errors.New("websocket frame too large")
		}
		n = int64(v)
	}
	if masked { // a server never masks (RFC 6455, 5.1)
		return errors.New("the tunnel sent a masked frame")
	}
	switch op {
	case opContinuation, opText, opBinary:
		c.left = n
		return nil
	case opClose, opPing, opPong:
		if n > maxControl {
			return errors.New("websocket control frame too large")
		}
		p := make([]byte, n)
		if _, err := io.ReadFull(c.br, p); err != nil {
			return err
		}
		switch op {
		case opPing:
			return c.send(opPong, p)
		case opClose:
			c.done = true
			_ = c.send(opClose, closePayload(p))
		}
		return nil
	default:
		return fmt.Errorf("unknown websocket opcode %d", op)
	}
}

// closePayload is what a close frame answers with: the peer's status code, without its reason.
func closePayload(p []byte) []byte {
	if len(p) >= 2 {
		return p[:2]
	}
	return nil
}

// Write sends p as one binary message.
func (c *Conn) Write(p []byte) (int, error) {
	if err := c.send(opBinary, p); err != nil {
		return 0, err
	}
	return len(p), nil
}

// CloseWrite tells the peer this side sends nothing more (a normal close); reading goes on until the peer closes too.
func (c *Conn) CloseWrite() error { return c.send(opClose, []byte{0x03, 0xe8}) } // 1000: normal closure

// Close closes the connection.
func (c *Conn) Close() error { return c.conn.Close() }

// send writes one masked frame (a client masks every frame, RFC 6455, 5.3), built in a buffer the connection reuses.
func (c *Conn) send(op byte, p []byte) error {
	var mask [4]byte
	if _, err := rand.Read(mask[:]); err != nil {
		return err
	}
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if c.shut {
		if op == opBinary {
			return net.ErrClosed
		}
		return nil // a pong or a close in answer after ours: the peer expects nothing more
	}
	c.shut = op == opClose
	h := append(c.wbuf[:0], 0x80|op)
	switch n := len(p); {
	case n < 126:
		h = append(h, 0x80|byte(n))
	case n < 1<<16:
		h = append(h, 0x80|126, byte(n>>8), byte(n))
	default:
		h = append(h, 0x80|127)
		h = binary.BigEndian.AppendUint64(h, uint64(n))
	}
	h = append(h, mask[:]...)
	frame := append(h, p...)
	body := frame[len(h):]
	for i := range body {
		body[i] ^= mask[i%4]
	}
	c.wbuf = frame
	_, err := c.conn.Write(frame)
	return err
}

// Pipe copies in to the tunnel and the tunnel to out until both directions end: in's end closes this side, the peer's close
// ends the other. It is what an ssh ProxyCommand does with its stdin and stdout.
func Pipe(c *Conn, in io.Reader, out io.Writer) error {
	sent := make(chan error, 1)
	go func() {
		_, err := io.CopyBuffer(c, in, make([]byte, 32<<10))
		if cerr := c.CloseWrite(); err == nil {
			err = cerr
		}
		sent <- err
	}()
	_, err := io.Copy(out, c)
	c.Close() // ends the copy of in if it is still writing
	if err != nil {
		return err
	}
	select {
	case err := <-sent:
		if errors.Is(err, net.ErrClosed) {
			return nil
		}
		return err
	default:
		return nil // the peer closed first; in may never end (ssh keeps its pipe open), and the process exits now
	}
}
