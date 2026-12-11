package gateway

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestTokenEndpointAnswersTheManagedIdentityProtocol(t *testing.T) {
	var scope string
	h := tokenHandler(func(_ context.Context, s string) (string, time.Time, error) {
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
	failing := tokenHandler(func(context.Context, string) (string, time.Time, error) {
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
	if err := ServeTokens(t.Context(), "0.0.0.0:0", nil); err == nil {
		t.Fatal("a non-loopback address must be refused")
	}
}
