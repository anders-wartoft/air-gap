package udpauth

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"sitia.nu/airgap/src/kafka"
)

// ImportRecordName is the durable import record kept in each destination.
const ImportRecordName = "udp-auth-imports.txt"

// ImportDirName is the staging subdirectory of a destination.
const ImportDirName = "import"

const (
	statePending  = "pending"
	stateImported = "imported"
)

// ImportReport describes the outcome of an import run.
type ImportReport struct {
	Imported       []string
	AlreadyPresent []string
	Skipped        []string
	Rejected       []string
	Conflicts      []string
}

type recordLine struct {
	text  string // original line, kept for comments and blanks
	fp    string
	state string
	dn    string
}

type importRecord struct {
	lines  []recordLine
	states map[string]string
}

func parseImportRecord(data []byte) (*importRecord, error) {
	rec := &importRecord{states: map[string]string{}}
	text := string(data)
	if text != "" && !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	for i, line := range strings.SplitAfter(text, "\n") {
		if line == "" {
			continue
		}
		body := strings.TrimRight(line, "\r\n")
		if strings.TrimSpace(body) == "" || strings.HasPrefix(body, "#") {
			rec.lines = append(rec.lines, recordLine{text: body})
			continue
		}
		parts := strings.SplitN(body, "\t", 3)
		if len(parts) != 3 || len(parts[0]) != 64 || strings.ToLower(parts[0]) != parts[0] || (parts[1] != statePending && parts[1] != stateImported) {
			return nil, fmt.Errorf("%s line %d is malformed", ImportRecordName, i+1)
		}
		if _, err := ParseDN(parts[2]); err != nil {
			return nil, fmt.Errorf("%s line %d: %v", ImportRecordName, i+1, err)
		}
		if _, dup := rec.states[parts[0]]; dup {
			return nil, fmt.Errorf("%s line %d: duplicate fingerprint %s", ImportRecordName, i+1, parts[0])
		}
		rec.states[parts[0]] = parts[1]
		rec.lines = append(rec.lines, recordLine{fp: parts[0], state: parts[1], dn: parts[2]})
	}
	return rec, nil
}

// readImportRecordIfPresent returns fingerprint states, or nil when dir has
// no record. A record that exists but is invalid is an error.
func readImportRecordIfPresent(dir string) (map[string]string, error) {
	data, err := os.ReadFile(filepath.Join(dir, ImportRecordName))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rec, err := parseImportRecord(data)
	if err != nil {
		return nil, err
	}
	return rec.states, nil
}

func (r *importRecord) set(fp, state, dn string) {
	r.states[fp] = state
	for i := range r.lines {
		if r.lines[i].fp == fp {
			r.lines[i].state = state
			return
		}
	}
	r.lines = append(r.lines, recordLine{fp: fp, state: state, dn: dn})
}

func (r *importRecord) bytes() []byte {
	var b bytes.Buffer
	for _, l := range r.lines {
		if l.fp == "" {
			b.WriteString(l.text)
		} else {
			b.WriteString(l.fp + "\t" + l.state + "\t" + l.dn)
		}
		b.WriteByte('\n')
	}
	return b.Bytes()
}

// writeAtomic writes data via a temporary file, fsyncs and renames it.
func writeAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	ok := false
	defer func() {
		if !ok {
			os.Remove(tmp)
		}
	}()
	if err := f.Chmod(perm); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	ok = true
	if d, err := os.Open(dir); err == nil {
		d.Sync()
		d.Close()
	}
	return nil
}

type stagedChain struct {
	path  string
	chain []*x509.Certificate
}

type stagedKey struct {
	path string
	key  *ecdsa.PrivateKey
	pem  []byte
}

// scanStaging identifies staged certificates and keys by content.
func scanStaging(staging string, rep *ImportReport, passwordFile string) ([]stagedChain, []stagedKey, error) {
	entries, err := os.ReadDir(staging)
	if err != nil {
		return nil, nil, err
	}
	var chains []stagedChain
	var keys []stagedKey
	for _, e := range entries {
		if e.IsDir() || isIgnoredName(e.Name()) {
			continue
		}
		path := filepath.Join(staging, e.Name())
		data, err := os.ReadFile(path)
		if err != nil {
			rep.Rejected = append(rep.Rejected, fmt.Sprintf("%s: %v", path, err))
			continue
		}
		var chain []*x509.Certificate
		found := false
		rest := data
		for {
			var block *pem.Block
			block, rest = pem.Decode(rest)
			if block == nil {
				break
			}
			found = true
			switch {
			case block.Type == "CERTIFICATE":
				c, err := x509.ParseCertificate(block.Bytes)
				if err != nil {
					rep.Rejected = append(rep.Rejected, fmt.Sprintf("%s: malformed certificate: %v", path, err))
					chain = nil
					goto next
				}
				chain = append(chain, c)
			case strings.HasSuffix(block.Type, "PRIVATE KEY"):
				one := pem.EncodeToMemory(block)
				key, err := parsePrivateKey(one)
				encrypted := errors.Is(err, errEncryptedKey)
				if encrypted {
					decrypted, decryptErr := kafka.DecryptPrivateKeyPEM(one, passwordFile)
					if decryptErr != nil {
						rep.Rejected = append(rep.Rejected, fmt.Sprintf("%s: %v", path, decryptErr))
						continue
					}
					key, err = parsePrivateKey(decrypted)
				}
				if err != nil {
					rep.Rejected = append(rep.Rejected, fmt.Sprintf("%s: %v", path, err))
					continue
				}
				publishedKey := one
				if !encrypted {
					der, err := x509.MarshalPKCS8PrivateKey(key)
					if err != nil {
						rep.Rejected = append(rep.Rejected, fmt.Sprintf("%s: %v", path, err))
						continue
					}
					publishedKey = pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
				}
				keys = append(keys, stagedKey{path: path, key: key, pem: publishedKey})
			}
		}
		if !found {
			rep.Rejected = append(rep.Rejected, fmt.Sprintf("%s: no PEM certificate or private key", path))
		}
	next:
		if len(chain) > 0 {
			chains = append(chains, stagedChain{path: path, chain: chain})
		}
	}
	return chains, keys, nil
}

