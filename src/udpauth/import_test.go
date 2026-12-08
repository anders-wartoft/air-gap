package udpauth

import (
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func fpHex(c *x509.Certificate) string {
	fp := Fingerprint(c)
	return hex.EncodeToString(fp[:])
}

func newImportDest(t *testing.T) (dest, staging string) {
	t.Helper()
	dest = t.TempDir()
	staging = filepath.Join(dest, "import")
	if err := os.Mkdir(staging, 0700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dest, ImportRecordName), nil)
	return dest, staging
}

func TestImportWithoutImportDirectoryIsNoop(t *testing.T) {
	dest := t.TempDir()
	rep, err := ImportIdentity(dest, mustDN(t, testSenderDN), time.Now())
	if err != nil || len(rep.Imported)+len(rep.Rejected) != 0 {
		t.Fatalf("expected no work: %+v %v", rep, err)
	}
	if _, err := os.Stat(filepath.Join(dest, "import")); !os.IsNotExist(err) {
		t.Fatal("import directory must not be created automatically")
	}
}

func TestImportRequiresRecordFile(t *testing.T) {
	dest := t.TempDir()
	os.Mkdir(filepath.Join(dest, "import"), 0700)
	if _, err := ImportIdentity(dest, mustDN(t, testSenderDN), time.Now()); err == nil {
		t.Fatal("missing import record must fail closed")
	}
}

func TestImportIdentityPublishesPairAndRecords(t *testing.T) {
	dest, staging := newImportDest(t)
	cert, key := newCert(t, certOpts{name: senderName()})
	writeFile(t, filepath.Join(staging, "anything.pem"), certPEM(cert))
	writeFile(t, filepath.Join(staging, "secret.pem"), sec1PEM(t, key))
	other, otherKey := newCert(t, certOpts{name: recipientName()})
	writePair(t, staging, "other", otherKey, other)

	rep, err := ImportIdentity(dest, mustDN(t, testSenderDN), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Imported) != 1 {
		t.Fatalf("report = %+v", rep)
	}
	fp := fpHex(cert)
	info, err := os.Stat(filepath.Join(dest, fp+".key"))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("published key must be 0600: %v %v", info, err)
	}
	if _, err := os.Stat(filepath.Join(dest, fp+".crt")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dest, fpHex(other)+".crt")); err == nil {
		t.Fatal("material for another DN must not be imported")
	}
	for _, f := range []string{"anything.pem", "secret.pem", "other.crt", "other.key"} {
		if _, err := os.Stat(filepath.Join(staging, f)); err != nil {
			t.Fatalf("staged file %s must remain: %v", f, err)
		}
	}
	record, _ := os.ReadFile(filepath.Join(dest, ImportRecordName))
	if !strings.Contains(string(record), fp+"\timported\t"+testSenderDN+"\n") {
		t.Fatalf("record = %q", record)
	}
	sel, err := SelectIdentity(dest, mustDN(t, testSenderDN), time.Now(), -1)
	if err != nil || sel.Identity == nil {
		t.Fatalf("imported identity must be selectable: %v", err)
	}
}

func TestImportDoesNotReimportRemovedCertificateUntilRecordCommented(t *testing.T) {
	dest, staging := newImportDest(t)
	cert, key := newCert(t, certOpts{name: senderName()})
	writePair(t, staging, "s", key, cert)
	dn := mustDN(t, testSenderDN)
	if _, err := ImportIdentity(dest, dn, time.Now()); err != nil {
		t.Fatal(err)
	}
	fp := fpHex(cert)
	os.Remove(filepath.Join(dest, fp+".crt"))
	os.Remove(filepath.Join(dest, fp+".key"))
	rep, err := ImportIdentity(dest, dn, time.Now())
	if err != nil || len(rep.Imported) != 0 {
		t.Fatalf("removed certificate must not be re-imported: %+v %v", rep, err)
	}
	recordPath := filepath.Join(dest, ImportRecordName)
	record, _ := os.ReadFile(recordPath)
	writeFile(t, recordPath, []byte("#"+string(record)))
	rep, err = ImportIdentity(dest, dn, time.Now())
	if err != nil || len(rep.Imported) != 1 {
		t.Fatalf("commented record must allow re-import: %+v %v", rep, err)
	}
}

func TestImportRejectsEncryptedAndMismatched(t *testing.T) {
	dest, staging := newImportDest(t)
	cert, key := newCert(t, certOpts{name: senderName()})
	der, _ := x509.MarshalPKCS8PrivateKey(key)
	writeFile(t, filepath.Join(staging, "s.crt"), certPEM(cert))
	writeFile(t, filepath.Join(staging, "s.key"), pem.EncodeToMemory(&pem.Block{Type: "ENCRYPTED PRIVATE KEY", Bytes: der}))
	rep, err := ImportIdentity(dest, mustDN(t, testSenderDN), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Imported) != 0 || len(rep.Rejected) == 0 {
		t.Fatalf("encrypted key must be rejected: %+v", rep)
	}
	if _, err := os.Stat(filepath.Join(staging, "s.key")); err != nil {
		t.Fatal("rejected material must remain in place")
	}
}

