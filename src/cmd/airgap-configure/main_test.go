package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sitia.nu/airgap/src/configure"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "--check-config" {
		main()
		return
	}
	os.Exit(m.Run())
}

func writeValidConfigurations(t *testing.T, dir string) []string {
	t.Helper()
	loaded, err := configure.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	for component, values := range loaded.Values {
		for key, value := range map[string]string{
			"nic":              "lo",
			"targetIP":         "127.0.0.1",
			"bootstrapServers": "127.0.0.1:9092",
			"groupID":          "wizard-check",
		} {
			if configure.Find(component).Setting(key) != nil {
				values[key] = value
			}
		}
	}
	paths, err := configure.Write(dir, 1, loaded.Values, configure.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return paths
}

func TestRunArguments(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct {
		args []string
		code int
	}{
		{[]string{"--bogus", dir}, 2},
		{[]string{dir, dir}, 2},
		{[]string{"--minimal", "--minimal", dir}, 2},
		{[]string{"--check-config"}, 2},
		{[]string{"--check-config", "dedup", "dedup.env"}, 1},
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
		writeValidConfigurations(t, dir)
		for i := range args {
			if args[i] == "DIR" {
				args[i] = dir
			}
		}
		var out, errOut bytes.Buffer
		// Enter for every prompt: keep the valid loaded configuration.
		if code := run(args, strings.NewReader(strings.Repeat("\n", 2000)), &out, &errOut); code != 0 {
			t.Fatalf("%v: exit %d: %s", args, code, errOut.String())
		}
		data, err := os.ReadFile(filepath.Join(dir, "dedup-2.env"))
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

func TestSavedConfigurationsUseNativeChecksForBothFormats(t *testing.T) {
	dir := t.TempDir()
	paths := writeValidConfigurations(t, dir)
	t.Setenv("AIRGAP_UPSTREAM_ENCRYPTION", "true")
	t.Setenv("AIRGAP_CREATE_LIMIT", "invalid-inherited-value")
	var out bytes.Buffer
	if err := checkSavedConfigurations(paths, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if strings.Count(out.String(), "PASS: ") != 8 {
		t.Fatalf("both formats of all four components must pass:\n%s", out.String())
	}

	for component, invalid := range map[string]string{
		"upstream":   "nic=\n",
		"resend":     "targetPort=0\n",
		"downstream": "batchSize=513\n",
		"create":     "limit=invalid\n",
	} {
		file, err := os.OpenFile(filepath.Join(dir, component+"-1.properties"), os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		_, writeErr := file.WriteString("\n" + invalid)
		closeErr := file.Close()
		if writeErr != nil || closeErr != nil {
			t.Fatalf("write: %v; close: %v", writeErr, closeErr)
		}
	}
	out.Reset()
	err := checkSavedConfigurations(paths, &out)
	if err == nil {
		t.Fatalf("invalid parameters passed:\n%s", out.String())
	}
	for _, component := range []string{"upstream", "resend", "downstream", "create"} {
		if !strings.Contains(err.Error(), component+"-1.properties") {
			t.Errorf("%s failure not reported: %v", component, err)
		}
		if !strings.Contains(out.String(), "PASS: "+filepath.Join(dir, component+"-1.env")) {
			t.Errorf("%s environment file was not checked independently:\n%s", component, out.String())
		}
	}
	if !strings.Contains(out.String(), "Error in config batchSize. Illegal value: 513") {
		t.Fatalf("native validator diagnostics missing:\n%s", out.String())
	}
}

func TestSavedConfigurationRejectsInvalidEnvironmentValues(t *testing.T) {
	path := filepath.Join(t.TempDir(), "create-1.env")
	if err := os.WriteFile(path, []byte("AIRGAP_CREATE_LIMIT=invalid\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AIRGAP_CREATE_LIMIT", "all")
	var out bytes.Buffer
	if err := checkSavedConfigurations([]string{path}, &out); err == nil {
		t.Fatalf("invalid environment value passed:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "Error in config limit. Illegal value: invalid") {
		t.Fatalf("native environment validation diagnostics missing:\n%s", out.String())
	}
}

func TestRunKeepsSavedFilesWhenParameterChecksFail(t *testing.T) {
	dir := t.TempDir()
	var out, errOut bytes.Buffer
	if code := run([]string{dir}, strings.NewReader(strings.Repeat("\n", 2000)), &out, &errOut); code != 1 {
		t.Fatalf("exit %d, want validation failure:\n%s\n%s", code, out.String(), errOut.String())
	}
	if !strings.Contains(errOut.String(), "configuration files were saved") || strings.Contains(errOut.String(), "no files were written") {
		t.Fatalf("misleading save status: %s", errOut.String())
	}
	if !strings.HasSuffix(errOut.String(), "ERROR: see above for details\n") || strings.Contains(errOut.String(), "\x1b") {
		t.Fatalf("missing plain-text final error: %q", errOut.String())
	}
	for _, component := range []string{"upstream", "resend", "downstream", "create", "dedup"} {
		if _, err := os.Stat(filepath.Join(dir, component+"-1.env")); err != nil {
			t.Errorf("saved %s configuration missing: %v", component, err)
		}
	}
}

func TestErrorConclusionColorsOnlyTerminalOutput(t *testing.T) {
	for _, tc := range []struct {
		color bool
		want  string
	}{
		{false, "ERROR: see above for details\n"},
		{true, "\x1b[31mERROR: see above for details\x1b[0m\n"},
	} {
		var out bytes.Buffer
		writeErrorConclusion(&out, tc.color)
		if out.String() != tc.want {
			t.Errorf("color %t: got %q, want %q", tc.color, out.String(), tc.want)
		}
	}
	var redirected bytes.Buffer
	printErrorConclusion(&redirected)
	if redirected.String() != "ERROR: see above for details\n" {
		t.Fatalf("redirected output: %q", redirected.String())
	}
}

func TestRunReportsEarlyFailureWithConclusion(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run([]string{filepath.Join(t.TempDir(), "missing")}, strings.NewReader(""), &out, &errOut); code != 1 {
		t.Fatalf("exit %d, want directory failure", code)
	}
	if !strings.HasSuffix(errOut.String(), "ERROR: see above for details\n") {
		t.Fatalf("missing error conclusion: %s", errOut.String())
	}
}
