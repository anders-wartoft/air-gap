package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunArguments(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct {
		args []string
		code int
	}{
		{[]string{"--bogus", dir}, 2},
		{[]string{dir, dir}, 2},
		{[]string{"--minimal", "--minimal", dir}, 2},
	} {
		var out, errOut bytes.Buffer
		if code := run(tc.args, strings.NewReader(""), &out, &errOut); code != tc.code {
			t.Errorf("%v: exit %d, want %d (%s)", tc.args, code, tc.code, errOut.String())
		}
	}
	var out bytes.Buffer
	if code := run([]string{"--help"}, strings.NewReader(""), &out, &out); code != 0 || !strings.Contains(out.String(), "--minimal") {
		t.Errorf("help: exit %d\n%s", code, out.String())
	}
}

func TestRunMinimalWritesOnlyDeviations(t *testing.T) {
	for _, args := range [][]string{{"--minimal", "DIR"}, {"DIR", "--minimal"}} {
		dir := t.TempDir()
		for i := range args {
			if args[i] == "DIR" {
				args[i] = dir
			}
		}
		var out, errOut bytes.Buffer
		// Enter for every prompt: every value is a default.
		if code := run(args, strings.NewReader(strings.Repeat("\n", 2000)), &out, &errOut); code != 0 {
			t.Fatalf("%v: exit %d: %s", args, code, errOut.String())
		}
		data, err := os.ReadFile(filepath.Join(dir, "dedup-1.env"))
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(string(data), "\n") {
			if line != "" && !strings.HasPrefix(line, "#") {
				t.Errorf("%v: default written in minimal mode: %s", args, line)
			}
		}
	}
}
