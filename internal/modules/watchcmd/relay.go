package watchcmd

import (
	"context"
	"errors"
	"io"

	"github.com/ShizukaJiku/gitsi/internal/hubclient"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/opsrelay"
)

var errNoOps = errors.New("the hub's gitsi does not serve operations over a session (it is older than 2.0)")

// startRelay keeps, while watch runs, the session that carries the edge's quick hub operations, so that a command does not start
// an ssh of its own (opsrelay, S1). It is its own connection: the one of the notices keeps doing what it did. Without the
// session, or with a hub that lacks it, every command goes through ssh as before.
func (s *session) startRelay(ctx context.Context, env *module.Env) {
	dir, err := opsrelay.DefaultDir()
	if err != nil || env.Transport == nil {
		return
	}
	r := &opsrelay.Relay{Dir: dir, Hub: opsrelay.HubID(env.Config.Hub), Logf: env.Debugf,
		Dial: func(ctx context.Context) (io.ReadWriter, func(), error) {
			conn, err := hubclient.Dial(ctx, env.Transport, opsrelay.Cap)
			if err != nil {
				return nil, nil, err
			}
			if !conn.Has(opsrelay.Cap) {
				conn.Close()
				return nil, nil, errNoOps
			}
			return conn.RW, func() { conn.Close() }, nil
		}}
	go func() {
		if err := r.Run(ctx); err != nil {
			env.Debugf("operations relay not started: %v", err)
		}
	}()
}
