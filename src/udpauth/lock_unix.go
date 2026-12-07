//go:build unix

package udpauth

import (
	"os"
	"path/filepath"
	"syscall"
)

const lockFileName = ".udp-auth-imports.lock"

// lockDestination takes an exclusive advisory lock shared by all processes
// importing into dest.
func lockDestination(dest string) (func(), error) {
	f, err := os.OpenFile(filepath.Join(dest, lockFileName), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, err
	}
	return func() {
		syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
	}, nil
}
