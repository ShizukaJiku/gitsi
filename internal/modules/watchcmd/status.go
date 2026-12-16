package watchcmd

import (
	"context"
	"fmt"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/watch"
)

// Listening summarizes, on the hub, which edges listen to its notices, for `gitsi status`.
func Listening(_ context.Context, env *module.Env) (string, any, error) {
	es, err := watch.Edges(stateDir(env.Config), time.Now(), staleAfter)
	if err != nil {
		return "", nil, err
	}
	n := 0
	for _, e := range es {
		if e.Connected {
			n++
		}
	}
	data := map[string]int{"listening": n}
	switch n {
	case 0:
		return "no edge listening (on the edge: gitsi watch)", data, nil
	case 1:
		return "1 edge listening (gitsi edges)", data, nil
	}
	return fmt.Sprintf("%d edges listening (gitsi edges)", n), data, nil
}
