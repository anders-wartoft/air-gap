//go:build !darwin && !linux

package configure

import (
	"errors"
	"io"
	"os"
)

func isInteractiveTerminal(*os.File) bool {
	return false
}

func readTerminalAnswer(*os.File, io.Writer) (string, error) {
	return "", errors.New("raw terminal input is unsupported on this platform")
}
