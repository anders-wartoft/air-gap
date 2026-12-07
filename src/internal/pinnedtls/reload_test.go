package pinnedtls

import (
	"os"
	"path/filepath"
	"testing"
)

func TestValidateReloadFileComments(t *testing.T) {
	for _, test := range []struct {
		name, contents string
		wantError      bool
	}{
		{"comments", "  # privateKeyFiles=\nid=tcp#1 # output\n", false},
		{"equals_only_in_comment", "invalid # ignored=value\n", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.properties")
			if err := os.WriteFile(path, []byte(test.contents), 0600); err != nil {
				t.Fatal(err)
			}
			err := ValidateReloadFile(path)
			if (err != nil) != test.wantError {
				t.Fatalf("ValidateReloadFile() = %v, want error=%t", err, test.wantError)
			}
		})
	}
}

func TestCheckReloadSettingsComparesNestedStructsWithMaps(t *testing.T) {
	type nested struct{ explicit map[string]bool }
	type config struct{ udpAuth nested }
	a := config{nested{map[string]bool{"udpAuthEnabled": true}}}
	if err := CheckReloadSettings(a, config{nested{map[string]bool{"udpAuthEnabled": true}}}); err != nil {
		t.Fatalf("equal nested settings: %v", err)
	}
	if err := CheckReloadSettings(a, config{nested{map[string]bool{}}}); err == nil {
		t.Fatal("changed nested settings must require a restart")
	}
}
