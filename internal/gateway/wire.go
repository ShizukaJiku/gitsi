package gateway

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/proto"
)

// Capability identifies the opt-in TCP feature in the existing SSH handshake.
const Capability = "gateway-tcp-v2"

const openTimeout = 15 * time.Second

// Command describes a CLI operation sent over the private local control connection.
type Command struct {
	Verb      string                       `json:"verb"`
	Action    string                       `json:"action,omitempty"`
	Name      string                       `json:"name,omitempty"`
	Profile   string                       `json:"profile,omitempty"`
	Address   string                       `json:"address,omitempty"`
	Edge      string                       `json:"edge,omitempty"`
	Target    string                       `json:"target,omitempty"`
	Network   string                       `json:"network,omitempty"`
	Consumer  string                       `json:"consumer,omitempty"`
	Token     string                       `json:"token,omitempty"`
	PublicKey string                       `json:"public_key,omitempty"`
	Port      int                          `json:"port,omitempty"`
	EdgeOnly  bool                         `json:"edge_only,omitempty"`
	Revision  uint64                       `json:"revision,omitempty"`
	Before    map[string]*DevstackListener `json:"before,omitempty"`
	After     map[string]*DevstackListener `json:"after,omitempty"`
	Retired   map[string]uint64            `json:"retired,omitempty"`
	Targets   map[string]string            `json:"targets,omitempty"`
	Check     *ProbeCheck                  `json:"check,omitempty"`
}

// ProbeCheck is an optional application-protocol check a devstack probe runs over the stream it opens to the edge: it proves
// the whole consumer path carries the protocol, not just that the TCP connection opens. Send and the Expect prefixes are the
// raw bytes already resolved by the caller (the gateway holds no per-protocol knowledge).
type ProbeCheck struct {
	TLS     bool     `json:"tls,omitempty"`
	TLSName string   `json:"tls_name,omitempty"`
	Send    []byte   `json:"send,omitempty"`
	Expect  []string `json:"expect,omitempty"`
}

type openRequest struct {
	ID       string `json:"id"`
	Target   string `json:"target"`
	Revision uint64 `json:"revision"`
	Consumer string `json:"consumer"`
	Probe    bool   `json:"probe,omitempty"`
}

type message struct {
	Stream     uint32   `json:"stream,omitempty"`
	Bytes      int      `json:"bytes,omitempty"`
	References []string `json:"references,omitempty"`
	Hosts      []string `json:"hosts,omitempty"`
	Edge       string   `json:"edge,omitempty"` // the edge offering a build proxy, as user@machine

	Type    string           `json:"type"`
	ID      string           `json:"id,omitempty"`
	Key     string           `json:"key,omitempty"`
	Failure string           `json:"error,omitempty"`
	Catalog map[string]offer `json:"catalog,omitempty"`
	Open    *openRequest     `json:"open,omitempty"`
	Command *Command         `json:"command,omitempty"`
	Data    json.RawMessage  `json:"data,omitempty"`
}

type offer struct {
	Consumer  string   `json:"consumer"`
	Revisions []uint64 `json:"revisions"`
}

func write(w io.Writer, m message) error { return proto.WriteJSON(w, proto.KindGateway, m) }

func read(r io.Reader) (message, error) {
	var m message
	f, err := proto.Expect(r, proto.KindGateway)
	if err != nil {
		return m, err
	}
	if len(f.Payload) > 512<<10 {
		return m, errors.New("gateway control frame too large")
	}
	return m, json.Unmarshal(f.Payload, &m)
}

func hash(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

func equal(a, b string) bool {
	return a != "" && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func readKey(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, 513))
	if err != nil {
		return "", err
	}
	value := strings.TrimSpace(string(data))
	if len(value) < 32 || len(data) > 512 || strings.ContainsAny(value, "\r\n") {
		return "", fmt.Errorf("%s must contain a single secret of at least 32 characters", path)
	}
	return value, nil
}

// ReadToken loads the caller's edge token without including its value in errors.
func ReadToken(path string) (string, error) {
	if path == "" {
		return "", errors.New("provide -token-file with the edge's secret")
	}
	return readKey(path)
}

func localKey(dir string, create bool) (string, error) {
	path := filepath.Join(dir, "control.key")
	key, err := readKey(path)
	if !create || !errors.Is(err, os.ErrNotExist) {
		return key, err
	}
	key = rand.Text() + rand.Text() + rand.Text()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if errors.Is(err, os.ErrExist) { // another process creates it right now
		for i := 0; ; i++ {
			if key, err := readKey(path); err == nil || i == 20 {
				return key, err
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	if err != nil {
		return "", err
	}
	_, writeErr := io.WriteString(f, key+"\n")
	closeErr := f.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		_ = os.Remove(path) // cut short it would be taken for a key
		return "", err
	}
	return key, nil
}

// wrongKey is what a gateway answers to a command that does not carry its control.key.
const wrongKey = "gateway control authentication failed"

// ErrNotRunning is a gateway that is not running on this machine: a state, which status reports, not a failure.
var ErrNotRunning = errors.New("the gateway is not running on this machine: start it with gitsi gateway up")

// Call invokes an authenticated CLI operation on the gateway running on this machine.
func Call(ctx context.Context, o Options, cmd Command) (json.RawMessage, error) {
	key, err := localKey(o.Directory, false)
	wait, keyless := 25*time.Second, errors.Is(err, os.ErrNotExist)
	if keyless { // it never ran from here, but another one may hold the port (a container's)
		key, wait = rand.Text()+rand.Text(), 3*time.Second
		cmd = Command{Verb: "status"} // whoever it is gets nothing of the command, which may carry a token
	} else if err != nil {
		return nil, fmt.Errorf("read gateway control key: %w", err)
	}
	conn, err := (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "tcp", o.Control)
	if err != nil {
		return nil, fmt.Errorf("%w (%v)", ErrNotRunning, err)
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	conn.SetDeadline(time.Now().Add(wait))
	if err := write(conn, message{Type: "admin", Key: key, Command: &cmd}); err != nil {
		return nil, err
	}
	result, err := read(conn)
	if err != nil {
		if ctx.Err() != nil {
			return nil, err
		}
		if keyless { // something else has the port, and there is no gateway here to start in its place yet
			return nil, ErrNotRunning
		}
		return nil, fmt.Errorf("%s: %w (%w)", o.Control, errNoGateway, err)
	}
	if result.Failure == wrongKey {
		return nil, fmt.Errorf("%s: %w", o.Control, errOtherGateway)
	}
	if result.Failure != "" {
		return nil, errors.New(result.Failure)
	}
	if result.Type != "result" {
		return nil, errors.New("invalid gateway result")
	}
	return result.Data, nil
}

// Absent says that err means that the gateway asked does not run: nothing listens there, or the gateway of someone else does.
func Absent(err error) bool { return errors.Is(err, ErrNotRunning) || errors.Is(err, errOtherGateway) }

// CheckSSHFrame separates the remote SSH bridge from private CLI control.
func CheckSSHFrame(frame proto.Frame) error {
	var first message
	if frame.Kind != proto.KindGateway || len(frame.Payload) > 4096 ||
		json.Unmarshal(frame.Payload, &first) != nil || first.Type != "register" {
		return errors.New("gateway SSH accepts edge registration only")
	}
	return nil
}
