package devstackcmd

import (
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestChooseOneRequiresExplicitSelectionWithoutTerminal(t *testing.T) {
	env := &module.Env{Stdin: strings.NewReader("1\n")}
	labels := []string{"shop/api (dev)", "shop/worker (dev)"}
	index, err := chooseOne(env, labels)
	if err == nil || !strings.Contains(err.Error(), "select --project and --service") ||
		!strings.Contains(err.Error(), strings.Join(labels, ", ")) {
		t.Fatalf("non-terminal selection = %d, %v", index, err)
	}
	if index != 0 {
		t.Fatalf("non-terminal input was consumed as selection %d", index)
	}

	env.JSON = true
	if _, err := chooseOne(env, labels); err == nil || !strings.Contains(err.Error(), "select --project and --service") {
		t.Fatalf("JSON selection should require explicit flags: %v", err)
	}
}
