// Package localauth authenticates two gitsi processes of the same user over loopback, where any local process may connect or take
// a port another one left. Both know a key one of them published in a private file. The key never crosses the socket: the server
// proves it knows it before the client sends anything of value, and the client's request carries an HMAC of it.
package localauth

import (
	"bufio"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
)

// ErrDenied means the other side does not know the key.
var ErrDenied = errors.New("the other process does not know the key")

// NewKey returns a key for one run of a server.
func NewKey() string { return rand.Text() + rand.Text() }

type hello struct {
	Nonce string `json:"nonce"`
}

type proof struct {
	Proof string `json:"proof"`
}

type request struct {
	Body []byte `json:"body"`
	MAC  string `json:"mac"`
}

// Send is the client's side: it checks that the server knows key (role names what the server is) and only then sends body. After an
// error the server has not taken the request: it is one line, and cut short it is discarded.
func Send(r *bufio.Reader, w io.Writer, key, role string, body []byte) error {
	enc := json.NewEncoder(w)
	nonce := rand.Text()
	if err := enc.Encode(hello{nonce}); err != nil {
		return err
	}
	var p proof
	if err := ReadLine(r, &p, 256); err != nil {
		return err
	}
	if !macOK(key, p.Proof, []byte(nonce), []byte(role)) {
		return ErrDenied
	}
	return enc.Encode(request{body, MAC(key, []byte(nonce), body)})
}

// Receive is the server's side: it returns the client's request, of at most limit bytes, or ErrDenied when it was not signed with
// key.
func Receive(r *bufio.Reader, w io.Writer, key, role string, limit int) ([]byte, error) {
	var h hello
	if err := ReadLine(r, &h, 256); err != nil {
		return nil, err
	}
	if len(h.Nonce) < 16 || len(h.Nonce) > 64 {
		return nil, errors.New("invalid greeting")
	}
	if err := json.NewEncoder(w).Encode(proof{MAC(key, []byte(h.Nonce), []byte(role))}); err != nil {
		return nil, err
	}
	var req request
	if err := ReadLine(r, &req, 2*limit); err != nil {
		return nil, err
	}
	if len(req.Body) > limit {
		return nil, errors.New("request too large")
	}
	if !macOK(key, req.MAC, []byte(h.Nonce), req.Body) {
		return nil, ErrDenied
	}
	return req.Body, nil
}

// ReadLine reads one JSON line of at most limit bytes.
func ReadLine(r *bufio.Reader, v any, limit int) error {
	var line []byte
	for {
		part, more, err := r.ReadLine()
		if err != nil {
			return err
		}
		if line = append(line, part...); len(line) > limit {
			return errors.New("line too long")
		}
		if !more {
			return json.Unmarshal(line, v)
		}
	}
}

// MAC signs parts with key.
func MAC(key string, parts ...[]byte) string {
	h := hmac.New(sha256.New, []byte(key))
	for _, p := range parts {
		var n [4]byte
		n[0], n[1], n[2], n[3] = byte(len(p)>>24), byte(len(p)>>16), byte(len(p)>>8), byte(len(p))
		h.Write(n[:]) // length-prefixed: no two splits of the same bytes share a MAC
		h.Write(p)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func macOK(key, got string, parts ...[]byte) bool {
	return hmac.Equal([]byte(got), []byte(MAC(key, parts...)))
}
