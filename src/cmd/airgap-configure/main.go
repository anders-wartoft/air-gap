// Command airgap-configure interactively writes matching configuration files
// for upstream, resend, downstream, create and dedup.
package main

import (
	"fmt"
	"io"
	"os"
	"strings"

	"sitia.nu/airgap/src/configure"
)

const usage = `usage: airgap-configure [--minimal] [DIRECTORY]   (default ./tmp)
  --minimal  write only settings whose value differs from the default`

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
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
		return 1
	}
	if _, err := configure.RunInteractive(dir, opts, stdin, stdout); err != nil {
		fmt.Fprintf(stderr, "airgap-configure: %v; no files were written\n", err)
		return 1
	}
	return 0
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}
