package gatewaycmd

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/gateway"
	"github.com/ShizukaJiku/gitsi/internal/hub"
	"github.com/ShizukaJiku/gitsi/internal/layout"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/proto"
	"github.com/ShizukaJiku/gitsi/internal/watch"
)

type bridge struct {
	address   string
	directory string
	proxyLost func(edge string) // tells that edge, through its watch, that its build proxy ended
}

// HubHandler hands the gateway capability to the local daemon through the existing SSH server.
func HubHandler(env *module.Env) (hub.Router, []string) {
	opts, err := gateway.LocalOptions()
	if err != nil || env.Config.Role != config.RoleHub {
		return &bridge{}, nil
	}
	b := &bridge{address: opts.Control, directory: opts.Directory}
	if home, err := os.UserHomeDir(); err == nil {
		notices := watch.NoticeDir(layout.ForHub(env.Config, home).Home)
		b.proxyLost = func(edge string) { _ = watch.PostNotice(notices, watch.Notice{Edge: edge, Type: watch.EvProxyLost}) }
	}
	return b, []string{gateway.Capability, gateway.ProxyCapability}
}

func (b *bridge) Handles(k proto.Kind) bool { return k == proto.KindGateway }

func (b *bridge) TakesOver(k proto.Kind) bool { return b.Handles(k) }

func (b *bridge) Handle(context.Context, proto.Frame, io.Writer) error {
	return errors.New("gateway requires a dedicated channel")
}

func (b *bridge) HandleSession(ctx context.Context, first proto.Frame, in io.Reader, out io.Writer) error {
	// An SSH peer may only register an edge. Administrative requests
	// on the daemon's loopback socket are a separate capability.
	if b.address == "" {
		return errors.New("gateway is unavailable on this hub")
	}
	if gateway.IsProxyRequest(first) { // served by this session itself: it needs no gateway daemon
		return gateway.ServeBuildProxy(ctx, first, in, out, b.directory, b.proxyLost)
	}
	if err := gateway.CheckSSHFrame(first); err != nil {
		return err
	}
	conn, err := (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "tcp", b.address)
	if err != nil {
		return errors.New("the gateway is not running on the hub: start it there with gitsi gateway up")
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	if err := proto.WriteFrame(conn, first); err != nil {
		return err
	}
	finished := make(chan error, 2)
	go func() {
		_, err := io.Copy(conn, in)
		// The client has closed its SSH channel. Release the daemon's poll or active stream.
		conn.Close()
		finished <- err
	}()
	go func() { _, err := io.Copy(out, conn); finished <- err }()
	return <-finished
}
