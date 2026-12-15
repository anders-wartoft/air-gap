package main

import (
	"errors"
	"flag"
	"fmt"
	"os"

	"sitia.nu/airgap/src/udpauth"
)

func writeNew(path string, data []byte, mode os.FileMode) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	_, writeErr := f.Write(data)
	closeErr := f.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		if removeErr := os.Remove(path); removeErr != nil {
			return errors.Join(err, fmt.Errorf("remove incomplete key: %w", removeErr))
		}
		return err
	}
	return nil
}

func run(privatePath, publicPath string) error {
	if privatePath == "" || publicPath == "" || privatePath == publicPath {
		return errors.New("provide distinct -private and -public paths")
	}
	public, private, err := udpauth.GenerateHybridRecipientKeyPair()
	if err != nil {
		return err
	}
	if err := writeNew(privatePath, private, 0600); err != nil {
		return fmt.Errorf("write private key: %w", err)
	}
	if err := writeNew(publicPath, public, 0644); err != nil {
		if removeErr := os.Remove(privatePath); removeErr != nil {
			return errors.Join(fmt.Errorf("write public key: %w", err), fmt.Errorf("remove private key after failure: %w", removeErr))
		}
		return fmt.Errorf("write public key: %w", err)
	}
	return nil
}

func main() {
	privatePath := flag.String("private", "", "new private key file (keep on downstream)")
	publicPath := flag.String("public", "", "new public key file")
	flag.Parse()
	if err := run(*privatePath, *publicPath); err != nil {
		fmt.Fprintln(os.Stderr, "airgap-udp-hybrid-keygen:", err)
		os.Exit(1)
	}
	fmt.Fprintln(os.Stderr, "Experimental hybrid key generated; this profile has not been security-reviewed.")
}
