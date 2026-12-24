package install

import (
	"context"
	"os"
	"time"
)

// checkEvery is how often a command that stays open looks at its own executable.
const checkEvery = 30 * time.Second

// Replaced returns a channel that closes once gitsi's executable is no longer the one this process started from, which is what
// `gitsi update` leaves behind. It never closes when the executable cannot be read.
func Replaced(ctx context.Context) <-chan struct{} {
	changed := make(chan struct{})
	self, err := os.Executable()
	if err != nil {
		return changed
	}
	if now, err := os.Stat(self); err == nil && started != nil && (now.Size() != started.Size() || !now.ModTime().Equal(started.ModTime())) {
		close(changed) // while this command was busy, before it asked
		return changed
	}
	go WatchBinary(ctx, self, checkEvery, func() { close(changed) })
	return changed
}

// started is the executable as it was when this process began (nil when it could not be read).
var started = func() os.FileInfo {
	self, err := os.Executable()
	if err != nil {
		return nil
	}
	st, err := os.Stat(self)
	if err != nil {
		return nil
	}
	return st
}()

// hashFile is FileSHA256, counted by tests.
var hashFile = FileSHA256

// WatchBinary calls changed once when the file at path is no longer the one it was on the first look. A cheap size and time
// comparison comes first and the hash only when they differ; an unreadable file is ignored, because a replacement in progress
// looks like that.
func WatchBinary(ctx context.Context, path string, every time.Duration, changed func()) {
	start, err := os.Stat(path)
	if err != nil {
		return
	}
	sum, err := hashFile(path)
	if err != nil {
		return
	}
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		now, err := os.Stat(path)
		if err != nil || now.Size() == start.Size() && now.ModTime().Equal(start.ModTime()) {
			continue
		}
		again, err := hashFile(path)
		if err != nil {
			continue
		}
		if again != sum {
			changed()
			return
		}
		start = now // the same content with another time or size on disk: not to be read again
	}
}
