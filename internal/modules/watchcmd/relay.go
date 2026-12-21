package watchcmd

import (
	"context"
	"io"

	"github.com/ShizukaJiku/gitsi/internal/hubclient"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/opsrelay"
	"github.com/ShizukaJiku/gitsi/internal/proto"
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
			conn, err := hubclient.Dial(ctx, env.Transport, opsrelay.Cap)
			if err != nil {
				return nil, nil, err
			}
			if !conn.Has(opsrelay.Cap) {
				conn.Close()
				return nil, nil, opsrelay.ErrNoOps
			}
			return conn.RW, func() { conn.Close() }, nil
		}),
		Link: reroute.track(func(ctx context.Context) (io.ReadWriter, func(), error) {
			conn, err := hubclient.Dial(ctx, env.Transport, opsrelay.SessionCap)
			if err != nil {
				return nil, nil, err
			}
			if !conn.Has(opsrelay.SessionCap) {
				conn.Close()
				return nil, nil, opsrelay.ErrNoSessions
			}
			if err := proto.WriteJSON(conn.RW, proto.KindSession, struct{}{}); err != nil {
				conn.Close()
				return nil, nil, err
			}
			return conn.RW, func() { conn.Close() }, nil
		})}
	go func() {
		if err := r.Run(ctx); err != nil {
			env.Debugf("operations relay not started: %v", err)
		}
	}()
}
