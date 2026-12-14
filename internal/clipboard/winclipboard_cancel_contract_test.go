//go:build windows

package clipboard

import (
	"context"
	"errors"
	"testing"
)

func TestWinClipboardCancellationReturnsBeforeOpeningClipboard(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	called := false
	err := winClipboard(ctx, false, func() error {
		called = true
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("winClipboard error = %v", err)
	}
	if called {
		t.Fatal("clipboard action ran after cancellation")
	}
}
