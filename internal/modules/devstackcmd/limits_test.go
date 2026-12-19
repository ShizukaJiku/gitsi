package devstackcmd

import (
	"strings"
	"testing"
)

func TestDebugRequestRepoLimit(t *testing.T) {
	for count, ok := range map[int]bool{16: true, 17: false} {
		a := debugArgs{Edge: "me@edge", Resolve: true, Repos: strings.Split(strings.Repeat("app ", count-1)+"app", " ")}
		if err := a.validate(); (err == nil) != ok {
			t.Errorf("%d repos: %v", count, err)
		}
	}
}
