package bridge

import (
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
)

func TestURL(t *testing.T) {
	cfg := config.Default()
	if got := URL(cfg, "C:/Users/user/repos/", "x"); got != "gitsi-hub:C:/Users/user/repos/x.git" {
		t.Fatal(got)
	}
}
