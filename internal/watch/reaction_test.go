package watch

import "testing"

// What a paired edge declares ends up in the hub's files: a reaction is a name like any other.
func TestWatchRefusesAnInvalidReaction(t *testing.T) {
	req := Request{Edge: "laptop", User: "dev", Reactions: []string{"report"}}
	if err := req.validate(); err != nil {
		t.Fatal(err)
	}
	req.Reactions = []string{"../x"}
	if req.validate() == nil {
		t.Fatal("accepted")
	}
}