func certChainPEM(chain []*x509.Certificate) []byte {
	var out []byte
	for _, c := range chain {
		out = append(out, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.Raw})...)
	}
	return out
}

// ImportIdentity imports staged certificate/key pairs for dn from
// <dest>/import into dest.
func ImportIdentity(dest string, dn DN, now time.Time) (ImportReport, error) {
	return importIdentity(dest, dn, now, "")
}

func importIdentity(dest string, dn DN, now time.Time, passwordFile string) (ImportReport, error) {
	return runImport(dest, func(leafDN DN) bool { return leafDN.Equal(dn) }, true, passwordFile)
}

// ImportPublic imports staged public certificates accepted by allow from
// <dest>/import into dest. Private keys are never published.
func ImportPublic(dest string, allow func(DN) bool, now time.Time) (ImportReport, error) {
	return runImport(dest, allow, false, "")
}

func runImport(dest string, allow func(DN) bool, withKey bool, passwordFile string) (ImportReport, error) {
	var rep ImportReport
	staging := filepath.Join(dest, ImportDirName)
	if _, err := os.Stat(staging); os.IsNotExist(err) {
		return rep, nil
	} else if err != nil {
		return rep, err
	}
	unlock, err := lockDestination(dest)
	if err != nil {
		return rep, fmt.Errorf("lock %s: %w", dest, err)
	}
	defer unlock()
	recordPath := filepath.Join(dest, ImportRecordName)
	data, err := os.ReadFile(recordPath)
	if err != nil {
		return rep, fmt.Errorf("import record: %w (create an empty %s to enable imports)", err, ImportRecordName)
	}
	rec, err := parseImportRecord(data)
	if err != nil {
		return rep, err
	}
	chains, keys, err := scanStaging(staging, &rep, passwordFile)
	if err != nil {
		return rep, err
	}
	seen := map[string]bool{}
	for _, sc := range chains {
		leaf := sc.chain[0]
		leafDN, err := DNFromCertificate(leaf)
		if err != nil || !allow(leafDN) {
			continue
		}
		fp := fpString(Fingerprint(leaf))
		if seen[fp] {
			continue
		}
		seen[fp] = true
		if err := CheckLeafUsage(leaf); err != nil {
			rep.Rejected = append(rep.Rejected, fmt.Sprintf("%s: %v", sc.path, err))
			continue
		}
		var key *stagedKey
		if withKey {
			for i := range keys {
				if keyMatches(keys[i].key, leaf) {
					key = &keys[i]
					break
				}
			}
			if key == nil {
				rep.Rejected = append(rep.Rejected, fmt.Sprintf("%s: no matching usable private key staged", sc.path))
				continue
			}
		}
		if rec.states[fp] == stateImported {
			rep.Skipped = append(rep.Skipped, fp)
			continue
		}
		crtPath := filepath.Join(dest, fp+".crt")
		keyPath := filepath.Join(dest, fp+".key")
		crtData := certChainPEM(sc.chain)
		crtExists, keyExists := false, false
		conflict := ""
		if existing, err := os.ReadFile(crtPath); err == nil {
			crtExists = true
			if !bytes.Equal(existing, crtData) {
				conflict = crtPath + " exists with different contents"
			}
		}
		if withKey {
			if _, err := os.ReadFile(keyPath); err == nil {
				keyExists = true
				if k, err := loadIdentityPrivateKey(keyPath, passwordFile); err != nil || !keyMatches(k, leaf) {
					conflict = keyPath + " exists with a different key"
				}
			}
		}
		if conflict != "" {
			rep.Conflicts = append(rep.Conflicts, conflict)
			continue
		}
		if _, ok := rec.states[fp]; !ok {
			rec.set(fp, statePending, leafDN.String())
			if err := writeAtomic(recordPath, rec.bytes(), 0o644); err != nil {
				return rep, err
			}
		}
		if withKey && !keyExists {
			if err := writeAtomic(keyPath, key.pem, 0o600); err != nil {
				return rep, err
			}
		}
		if !crtExists {
			if err := writeAtomic(crtPath, crtData, 0o644); err != nil {
				return rep, err
			}
		}
		rec.set(fp, stateImported, leafDN.String())
		if err := writeAtomic(recordPath, rec.bytes(), 0o644); err != nil {
			return rep, err
		}
		if crtExists && (keyExists || !withKey) {
			rep.AlreadyPresent = append(rep.AlreadyPresent, fp)
		} else {
			rep.Imported = append(rep.Imported, fp)
		}
	}
	return rep, nil
}

var errLockUnsupported = errors.New("destination locking is not supported on this platform")
