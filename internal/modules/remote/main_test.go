package remote

import (
	"os"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/testhome"
)

// No test in this package touches the user's real profile.
func TestMain(m *testing.M) {
	if len(os.Args) == 2 && os.Args[1] == "__job_worker" {
		os.Exit(JobWorker())
	}
	testhome.Run(m)
}