func TestImportEncryptedIdentityWithPasswordFile(t *testing.T) {
	dest, staging := newImportDest(t)
	cert, key := newCert(t, certOpts{name: senderName()})
	writeCert(t, staging, "identity", cert)
	writeFile(t, filepath.Join(staging, "identity.key"), encryptedPKCS8PEM(t, key, []byte("passphrase")))
	passwordFile := filepath.Join(dest, "identity.pwd")
	writeFile(t, passwordFile, []byte("passphrase\n"))

	settings := NewSettings(RoleSender)
	settings.Enabled = true
	settings.SenderDN = testSenderDN
	settings.RecipientDN = testRecipientDN
	settings.IdentityDir = dest
	settings.IdentityKeyPasswordFile = passwordFile
	settings.RecipientCertDir = filepath.Join(t.TempDir(), "recipient")
	reports, err := settings.Import(time.Now())
	rep := reports[dest]
	if err != nil || len(rep.Imported) != 1 {
		t.Fatalf("encrypted identity was not imported: %+v %v", rep, err)
	}
	keyPath := filepath.Join(dest, fpHex(cert)+".key")
	data, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode(data)
	if block == nil || block.Type != "ENCRYPTED PRIVATE KEY" {
		t.Fatalf("import did not preserve key encryption: %q", data)
	}
	if identities, warnings, err := loadIdentities(dest, mustDN(t, testSenderDN), passwordFile); err != nil ||
		len(identities) != 1 || len(warnings) != 0 {
		t.Fatalf("imported identity is not usable: identities=%d warnings=%v err=%v",
			len(identities), warnings, err)
	}
}

func TestImportConflictIsNotOverwritten(t *testing.T) {
	dest, staging := newImportDest(t)
	cert, key := newCert(t, certOpts{name: senderName()})
	writePair(t, staging, "s", key, cert)
	fp := fpHex(cert)
	writeFile(t, filepath.Join(dest, fp+".key"), pkcs8PEM(t, newKey(t)))
	rep, err := ImportIdentity(dest, mustDN(t, testSenderDN), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Imported) != 0 || len(rep.Conflicts) != 1 {
		t.Fatalf("conflict must be reported: %+v", rep)
	}
	got, _ := os.ReadFile(filepath.Join(dest, fp+".key"))
	if string(got) == string(pkcs8PEM(t, key)) {
		t.Fatal("conflicting file must not be overwritten")
	}
}

func TestImportResumesPendingAndPendingIsNotSelected(t *testing.T) {
	dest, staging := newImportDest(t)
	cert, key := newCert(t, certOpts{name: senderName()})
	writePair(t, staging, "s", key, cert)
	fp := fpHex(cert)
	// Simulate an interrupted import: record pending, key published, certificate published.
	writeFile(t, filepath.Join(dest, ImportRecordName), []byte(fp+"\tpending\t"+testSenderDN+"\n"))
	writeFile(t, filepath.Join(dest, fp+".key"), pkcs8PEM(t, key))
	writeFile(t, filepath.Join(dest, fp+".crt"), certPEM(cert))
	if sel, _ := SelectIdentity(dest, mustDN(t, testSenderDN), time.Now(), -1); sel.Identity != nil {
		t.Fatal("certificate with a pending record must not be selected")
	}
	rep, err := ImportIdentity(dest, mustDN(t, testSenderDN), time.Now())
	if err != nil || len(rep.Imported)+len(rep.AlreadyPresent) != 1 {
		t.Fatalf("pending import must resume: %+v %v", rep, err)
	}
	if sel, _ := SelectIdentity(dest, mustDN(t, testSenderDN), time.Now(), -1); sel.Identity == nil {
		t.Fatal("completed import must be selectable")
	}
}

func TestImportRecordValidation(t *testing.T) {
	dest, staging := newImportDest(t)
	cert, key := newCert(t, certOpts{name: senderName()})
	writePair(t, staging, "s", key, cert)
	fp := fpHex(cert)
	line := fp + "\timported\t" + testSenderDN + "\n"
	writeFile(t, filepath.Join(dest, ImportRecordName), []byte(line+line))
	if _, err := ImportIdentity(dest, mustDN(t, testSenderDN), time.Now()); err == nil {
		t.Fatal("duplicate active fingerprints must be an error")
	}
	writeFile(t, filepath.Join(dest, ImportRecordName), []byte("garbage\n"))
	if _, err := ImportIdentity(dest, mustDN(t, testSenderDN), time.Now()); err == nil {
		t.Fatal("malformed record must be an error")
	}
}

func TestImportPinnedSendersRequiresAllowlist(t *testing.T) {
	dest, staging := newImportDest(t)
	allowed, _ := newCert(t, certOpts{name: senderName()})
	otherName := senderName()
	otherName.CommonName = "intruder"
	denied, _ := newCert(t, certOpts{name: otherName})
	writeCert(t, staging, "a", allowed)
	writeCert(t, staging, "b", denied)
	allow := []DN{mustDN(t, testSenderDN)}
	rep, err := ImportPublic(dest, func(dn DN) bool { return containsDN(allow, dn) }, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Imported) != 1 {
		t.Fatalf("report = %+v", rep)
	}
	if _, err := os.Stat(filepath.Join(dest, fpHex(denied)+".crt")); err == nil {
		t.Fatal("certificate outside the allowlist must not be imported")
	}
	if _, err := os.Stat(filepath.Join(dest, fpHex(allowed)+".key")); err == nil {
		t.Fatal("public import must not publish key files")
	}
}
