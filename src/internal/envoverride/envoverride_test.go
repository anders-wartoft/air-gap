package envoverride

import (
	"os"
	"testing"
)

func TestLookup(t *testing.T) {
	const prefix = "AIRGAP_ENVTEST_"
	os.Unsetenv(prefix + "X")
	if _, ok := Lookup(prefix, "X"); ok {
		t.Fatal("unset variable reported")
	}
	t.Setenv(prefix+"X", "v")
	if v, ok := Lookup(prefix, "X"); !ok || v != "v" {
		t.Fatalf("got %q %v", v, ok)
	}
	t.Setenv(prefix+"X", "")
	if _, ok := Lookup(prefix, "X"); ok {
		t.Fatal("empty value overrides without the opt-in")
	}
	t.Setenv(prefix+"EMPTY_ENV_OVERRIDES", "true")
	if v, ok := Lookup(prefix, "X"); !ok || v != "" {
		t.Fatalf("opted-in empty value: %q %v", v, ok)
	}
	if !EmptyOverrides(prefix) {
		t.Fatal("EmptyOverrides")
	}
}
