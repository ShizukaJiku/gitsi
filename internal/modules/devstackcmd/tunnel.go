package devstackcmd

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/transport"
)

// freeLoopbackPort is want when nothing listens on it here, else a free port the system picks.
func freeLoopbackPort(want int) (int, error) {
	for _, port := range []int{want, 0} {
		l, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
		if err == nil {
			defer l.Close()
			return l.Addr().(*net.TCPAddr).Port, nil
		}
	}
	return 0, fmt.Errorf("no free loopback port for the debugger tunnel")
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// tunnelGrace is how long a first tunnel must live for its end to count as a drop and not as a failure to open it.
var tunnelGrace = 5 * time.Second

// holdTunnel keeps 127.0.0.1:local -> hub:remote open until ctx ends. A tunnel that drops is reopened after growing waits and
// the user is told, so the IDE only has to reconnect; one that never worked is an error (the hub may refuse forwarding).
func holdTunnel(ctx context.Context, tr transport.Transport, local, remote int, say func(string, ...any), sleep func(context.Context, time.Duration) bool) error {
	wait := time.Second
	for attempt := 0; ; attempt++ {
		started := time.Now()
		t, err := tr.Forward(ctx, []transport.Forward{{LocalPort: local, RemotePort: remote}})
		if err == nil {
			done := make(chan error, 1)
			go func() { done <- t.Wait() }()
			select {
			case <-ctx.Done():
				_ = t.Close()
				<-done
				return nil
			case err = <-done:
			}
			if td, ok := t.(transport.TunnelDiagnostics); ok && err != nil {
				if fe := td.Fault(); fe != nil {
					err = fe
				}
			}
		}
		if ctx.Err() != nil {
			return nil
		}
		if attempt == 0 && time.Since(started) < tunnelGrace {
			return fmt.Errorf("could not open the tunnel to the debugger: %v (did the hub refuse forwarding?)", err)
		}
		if time.Since(started) > time.Minute {
			wait = time.Second
		}
		if err == nil {
			err = fmt.Errorf("ssh ended")
		}
		say("The tunnel to the debugger was lost (%v); reconnecting in %s", err, wait)
		if !sleep(ctx, wait) {
			return nil
		}
		wait = min(wait*2, 30*time.Second)
	}
}
