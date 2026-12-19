package gateway

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os/exec"
	goruntime "runtime"
	"strings"
	"testing"
)

// The container that asked learns why: the end of the command's error output, never its standard output.
func TestProviderFailureSaysWhy(t *testing.T) {
	argv := []string{"sh", "-c", "echo secret; echo not signed in >&2; exit 1"}
	if goruntime.GOOS == "windows" {
		argv = []string{"cmd.exe", "/d", "/c", "echo secret& echo not signed in 1>&2& exit /b 1"}
	}
	w := httptest.NewRecorder()
	CommandHandler(argv).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
	if w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), "not signed in") || strings.Contains(w.Body.String(), "secret") {
		t.Fatalf("%d %q", w.Code, w.Body)
	}
	old := runAzd
	defer func() { runAzd = old }()
	runAzd = func(context.Context, ...string) ([]byte, error) {
		return nil, &exec.ExitError{Stderr: []byte("ERROR: wrong \x1b[31msubscription\r\n")}
	}
	if _, _, err := AzdToken(context.Background(), ""); err == nil || !strings.Contains(err.Error(), "wrong [31msubscription") {
		t.Fatalf("%q", err)
	}
}
