//go:build airgap_logrotate_leak

package logging

import (
	"os"
	"runtime"
	"testing"
)

func TestLogRotationLeakControlRetainsDescriptorAfterGC(t *testing.T) {
	path := t.TempDir() + "/rotated.log"
	fd := func() uintptr {
		previous, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		fd := previous.Fd()
		if err := closeReplacedLogFile(previous); err != nil {
			previous.Close()
			t.Fatal(err)
		}
		return fd
	}()
	runtime.GC()
	runtime.GC()
	probe := os.NewFile(fd, path)
	if probe == nil {
		t.Fatal("negative control did not retain a valid descriptor")
	}
	defer probe.Close()
	if _, err := probe.WriteString("negative control must remain writable after GC"); err != nil {
		t.Fatalf("garbage collection closed the deliberately leaked log: %v", err)
	}
}
