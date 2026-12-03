//go:build !windows && !plan9

package datadir

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// indexInUse reports whether another process holds the Badger lock on dir.
// Badger takes an exclusive flock on the directory itself, so a non-blocking
// attempt fails while a server is running.
func indexInUse(dir string) bool {
	f, err := os.Open(dir)
	if err != nil {
		return false
	}
	defer f.Close()
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EAGAIN)
	}
	_ = unix.Flock(int(f.Fd()), unix.LOCK_UN)
	return false
}
