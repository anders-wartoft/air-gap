//go:build darwin || linux

package configure

import (
	"errors"
	"fmt"
	"io"
	"os"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

func isInteractiveTerminal(in *os.File) bool {
	return term.IsTerminal(int(in.Fd()))
}

func readTerminalAnswer(in *os.File, out io.Writer) (answer string, resultErr error) {
	fd := int(in.Fd())
	state, err := term.MakeRaw(fd)
	if err != nil {
		return "", fmt.Errorf("enable terminal input mode: %w", err)
	}
	defer func() {
		if err := term.Restore(fd, state); err != nil {
			resultErr = errors.Join(resultErr, fmt.Errorf("restore terminal input mode: %w", err))
		}
	}()

	line := make([]byte, 0, 64)
	for {
		char, err := readTerminalByte(fd)
		if err != nil {
			return "", err
		}
		switch char {
		case '\r', '\n':
			if _, err := io.WriteString(out, "\r\n"); err != nil {
				return "", err
			}
			return string(line), nil
		case 0x03:
			return "", errors.New("interrupted by Ctrl-C")
		case 0x04:
			if _, err := io.WriteString(out, "\r\n"); err != nil {
				return "", err
			}
			if len(line) == 0 {
				return "", io.EOF
			}
			return string(line), nil
		case 0x08, 0x7f:
			if len(line) > 0 {
				_, size := utf8.DecodeLastRune(line)
				line = line[:len(line)-size]
				if _, err := io.WriteString(out, "\b \b"); err != nil {
					return "", err
				}
			}
		case 0x1b:
			ready, err := waitTerminalInput(fd, 40*time.Millisecond)
			if err != nil {
				return "", err
			}
			if !ready {
				if _, err := io.WriteString(out, "\r\n"); err != nil {
					return "", err
				}
				return "", errGoBack
			}
			next, err := readTerminalByte(fd)
			if err != nil {
				return "", err
			}
			if next == '[' || next == 'O' {
				if err := discardTerminalEscape(fd); err != nil {
					return "", err
				}
			}
		default:
			if char >= 0x20 {
				line = append(line, char)
				if _, err := out.Write([]byte{char}); err != nil {
					return "", err
				}
			}
		}
	}
}

func discardTerminalEscape(fd int) error {
	for range 32 {
		ready, err := waitTerminalInput(fd, 40*time.Millisecond)
		if err != nil || !ready {
			return err
		}
		char, err := readTerminalByte(fd)
		if err != nil {
			return err
		}
		if char >= 0x40 && char <= 0x7e {
			return nil
		}
	}
	return nil
}

func waitTerminalInput(fd int, timeout time.Duration) (bool, error) {
	fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
	milliseconds := int(timeout / time.Millisecond)
	for {
		n, err := unix.Poll(fds, milliseconds)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return false, fmt.Errorf("wait for terminal input: %w", err)
		}
		return n > 0 && fds[0].Revents&unix.POLLIN != 0, nil
	}
}

func readTerminalByte(fd int) (byte, error) {
	var data [1]byte
	for {
		n, err := unix.Read(fd, data[:])
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return 0, fmt.Errorf("read terminal input: %w", err)
		}
		if n == 0 {
			return 0, io.EOF
		}
		return data[0], nil
	}
}
