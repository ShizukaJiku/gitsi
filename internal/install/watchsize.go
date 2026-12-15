package install

import (
	"os"
	"time"
)

// WatchSize reports to cb the size a file reaches while it downloads (scp does not report its progress without a console). The
// returned function stops watching and waits for it to end: afterwards cb is never called again.
func WatchSize(path string, total int64, cb func(done, total int64)) (stop func()) {
	if cb == nil {
		return func() {}
	}
	quit, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(200 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-quit:
				return
			case <-t.C:
				if st, err := os.Stat(path); err == nil {
					cb(st.Size(), total)
				}
			}
		}
	}()
	return func() { close(quit); <-done }
}
