// Command airgap-cert-subject prints the RFC 4514 subject DN of a
// certificate (the first one in a PEM bundle) for provisioning scripts.
// Extracting a DN does not establish trust in the certificate.
package main

import (
	"fmt"
	"io"
	"os"

	"sitia.nu/airgap/src/udpauth"
)

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) != 1 {
		fmt.Fprintln(stderr, "usage: airgap-cert-subject CERTIFICATE")
		return 2
	}
	data, err := os.ReadFile(args[0])
	if err != nil {
		fmt.Fprintf(stderr, "airgap-cert-subject: %v\n", err)
		return 1
	}
	dn, err := udpauth.SubjectFromCertificateData(data)
	if err != nil {
		fmt.Fprintf(stderr, "airgap-cert-subject: %s: %v\n", args[0], err)
		return 1
	}
	fmt.Fprintln(stdout, dn)
	return 0
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}
