package gateway

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// logEntry is one line of connections.log: a connection opened or closed, or a configuration event.
type logEntry struct {
	ID            string    `json:"connection_id"`
	Event         string    `json:"event"`
	Listener      string    `json:"listener,omitempty"`
	Consumer      string    `json:"consumer,omitempty"`
	Destination   string    `json:"destination,omitempty"`
	Profile       string    `json:"profile,omitempty"`
	Revision      uint64    `json:"revision,omitempty"`
	RouteRevision uint64    `json:"route_revision,omitempty"`
	Result        string    `json:"result,omitempty"`
	At            time.Time `json:"at"`
	Duration      int64     `json:"duration_ms,omitempty"`
}

// history is the gateway's record of connections: the active ones, how their data flows, and connections.log. It has its own
// lock, apart from the routing state: recording a connection never waits for a configuration change, and routes and listeners
// still change together under the runtime's lock.
type history struct {
	directory string
	mu        sync.Mutex
	active    map[string]logEntry
	flows     map[string]*stream // the stream of each tracked connection that crosses the SSH session
}

func newHistory(directory string) *history {
	return &history{directory: directory, active: map[string]logEntry{}, flows: map[string]*stream{}}
}

// track records a connection as opened and returns the function that records how it closed.
func (h *history) track(event logEntry) func(string) {
	event.At, event.Event = time.Now().UTC(), "opened"
	h.mu.Lock()
	h.active[event.ID] = event
	h.mu.Unlock()
	h.record(event)
	return func(result string) {
		h.mu.Lock()
		delete(h.active, event.ID)
		delete(h.flows, event.ID)
		h.mu.Unlock()
		event.Event, event.Result, event.Duration = "closed", result, time.Since(event.At).Milliseconds()
		event.At = time.Now().UTC()
		h.record(event)
	}
}

// attach links a tracked connection to its stream, so connection list can tell how its data flows.
func (h *history) attach(id string, s *stream) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.active[id]; ok {
		h.flows[id] = s
	}
}

// connectionView is an active connection and, when it crosses the SSH session, how its data flows.
type connectionView struct {
	logEntry
	Flow *flowState `json:"flow,omitempty"`
}

func (h *history) list() map[string]connectionView {
	h.mu.Lock()
	defer h.mu.Unlock()
	views := make(map[string]connectionView, len(h.active))
	for id, entry := range h.active {
		view := connectionView{logEntry: entry}
		if s := h.flows[id]; s != nil {
			f := s.flow()
			view.Flow = &f
		}
		views[id] = view
	}
	return views
}

func (h *history) record(event logEntry) { appendLog(h.directory, event) }

// ReadLog is readHistory for when the gateway is not running: the history is a file, so it is read without the process.
func ReadLog(directory, id string) any { return readHistory(directory, id) }

// readHistory returns the last 512 events of connections.log (and its previous file), only those of connection id when it is
// given. The file is the history: the build proxy records its connections there from another process.
func readHistory(directory, id string) []logEntry {
	entries := make([]logEntry, 0)
	for _, suffix := range []string{".1", ""} {
		raw, err := os.ReadFile(filepath.Join(directory, "connections.log"+suffix))
		if err != nil {
			continue
		}
		if len(raw) > 2<<20 {
			raw = raw[len(raw)-(2<<20):]
		}
		for _, line := range bytes.Split(raw, []byte{'\n'}) {
			var e logEntry
			if json.Unmarshal(line, &e) == nil && (id == "" || e.ID == id) {
				entries = append(entries, e)
			}
		}
	}
	if len(entries) > 512 {
		entries = entries[len(entries)-512:]
	}
	return entries
}

// logConnection records a connection that no runtime tracks (the build proxy's) in the gateway's file.
func logConnection(directory string, event logEntry) func(string) {
	event.At, event.Event = time.Now().UTC(), "opened"
	appendLog(directory, event)
	return func(result string) {
		event.Event, event.Result, event.Duration = "closed", result, time.Since(event.At).Milliseconds()
		event.At = time.Now().UTC()
		appendLog(directory, event)
	}
}

var logFile sync.Mutex

func appendLog(directory string, event logEntry) {
	logFile.Lock()
	defer logFile.Unlock()
	path := filepath.Join(directory, "connections.log")
	if stat, err := os.Stat(path); err == nil && stat.Size() >= 1<<20 {
		_ = os.Rename(path, path+".1") // Windows: not while another process reads it; the next event tries again
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err == nil {
		_ = json.NewEncoder(f).Encode(event)
		_ = f.Close()
	}
}
