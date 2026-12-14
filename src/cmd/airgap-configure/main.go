// Command airgap-configure interactively writes matching configuration files
// for upstream, resend, downstream, create and dedup.
package main

import (
	"fmt"
	"io"
	"os"
	"strings"

	"golang.org/x/term"
	"sitia.nu/airgap/src/configure"
)

const usage = `usage: airgap-configure [--minimal] [DIRECTORY]   (default ./tmp)
  --minimal  write only settings whose value differs from the default
  airgap-configure --check-config COMPONENT FILE
             validate one saved upstream/resend/downstream/create configuration`

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "--check-config" {
		if len(args) != 3 {
			fmt.Fprintln(stderr, usage)
			return 2
		}
		if err := checkConfigurationFile(args[1], args[2]); err != nil {
			fmt.Fprintf(stderr, "airgap-configure: %v\n", err)
			return 1
		}
		return 0
	}
	dir := "./tmp"
	var opts configure.Options
	var dirs []string
	for _, arg := range args {
		switch {
		case arg == "-h" || arg == "--help":
			fmt.Fprintln(stdout, usage)
			return 0
		case arg == "--minimal" && !opts.Minimal:
			opts.Minimal = true
		case strings.HasPrefix(arg, "-"):
			fmt.Fprintf(stderr, "airgap-configure: unexpected argument %s\n%s\n", arg, usage)
			return 2
		default:
			dirs = append(dirs, arg)
		}
	}
	switch len(dirs) {
	case 0:
	case 1:
		dir = dirs[0]
	default:
		fmt.Fprintln(stderr, usage)
		return 2
	}
	if err := configure.CheckDirectory(dir); err != nil {
		fmt.Fprintf(stderr, "airgap-configure: %v\n", err)
		printErrorConclusion(stderr)
		return 1
	}
	paths, err := configure.RunInteractive(dir, opts, stdin, stdout)
	if err != nil {
		fmt.Fprintf(stderr, "airgap-configure: %v; no files were written\n", err)
		printErrorConclusion(stderr)
		return 1
	}
	if err := checkSavedConfigurations(paths, stdout); err != nil {
		fmt.Fprintf(stderr, "airgap-configure: configuration files were saved, but parameter validation failed: %v\n", err)
		printErrorConclusion(stderr)
		return 1
	}
	return 0
}

func printErrorConclusion(out io.Writer) {
	file, isFile := out.(*os.File)
	color := isFile && term.IsTerminal(int(file.Fd())) && os.Getenv("NO_COLOR") == "" && os.Getenv("TERM") != "dumb"
	writeErrorConclusion(out, color)
}

func writeErrorConclusion(out io.Writer, color bool) {
	const message = "ERROR: see above for details"
	if color {
		fmt.Fprintf(out, "\x1b[31m%s\x1b[0m\n", message)
	} else {
		fmt.Fprintln(out, message)
	}
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}
