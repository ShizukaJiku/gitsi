package devstackcmd

import (
	"io"
	"os"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/module"
)

// The null device is a character device, not a person: an agent or a scheduled task gets the options to use, not a question.
func TestChooseOneDoesNotAskTheNullDevice(t *testing.T) {
	null, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer null.Close()
	_, err = chooseOne(&module.Env{Stdin: null, Stderr: io.Discard}, []string{"shop/api", "shop/worker"})
	if err == nil || !strings.Contains(err.Error(), "select --project and --service") {
		t.Fatalf("%v", err)
	}
}
