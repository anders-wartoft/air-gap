//go:build !unix

package udpauth

func lockDestination(dest string) (func(), error) {
	return nil, errLockUnsupported
}
