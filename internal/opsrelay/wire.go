// Package opsrelay lets the edge's quick hub operations (docs/HUB-OPS.md) share the SSH session `watch` already holds, instead of
// starting one ssh per command (S1 of the 2.0 plan; Win32-OpenSSH has no ControlMaster).
//
// Three pieces, none of which opens a port the hub can reach or one outside loopback:
//   - the hub's Router answers KindOp frames inside a `gitsi serve --stdio` session, running the same hubop.Serve as `gitsi __hub`;
//   - the edge's Relay (inside `watch`) keeps that session and listens on 127.0.0.1 for the CLI;
//   - the CLI's Via is a transport.Caller that tries the relay and, whenever nothing was sent yet, falls back to plain ssh.
//
// A request that reached the hub and got no answer is reported as such (hubop.Unanswered), exactly like a broken ssh.
package opsrelay

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/config"
)

// Cap is the capability a hub announces when its serve session answers operations.
const Cap = "ops/1"

// Limits: a request is the envelope's own (hubop.MaxRequest); an answer must fit a frame (proto.MaxPayload) after base64.
const (
	maxAnswer     = 4 << 20
	maxConcurrent = 8 // operations a session runs at once; one more is refused and goes through its own ssh
)

// opTimeout is how long a quick operation may take through the relay. A session whose link broke silently (a laptop that slept,
// a VPN that changed) looks alive until ssh's keep-alive ends it, about 90 s; without this a command would hang that long
// where its own ssh failed in 10 s. A variable so a test can shorten it.
var opTimeout = 60 * time.Second

// ErrNoOps is what a Dialer returns when the hub does not serve operations over a session (it is older than 2.0): the relay then
// asks again only rarely.
var ErrNoOps = errors.New("the hub's gitsi does not serve operations over a session (it is older than 2.0)")

// opFrame is the payload of proto.KindOp: the request envelope, byte for byte, as `gitsi __hub` would read it from stdin.
type opFrame struct {
	S    uint32 `json:"s"`
	Body []byte `json:"body"`
}

// outFrame is the payload of proto.KindOpOut. Err carries stderr chunks (events); Done ends the operation with its stdout in Out.
// Busy with Done means the hub ran nothing. Retire says the hub changed and this session takes no more operations: the edge closes
// it once those it has are answered.
type outFrame struct {
	S    uint32 `json:"s"`
	Err  []byte `json:"err,omitempty"`
	Out  []byte `json:"out,omitempty"`
	Done bool   `json:"done,omitempty"`
	Busy bool   `json:"busy,omitempty"`

	Retire bool `json:"retire,omitempty"`
}

// cancelFrame is the payload of proto.KindOpCancel.
type cancelFrame struct {
	S uint32 `json:"s"`
}

// HubID names the hub an endpoint serves, so a CLI pointed at another hub never uses it.
func HubID(h config.Hub) string {
	return h.User + "@" + h.Host + ":" + strconv.Itoa(cmp.Or(h.Port, 22))
}

// DefaultDir is where the relay publishes its endpoint: next to the configuration, in the user's own folder.
func DefaultDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".gitsi", "ops"), nil
}

// endpoint is the relay's private description: the loopback port and the key both sides authenticate with (internal/localauth), so
// a stale file whose port another process took neither leaks the key nor lets that process answer in the hub's name.
type endpoint struct {
	Hub  string `json:"hub"`
	Port int    `json:"port"`
	Key  string `json:"key"`
	// Sessions says this relay also carries whole sessions (OpenSession): a CLI never asks an older watch for one, which would
	// take the request for an operation.
	Sessions bool `json:"sessions,omitempty"`
}

const endpointName = "endpoint.json"

// readEndpoint is the running relay's endpoint for hub; ok is false without one (no watch, another hub, a damaged file).
func readEndpoint(dir, hub string) (ep endpoint, ok bool) {
	raw, err := os.ReadFile(filepath.Join(dir, endpointName))
	if err != nil || json.Unmarshal(raw, &ep) != nil || ep.Hub != hub || ep.Port <= 0 || ep.Key == "" {
		return endpoint{}, false
	}
	return ep, true
}

// dialEndpoint connects to the relay at ep, on loopback.
func dialEndpoint(ctx context.Context, ep endpoint) (net.Conn, error) {
	return (&net.Dialer{Timeout: 500 * time.Millisecond}).DialContext(ctx, "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(ep.Port)))
}
