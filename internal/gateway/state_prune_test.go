package gateway

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"
)

// Old revisions go, and what the edge offers is what it would offer with all of them: a value still authorized stays, and one
// withdrawn by a deletion or a change of consumer never comes back because the revision that withdrew it was dropped.
func TestOldRevisionsGoWithoutChangingWhatIsOffered(t *testing.T) {
	random := rand.New(rand.NewPCG(1, 2))
	names := []string{"steady", "db", "mail"}
	s, all := state{Trusted: map[string]string{}}, map[uint64]configuration{}
	cfg := empty()
	cfg.Targets["steady"] = target{Address: "192.0.2.9:1", Consumer: "web"}
	for range 3000 { // most change nothing here, so what a target needs is often older than the last 50
		if name := names[1+random.IntN(2)]; random.IntN(150) == 0 {
			delete(cfg.Targets, name)
		} else if random.IntN(40) == 0 {
			cfg.Targets[name] = target{Address: fmt.Sprintf("192.0.2.%d:1", 1+random.IntN(3)), Consumer: []string{"web", "web", "web", "api"}[random.IntN(4)]}
		}
		s = s.publish(copyConfig(cfg))
		all[s.Current] = copyConfig(cfg)
		r := &runtime{state: s}
		for _, name := range names {
			current, want := cfg.Targets[name], []uint64(nil)
			for rev := s.Current; rev > 0; rev-- {
				dest := all[rev].Targets[name]
				if dest.Address == "" || dest.Consumer != current.Consumer {
					break
				}
				if dest != all[rev-1].Targets[name] {
					want = append(want, rev)
				}
			}
			slices.Reverse(want)
			if got := r.offer(name).Revisions; !slices.Equal(got, want) {
				t.Fatalf("revision %d, %s: offers %v, want %v", s.Current, name, got, want)
			}
			for _, rev := range want {
				if dest, err := r.resolveTarget(openRequest{ID: "c1", Target: name, Consumer: current.Consumer, Revision: rev}); err != nil || dest != all[rev].Targets[name] {
					t.Fatalf("a route pinned to %s revision %d: %v %v", name, rev, dest, err)
				}
			}
		}
	}
	if len(s.History) > 120 {
		t.Errorf("%d of 3000 revisions kept", len(s.History))
	}
	for rev := s.Current - 40; rev <= s.Current; rev++ {
		if _, ok := s.History[rev]; !ok {
			t.Errorf("revision %d is recent and is gone", rev)
		}
	}
}
