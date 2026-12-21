// Package hubssh builds the one ssh transport to a hub from the edge's configuration. Every command, setup step and diagnosis
// gets it here, so what the configuration adds to the connection reaches all of them.
package hubssh

import (
	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/transport"
)

// New is how this edge reaches the hub h describes. Finding another address (Locate) and tracing (Trace) stay the caller's
// choice.
func New(h config.Hub) *transport.SSHExec {
	return &transport.SSHExec{Host: h.Host, User: h.User, Port: h.Port, KeyFile: h.KeyFile, OS: h.OS}
}
