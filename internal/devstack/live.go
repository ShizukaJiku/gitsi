package devstack

import (
	"fmt"
	"sort"
	"sync"
	"time"
)

// liveSet counts the pieces of one phase that run at the same time and says, for the row's live column, how far it is and
// which one has been waited for the longest, with the seconds it has taken so far.
type liveSet struct {
	mu     sync.Mutex
	total  int
	done   int
	active map[string]time.Time
	verb   string // what the finished ones did: "built", "ready"
}

func newLiveSet(total int, verb string) *liveSet {
	return &liveSet{total: total, verb: verb, active: map[string]time.Time{}}
}

func (l *liveSet) start(name string) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.active[name] = time.Now()
	return l.line()
}

func (l *liveSet) finish(name string) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, ok := l.active[name]; ok {
		delete(l.active, name)
		l.done++
	}
	return l.line()
}

// line is "Now: 5/40 built, waiting orders-api 74s +1". Called with l.mu held.
func (l *liveSet) line() string {
	names := make([]string, 0, len(l.active))
	for name := range l.active {
		names = append(names, name)
	}
	if len(names) == 0 {
		return fmt.Sprintf("Now: %d/%d %s", l.done, l.total, l.verb)
	}
	sort.Slice(names, func(i, j int) bool { return l.active[names[i]].Before(l.active[names[j]]) })
	text := fmt.Sprintf("Now: %d/%d %s, waiting %s %ds", l.done, l.total, l.verb, names[0], int(time.Since(l.active[names[0]]).Seconds()))
	if len(names) > 1 {
		text += fmt.Sprintf(" +%d", len(names)-1)
	}
	return text
}

// watch repeats the line every few seconds so the waited seconds keep moving; the returned function stops it.
func (l *liveSet) watch(report func(string)) (stop func()) {
	done := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		tick := time.NewTicker(2 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-done:
				return
			case <-tick.C:
				l.mu.Lock()
				text := l.line()
				l.mu.Unlock()
				report(text)
			}
		}
	}()
	return func() { close(done); <-finished }
}
