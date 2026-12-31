//go:build unix

package settings

import (
	"os"

	"golang.org/x/sys/unix"
)

// lockStateDir serializes read-modify-write cycles on config.yaml across
// processes by taking an exclusive flock on the state directory itself.
func lockStateDir(dir string) (func(), error) {
	f, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX); err != nil {
		_ = f.Close()
		return nil, err
	}
	return func() {
		_ = unix.Flock(int(f.Fd()), unix.LOCK_UN)
		_ = f.Close()
	}, nil
}
