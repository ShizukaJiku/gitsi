package gateway

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strconv"
	"strings"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/winps"
)

// errOtherGateway is a gateway of gitsi that answers at the control address and is not the one of this machine's directory.
var errOtherGateway = errors.New("another gateway of gitsi answers there and does not accept this one's control.key (a devstack's container, maybe: docker ps)")

// portTaken explains why bind could not be listened on, when something else holds it.
func portTaken(ctx context.Context, o Options, bind string, cause error) error {
	conn, err := net.DialTimeout("tcp", bind, time.Second)
	if err != nil {
		return cause // nothing answers there: the cause is another one
	}
	conn.Close()
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	o.Control = bind
	if _, err := localKey(o.Directory, true); err != nil { // the first start has none yet, and Call needs one to ask
		return cause
	}
	_, err = Call(ctx, o, Command{Verb: "status"})
	switch {
	case err == nil:
		return errors.New("the gateway already runs on this machine: gitsi gateway status")
	case errors.Is(err, errOtherGateway):
		err = fmt.Errorf("%s: %w. The edges reach only one gateway of a hub: use that one, or stop it before starting this one", bind, errOtherGateway)
	default:
		err = fmt.Errorf("%s is in use by %s", bind, portOwner(bind))
	}
	if free := nextFree(bind); free != "" && o.Listen == "" {
		err = fmt.Errorf("%w. To run this one on another port, set GITSI_GATEWAY_CONTROL=%s for your user and open a new terminal; on a hub every edge then reaches this one", err, free)
	}
	return err
}

// nextFree is the next address after bind that nothing listens on, "" when the next ones are all taken.
func nextFree(bind string) string {
	host, p, err := net.SplitHostPort(bind)
	port, perr := strconv.Atoi(p)
	if err != nil || perr != nil {
		return ""
	}
	for next := port + 1; next <= min(port+20, 65535); next++ {
		address := net.JoinHostPort(host, strconv.Itoa(next))
		if l, err := net.Listen("tcp", address); err == nil {
			l.Close()
			return address
		}
	}
	return ""
}

// portOwner names the program that listens on address, as Windows knows it.
func portOwner(address string) string {
	_, port, _ := net.SplitHostPort(address)
	if _, err := strconv.Atoi(port); err == nil && goruntime.GOOS == "windows" {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		out, err := winps.Command(ctx, "-NoProfile", "-NonInteractive", "-Command",
			"(Get-Process -Id (Get-NetTCPConnection -State Listen -LocalPort "+port+").OwningProcess | Select-Object -First 1).ProcessName").Output()
		if name := strings.TrimSpace(string(out)); err == nil && name != "" && !strings.ContainsAny(name, "\r\n") {
			return name
		}
	}
	return "another program"
}

// Offline runs an edge command on the saved state of a gateway that is not running: its trust is a file, which it reads when it
// starts.
func Offline(o Options, cmd Command) (any, error) {
	if cmd.Verb != "edge" {
		return nil, ErrNotRunning
	}
	if err := os.MkdirAll(o.Directory, 0o700); err != nil {
		return nil, err
	}
	r := &runtime{opts: o, path: filepath.Join(o.Directory, "state.json"), history: newHistory(o.Directory)}
	var err error
	if r.state, err = loadState(r.path); err != nil {
		return nil, err
	}
	return r.perform(cmd)
}
