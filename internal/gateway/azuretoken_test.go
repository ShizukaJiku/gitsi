package gateway

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func TestTokenEndpointAnswersTheManagedIdentityProtocol(t *testing.T) {
	var scope string
	h := TokenHandler(func(_ context.Context, s string) (string, time.Time, error) {
		scope = s
		return "tok", time.Unix(2000000000, 0), nil
	})
	get := func(query, header string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/msi/token?"+query, nil)
		if header != "" {
			req.Header.Set("X-IDENTITY-HEADER", header)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	ok := get("api-version=2019-08-01&resource=https%3A%2F%2Fossrdbms-aad.database.windows.net", TokenHeader)
	if ok.Code != 200 || scope != "https://ossrdbms-aad.database.windows.net/.default" ||
		!strings.Contains(ok.Body.String(), `"access_token":"tok"`) || !strings.Contains(ok.Body.String(), `"expires_on":"2000000000"`) {
		t.Fatalf("%d %s (scope %q)", ok.Code, ok.Body, scope)
	}
	for _, bad := range []struct{ query, header string }{
		{"resource=https%3A%2F%2Fx.example", ""}, {"resource=https%3A%2F%2Fx.example", "other"},
		{"resource=file%3A%2F%2F%2Fetc", TokenHeader}, {"resource=https%3A%2F%2Fx.example%2Fa%3Fb", TokenHeader}, {"", TokenHeader},
	} {
		if rec := get(bad.query, bad.header); rec.Code != 400 {
			t.Errorf("%+v answered %d", bad, rec.Code)
		}
	}
	failing := TokenHandler(func(context.Context, string) (string, time.Time, error) {
		return "", time.Time{}, errors.New("run azd auth login")
	})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/?resource=https%3A%2F%2Fx.example", nil)
	req.Header.Set("X-IDENTITY-HEADER", TokenHeader)
	failing.ServeHTTP(rec, req)
	if rec.Code != 502 || !strings.Contains(rec.Body.String(), "azd auth login") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestTokenEndpointOnlyListensOnLoopback(t *testing.T) {
	if err := ServeHTTP(t.Context(), "0.0.0.0:0", nil); err == nil {
		t.Fatal("a non-loopback address must be refused")
	}
}

func TestAzdTokenParsesRepliesAndReportsCommandErrors(t *testing.T) {
	original := runAzd
	t.Cleanup(func() { runAzd = original })
	var gotArgs []string
	runAzd = func(ctx context.Context, args ...string) ([]byte, error) {
		gotArgs = append([]string(nil), args...)
		if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > 31*time.Second {
			t.Fatalf("azd command is not bounded: %v, %v", deadline, ok)
		}
		return []byte(`{"token":"access","expiresOn":"2030-01-02T03:04:05Z"}`), nil
	}
	token, expires, err := AzdToken(t.Context(), "https://resource.example")
	if err != nil || token != "access" || !expires.Equal(time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)) {
		t.Fatalf("AzdToken = %q, %v, %v", token, expires, err)
	}
	if strings.Join(gotArgs, " ") != "auth token --output json --scope https://resource.example" {
		t.Fatalf("azd arguments = %q", gotArgs)
	}
	for _, reply := range []string{"not json", `{"expiresOn":"2030-01-02T03:04:05Z"}`, `{"token":"x","expiresOn":"bad"}`} {
		runAzd = func(context.Context, ...string) ([]byte, error) { return []byte(reply), nil }
		got, expiry, err := AzdToken(t.Context(), "")
		if err != nil {
			if got != "" || !expiry.IsZero() {
				t.Fatalf("invalid reply leaked partial result: %q %v %v", got, expiry, err)
			}
			continue
		}
		if got != "x" || time.Until(expiry) < 29*time.Minute || time.Until(expiry) > 31*time.Minute {
			t.Fatalf("unknown expiry fallback = %q, %v", got, expiry)
		}
	}
	runAzd = func(context.Context, ...string) ([]byte, error) { return nil, errors.New("azd missing") }
	if _, _, err := AzdToken(t.Context(), ""); err == nil || !strings.Contains(err.Error(), "azd auth login") {
		t.Fatalf("command error = %v", err)
	}
}

func TestCommandHandlerReturnsStdoutWithoutAShell(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// the test binary prints its usage-less version flag output; any successful command works, so use -test.list
	h := CommandHandler([]string{self, "-test.list", "NoSuchTestAnywhere"})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	rec = httptest.NewRecorder()
	CommandHandler([]string{"gitsi-no-such-command"}).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != 502 {
		t.Fatalf("a failing command answered %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/", nil))
	if rec.Code != 400 {
		t.Fatalf("POST answered %d", rec.Code)
	}
}
