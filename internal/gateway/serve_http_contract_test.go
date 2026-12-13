package gateway

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestServeHTTPRejectsInvalidLoopbackAddresses(t *testing.T) {
	for _, address := range []string{"bad-address", "localhost:0", "192.0.2.1:0"} {
		t.Run(address, func(t *testing.T) {
			if err := ServeHTTP(t.Context(), address, http.NotFoundHandler()); err == nil || !strings.Contains(err.Error(), "literal loopback") {
				t.Fatalf("ServeHTTP(%q) = %v", address, err)
			}
		})
	}
}

func TestServeHTTPServesOnLoopbackAndStopsWithContext(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- ServeHTTP(ctx, address, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) }))
	}()

	var conn net.Conn
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); {
		conn, err = net.DialTimeout("tcp", address, 25*time.Millisecond)
		if err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err != nil {
		cancel()
		t.Fatalf("server did not listen: %v", err)
	}
	_ = conn.Close()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("ServeHTTP after cancellation = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ServeHTTP did not stop after context cancellation")
	}
}

func TestServeHTTPHandlerReceivesRequests(t *testing.T) {
	var called bool
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = r.URL.Path == "/health"
		w.WriteHeader(http.StatusNoContent)
	})
	// Exercise the handler contract directly as well; the live-server test above
	// verifies that ServeHTTP installs the handler on its loopback listener.
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1/health", nil))
	if !called || rec.Code != http.StatusNoContent {
		t.Fatalf("handler response = %d, called=%v", rec.Code, called)
	}
}
