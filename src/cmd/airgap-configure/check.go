package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"sitia.nu/airgap/src/configure"
	"sitia.nu/airgap/src/create"
	"sitia.nu/airgap/src/downstream"
	"sitia.nu/airgap/src/resend"
	"sitia.nu/airgap/src/upstream"
)

var parameterChecks = map[string]func(string) error{
	"upstream":   upstream.CheckParameters,
	"resend":     resend.CheckParameters,
	"downstream": downstream.CheckParameters,
	"create":     create.CheckParameters,
}

// The component parsers update global logging state and may call os.Exit.
// This function must only run in the validation subprocess.
func checkConfigurationFile(component, path string) error {
	check, ok := parameterChecks[component]
	if !ok {
		return fmt.Errorf("no parameter checker for component %q", component)
	}
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(name, "AIRGAP_") {
			if err := os.Unsetenv(name); err != nil {
				return err
			}
		}
	}
	switch filepath.Ext(path) {
	case ".properties":
	case ".env":
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		entries, _, err := configure.ParseEnv(data)
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		prefix := configure.Find(component).EnvPrefix
		for _, entry := range entries {
			if !strings.HasPrefix(entry.Name, prefix) {
				return fmt.Errorf("%s: unexpected environment setting %s", path, entry.Name)
			}
			if err := os.Setenv(entry.Name, entry.Value); err != nil {
				return err
			}
		}
		path = ""
	default:
		return fmt.Errorf("configuration must be a .properties or .env file: %s", path)
	}
	return check(path)
}

func checkSavedConfigurations(paths []string, out io.Writer) error {
	executable, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locating parameter checker: %w", err)
	}
	fmt.Fprintln(out, "\nChecking saved files with component startup parameter checks (no services are started).")
	fmt.Fprintln(out, "Checks run on this machine and may open/create configured log and output files; they do not test connectivity.")
	var failures []error
	for _, path := range paths {
		component, _, _ := strings.Cut(filepath.Base(path), "-")
		if component == "dedup" {
			fmt.Fprintln(out, "dedup: wizard validation only; no standalone startup parameter checker is available.")
			continue
		}
		fmt.Fprintf(out, "\nChecking %s:\n", path)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		cmd := exec.CommandContext(ctx, executable, "--check-config", component, path)
		cmd.Stdout, cmd.Stderr = out, out
		err := cmd.Run()
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		cancel()
		if err != nil {
			fmt.Fprintf(out, "FAILED: %s (%v)\n", path, err)
			failures = append(failures, fmt.Errorf("%s: %w", path, err))
			continue
		}
		fmt.Fprintf(out, "PASS: %s\n", path)
	}
	return errors.Join(failures...)
}
