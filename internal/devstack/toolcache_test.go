package devstack

import (
	"os"
	"testing"
	"time"
)

func TestToolChecksAreRememberedPerInstallationForADay(t *testing.T) {
	e := fixture(t)
	if err := os.MkdirAll(e.Work, 0o700); err != nil {
		t.Fatal(err)
	}
	key := toolCheckKey("mvn", "21", map[string]string{"JDK_21": "a"})
	if key == toolCheckKey("mvn", "21", map[string]string{"JDK_21": "b"}) {
		t.Fatal("another JDK must be checked again")
	}
	e.rememberTool(key)
	if _, known := e.toolChecks()[key]; !known {
		t.Fatal("a successful check was forgotten")
	}
	if err := os.WriteFile(e.Work+"/tools.json", []byte(`{"`+key+`":"`+time.Now().Add(-25*time.Hour).Format(time.RFC3339)+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, known := e.toolChecks()[key]; known {
		t.Fatal("a day-old check must be repeated")
	}
}
