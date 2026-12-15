package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRunCreatesKeysWithoutOverwriting(t *testing.T) {
	dir := t.TempDir()
	private := filepath.Join(dir, "recipient.key")
	public := filepath.Join(dir, "recipient.pub")
	if err := run(private, public); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(private)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("private key mode: %v, %v", info, err)
	}
	if err := run(private, public); err == nil {
		t.Fatal("overwriting existing keys must fail")
	}
	other := filepath.Join(dir, "other.key")
	if err := run(other, public); err == nil {
		t.Fatal("overwriting existing public key must fail")
	}
	if _, err := os.Stat(other); !os.IsNotExist(err) {
		t.Fatalf("partial private key remains: %v", err)
	}
}
