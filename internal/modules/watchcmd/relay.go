package watchcmd

import (
	"context"
	"io"

	"github.com/ShizukaJiku/gitsi/internal/hubclient"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/opsrelay"
	"github.com/ShizukaJiku/gitsi/internal/proto"
	"github.com/ShizukaJiku/gitsi/internal/transport"
)

// startRelay keeps, while watch runs, the session that carries the edge's quick hub operations and the one that carries the short
// sessions of commands (the mailbox, the greeting), so that a command does not start an ssh of its own (opsrelay, D35). They are
// their own connections: the one of the notices keeps doing what it did. Without them, or with a hub that lacks them, every
// command goes through ssh as before.
func (s *session) startRelay(ctx context.Context, env *module.Env, reroute *rerouter) {
	dir, err := opsrelay.DefaultDir()
	if err != nil || env.Transport == nil {
		return
	}
	r := &opsrelay.Relay{Dir: dir, Hub: opsrelay.HubID(env.Config.Hub), Logf: env.Debugf,
		Dial: reroute.track(func(ctx context.Context) (io.ReadWriter, func(), error) {
			conn, err := dialNeeding(ctx, env.Transport, opsrelay.Cap, opsrelay.ErrNoOps)
			if err != nil {
				return nil, nil, err
			}
			return conn.RW, func() { conn.Close() }, nil
		})}
	// leaving the tunnel, the carrier ends after the sessions it carries: a command already greeted cannot go back to ssh
	r.Link = reroute.drained(func(ctx context.Context) (io.ReadWriter, func(), error) {
		conn, err := dialNeeding(ctx, env.Transport, opsrelay.SessionCap, opsrelay.ErrNoSessions)
		if err != nil {
			return nil, nil, err
		}
		if err := proto.WriteJSON(conn.RW, proto.KindSession, struct{}{}); err != nil {
			conn.Close()
			return nil, nil, err
		}
		return conn.RW, func() { conn.Close() }, nil
	}, r.Drain)
	s.background(func() { // close waits for it: it takes its files back when it ends
		if err := r.Run(ctx); err != nil {
			env.Debugf("operations relay not started: %v", err)
		}
	})
}

// dialNeeding opens a session with the hub asking for need (and more) and closes it with missing when the hub lacks need.
func dialNeeding(ctx context.Context, tr transport.Transport, need string, missing error, more ...string) (*hubclient.Conn, error) {
	conn, err := hubclient.Dial(ctx, tr, append([]string{need}, more...)...)
	if err != nil {
		return nil, err
	}
	if !conn.Has(need) {
		conn.Close()
		return nil, missing
	}
	return conn, nil
}
