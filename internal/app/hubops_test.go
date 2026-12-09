package app

import (
	"regexp"
	"slices"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/policy"
)

// Every hub operation is named <area>.<verb> and needs either no feature or one the policy knows (docs/HUB-OPS.md); a typo in
// a feature would make CallHub refuse it on every edge.
func TestHubOpsAreNamedAndUseKnownFeatures(t *testing.T) {
	name := regexp.MustCompile(`^[a-z]+\.[a-z][a-z-]*$`)
	ops := hubOps(Modules())
	if len(ops) == 0 {
		t.Fatal("no hub operation declared")
	}
	for _, op := range ops {
		if !name.MatchString(op.Name) || op.Feature != "" && !slices.Contains(policy.All, op.Feature) {
			t.Errorf("%q: name or feature %q", op.Name, op.Feature)
		}
	}
}
