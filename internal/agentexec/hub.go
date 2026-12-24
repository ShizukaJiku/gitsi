package agentexec

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/fault"
	"github.com/ShizukaJiku/gitsi/internal/fsx"
	"github.com/ShizukaJiku/gitsi/internal/gateway"
	"github.com/ShizukaJiku/gitsi/internal/ident"
	"github.com/ShizukaJiku/gitsi/internal/localauth"
	"github.com/ShizukaJiku/gitsi/internal/progress"
)

// authRole is what the session's endpoint proves to be to `agent run`.
const authRole = "agent"

// record is a live session's private file.
type record struct {
	Session
	Port int    `json:"port"`
	Key  string `json:"key"`
}

// DefaultDir is where this user's sessions are published.
func DefaultDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".gitsi", "agent"), nil
}

// Serve is the hub's side of a session: until it ends, whoever can read dir runs commands on the edge through it.
func Serve(ctx context.Context, dir string, s Session, link *gateway.Link) error {
	if !ident.Valid(s.Edge) { // it names a file on the hub
		return errors.New("invalid edge name")
	}
	s.OS, s.Arch, s.Cwd, s.Version = short(s.OS), short(s.Arch), short(s.Cwd), short(s.Version)
	s.Since = time.Now()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer ln.Close()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	rec := record{Session: s, Port: ln.Addr().(*net.TCPAddr).Port, Key: localauth.NewKey()}
	withdraw, err := publish(dir, rec)
	if err != nil {
		return err
	}
	defer withdraw()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go serveClient(ctx, conn, rec.Key, link)
		}
	}()
	return link.Serve(ctx, nil)
}

// short bounds and cleans what an edge says about itself.
func short(s string) string {
	s = strings.ReplaceAll(Printable(s), "\n", " ")
	if r := []rune(s); len(r) > 300 {
		return string(r[:300])
	}
	return s
}

// publish writes the session's file and returns what withdraws it. A newer session of the same edge replaces the file, and the older
// one then leaves it alone.
func publish(dir string, rec record) (func(), error) {
	data, err := json.Marshal(rec)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, rec.Edge+".json")
	if err := fsx.WriteFileAtomic(path, data, 0o600); err != nil {
		return nil, err
	}
	return func() { removeIf(path, data) }, nil
}

func removeIf(path string, data []byte) {
	if cur, err := os.ReadFile(path); err == nil && bytes.Equal(cur, data) {
		_ = os.Remove(path)
	}
}

// serveClient joins an authenticated connection to a new stream of the session.
func serveClient(ctx context.Context, conn net.Conn, key string, link *gateway.Link) {
	defer conn.Close()
	if ap, err := netip.ParseAddrPort(conn.RemoteAddr().String()); err != nil || !ap.Addr().IsLoopback() {
		return
	}
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	body, err := localauth.Receive(bufio.NewReader(conn), conn, key, authRole, maxRequest)
	if err != nil {
		return
	}
	_ = conn.SetDeadline(time.Time{})
	stream, err := link.Open(ctx, "run")
	if err != nil { // the edge runs a command only after it accepts the stream and reads the request
		_ = json.NewEncoder(conn).Encode(Event{Type: EventDone, Failure: FailUnreachable, Message: err.Error()})
		return
	}
	if _, err := stream.Write(append(body, '\n')); err != nil {
		stream.Close()
		return
	}
	_ = gateway.Relay(ctx, conn, stream)
}

// dial is a variable for tests.
var dial = net.DialTimeout

