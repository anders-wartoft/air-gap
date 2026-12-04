package downstream

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUDPSenderAuthenticationRejectsInvalidMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "downstream.properties")
	if err := os.WriteFile(path, []byte("udpSenderAuthentication=invalid\n"), 0600); err != nil {
		t.Fatal(err)
	}
	_, err := readConfigurationFile(path, defaultConfiguration(), false)
	if err == nil || !strings.Contains(err.Error(), "udpSenderAuthentication") {
		t.Fatalf("invalid UDP sender authentication mode must be rejected; got %v", err)
	}
}