// live reads the published sessions, oldest first, and deletes the files of those whose port refuses the
// connection.
func live(dir string) ([]record, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []record
	for _, entry := range entries {
		if filepath.Ext(entry.Name()) != ".json" {
			continue // another process's temporary file
		}
		path := filepath.Join(dir, entry.Name())
		data, err := fsx.ReadFileRetry(path)
		if err != nil {
			continue // withdrawn meanwhile
		}
		var rec record
		if json.Unmarshal(data, &rec) == nil && ident.Valid(rec.Edge) {
			conn, err := dial("tcp", rec.address(), time.Second)
			if err == nil {
				conn.Close()
				out = append(out, rec)
				continue
			}
			var slow net.Error
			if errors.As(err, &slow) && slow.Timeout() {
				continue // a busy hub: the session may be alive, and it publishes its file only once
			}
		}
		removeIf(path, data)
	}
	slices.SortFunc(out, func(a, b record) int { return a.Since.Compare(b.Since) })
	return out, nil
}

func (r record) address() string { return net.JoinHostPort("127.0.0.1", strconv.Itoa(r.Port)) }

// List returns the edges with a session open, oldest first.
func List(dir string) ([]Session, error) {
	recs, err := live(dir)
	out := make([]Session, len(recs))
	for i, rec := range recs {
		out[i] = rec.Session
	}
	return out, err
}

// SeveralError means a command needs to say which edge it is for.
type SeveralError struct{ Edges []string }

func (e *SeveralError) Error() string {
	return "several edges have an agent session open: choose one with -edge (" + strings.Join(e.Edges, ", ") + ")"
}

// choose picks the session of edge, or the only one there is.
func choose(dir, edge string) (record, error) {
	recs, err := live(dir)
	if err != nil {
		return record{}, err
	}
	names := make([]string, len(recs))
	for i, rec := range recs {
		if names[i] = rec.Edge; strings.EqualFold(rec.Edge, edge) {
			return rec, nil
		}
	}
	switch {
	case len(recs) == 0:
		return record{}, fault.New(fault.Unreachable, "no edge has an agent session open", "on the edge: gitsi agent open")
	case edge != "":
		return record{}, fault.New(fault.Unreachable, fmt.Sprintf("the edge %q has no agent session open", edge),
			"on that edge: gitsi agent open. Open now: "+strings.Join(names, ", "))
	case len(recs) > 1:
		return record{}, &SeveralError{names}
	}
	return recs[0], nil
}

// Run runs a request on edge ("" when there is only one) and hands its output to on as it arrives. It returns the edge that took it
// and the last event, whose Failure says why the command did not end on its own. An error means that nothing ran. Cancelling ctx
// stops the command on the edge.
func Run(ctx context.Context, dir, edge string, req Request, on func(Event)) (string, Event, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return "", Event{}, err
	}
	if len(body) > maxRequest {
		return "", Event{}, fmt.Errorf("the command is too long (%s; at most %s): send it as a file", progress.Bytes(int64(len(body))), progress.Bytes(maxRequest))
	}
	rec, err := choose(dir, edge)
	if err != nil {
		return "", Event{}, err
	}
	gone := fault.New(fault.Unreachable, "the agent session of "+rec.Edge+" just ended", "on the edge: gitsi agent open")
	conn, err := (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "tcp", rec.address())
	if err != nil {
		return "", Event{}, gone
	}
	defer conn.Close()
	defer context.AfterFunc(ctx, func() { conn.Close() })()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	rd := bufio.NewReader(conn)
	if localauth.Send(rd, conn, rec.Key, authRole, body) != nil {
		return "", Event{}, gone
	}
	_ = conn.SetDeadline(time.Time{})
	for {
		var e Event
		if err := localauth.ReadLine(rd, &e, maxEvent); err != nil {
			message := "the session with the edge ended: the command may have run"
			if !errors.Is(err, io.EOF) && ctx.Err() == nil {
				message += " (" + err.Error() + ")"
			}
			return rec.Edge, Event{Type: EventDone, Failure: FailLost, Message: message}, nil
		}
		if e.Type == EventDone {
			if e.Failure == FailUnreachable {
				return "", Event{}, gone
			}
			return rec.Edge, e, nil
		}
		on(e)
	}
}
