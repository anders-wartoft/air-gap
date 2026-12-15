package udpauth

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/cloudflare/circl/hpke"
)

func TestCommonHeaderLayout(t *testing.T) {
	d := EncodeStatus(CategoryCertificate, SeverityError, "hello", 1400)
	if !bytes.Equal(d[:6], []byte{'A', 'G', 'A', 'U', 1, PacketStatus}) {
		t.Fatalf("header = %x", d[:6])
	}
	if d[6] != byte(CategoryCertificate) || d[7] != byte(SeverityError) || d[8] != 0 {
		t.Fatalf("status fields = %x", d[6:9])
	}
	if binary.BigEndian.Uint16(d[9:11]) != 5 || string(d[11:]) != "hello" {
		t.Fatalf("payload = %q", d[9:])
	}
}

func TestStatusTruncatesAtCharacterBoundary(t *testing.T) {
	text := strings.Repeat("å", 600) // 1200 bytes
	d := EncodeStatus(CategoryGeneral, SeverityInfo, text, 1400)
	st, err := DecodeStatus(d)
	if err != nil {
		t.Fatal(err)
	}
	if !st.Truncated || len(st.Payload) > MaxStatusPayload || !utf8.Valid(st.Payload) {
		t.Fatalf("truncated=%v len=%d valid=%v", st.Truncated, len(st.Payload), utf8.Valid(st.Payload))
	}
	small := EncodeStatus(CategoryGeneral, SeverityInfo, text, 300)
	if len(small) > 300 {
		t.Fatalf("status exceeds packet size: %d", len(small))
	}
	if st, err := DecodeStatus(small); err != nil || !st.Truncated {
		t.Fatalf("small status: %v %v", st, err)
	}
}

func TestDecodeStatusRejectsMalformed(t *testing.T) {
	good := EncodeStatus(CategoryGeneral, SeverityInfo, "ok", 1400)
	cases := map[string][]byte{
		"truncated":     good[:9],
		"trailing":      append(append([]byte(nil), good...), 0),
		"bad flags":     func() []byte { b := append([]byte(nil), good...); b[8] = 2; return b }(),
		"invalid utf8":  append(append([]byte(nil), good[:9]...), 0, 1, 0xff),
		"too long":      append(append([]byte(nil), good[:9]...), append([]byte{0x04, 0x01}, bytes.Repeat([]byte("a"), 1025)...)...),
		"wrong version": func() []byte { b := append([]byte(nil), good...); b[4] = 2; return b }(),
	}
	for name, d := range cases {
		if _, err := DecodeStatus(d); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestStatusUnknownCodesAreRetained(t *testing.T) {
	d := EncodeStatus(CategoryGeneral, SeverityInfo, "x", 1400)
	d[6], d[7] = 42, 9
	st, err := DecodeStatus(d)
	if err != nil {
		t.Fatal(err)
	}
	label := st.Label()
	for _, want := range []string{"unauthenticated", "category=unknown(42)", "severity=unknown(9)"} {
		if !strings.Contains(label, want) {
			t.Fatalf("label %q lacks %q", label, want)
		}
	}
}

func TestExchangeFragmentRoundTripAndRejection(t *testing.T) {
	var id [16]byte
	id[0] = 7
	chunks := [][]byte{[]byte("first"), []byte("abc"), []byte("last")}
	root, proofs, err := buildExchangeMerkle(chunks)
	if err != nil {
		t.Fatal(err)
	}
	frag := EncodeExchangeFragment(id, root, 1, 3, proofs[1], chunks[1])
	if len(frag) != ExchangeFragmentHeaderSize+2*32+3 {
		t.Fatalf("len = %d", len(frag))
	}
	got, err := DecodeExchangeFragment(frag)
	if err != nil || got.KeyID != id || got.Root != root || got.Index != 1 || got.Count != 3 ||
		!reflect.DeepEqual(got.Proof, proofs[1]) || string(got.Data) != "abc" {
		t.Fatalf("decode = %+v, %v", got, err)
	}
	if !verifyExchangeFragment(got) {
		t.Fatal("valid Merkle proof rejected")
	}
	bad := map[string][]byte{
		"zero count":  EncodeExchangeFragment(id, root, 0, 0, nil, []byte("a")),
		"index range": EncodeExchangeFragment(id, root, 3, 3, proofs[1], []byte("a")),
		"trailing":    append(append([]byte(nil), frag...), 1),
		"short":       frag[:ExchangeFragmentHeaderSize+1],
		"wrong magic": append([]byte("XGAU"), frag[4:]...),
		"wrong type":  func() []byte { b := append([]byte(nil), frag...); b[5] = 9; return b }(),
		"old version": func() []byte { b := append([]byte(nil), frag...); b[4] = Version; return b }(),
	}
	for name, d := range bad {
		if _, err := DecodeExchangeFragment(d); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	tampered := append([]byte(nil), chunks[1]...)
	tampered[0] ^= 1
	if verifyExchangeFragment(ExchangeFragment{Root: root, Index: 1, Count: 3, Proof: proofs[1], Data: tampered}) {
		t.Fatal("accepted a fragment whose data does not match its Merkle proof")
	}
}

func TestExchangeParsingRejectsMalformed(t *testing.T) {
	ex := Exchange{Created: 100, Expires: 200, Certs: [][]byte{{1, 2, 3}}, Enc: make([]byte, 65), Ciphertext: make([]byte, 48)}
	good := ex.Marshal()
	if _, err := ParseExchange(good); err != nil {
		t.Fatalf("valid exchange rejected: %v", err)
	}
	mutate := func(f func(e *Exchange)) []byte { e := ex; f(&e); return e.Marshal() }
	bad := map[string][]byte{
		"suite":          func() []byte { b := append([]byte(nil), good...); b[1] = 0x11; return b }(),
		"expiry<=create": mutate(func(e *Exchange) { e.Expires = 100 }),
		"year 10000":     mutate(func(e *Exchange) { e.Expires = 253402300800 }),
		"no certs":       mutate(func(e *Exchange) { e.Certs = nil }),
		"empty cert":     mutate(func(e *Exchange) { e.Certs = [][]byte{{}} }),
		"trailing":       append(append([]byte(nil), good...), 0),
		"truncated":      good[:len(good)-1],
	}
	for name, d := range bad {
		if _, err := ParseExchange(d); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestDataHeaderRejectsMalformed(t *testing.T) {
	var id [16]byte
	pkt := EncodeDataHeader(id, 5, 0, 1, 20)
	pkt = append(pkt, make([]byte, 20)...)
	if _, _, err := DecodeData(pkt); err != nil {
		t.Fatalf("valid header rejected: %v", err)
	}
	bad := map[string][]byte{
		"zero count": append(EncodeDataHeader(id, 5, 0, 0, 20), make([]byte, 20)...),
		"index":      append(EncodeDataHeader(id, 5, 1, 1, 20), make([]byte, 20)...),
		"underflow":  append(EncodeDataHeader(id, 1, 2, 3, 20), make([]byte, 20)...),
		"length":     append(EncodeDataHeader(id, 5, 0, 1, 20), make([]byte, 19)...),
		"short tag":  append(EncodeDataHeader(id, 5, 0, 1, 15), make([]byte, 15)...),
	}
	for name, d := range bad {
		if _, _, err := DecodeData(d); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

type hpkeVector struct {
	Mode        int    `json:"mode"`
	KEM         int    `json:"kem_id"`
	KDF         int    `json:"kdf_id"`
	AEAD        int    `json:"aead_id"`
	Info        string `json:"info"`
	SkRm        string `json:"skRm"`
	PkSm        string `json:"pkSm"`
	Enc         string `json:"enc"`
	Encryptions []struct {
		AAD string `json:"aad"`
		CT  string `json:"ct"`
		PT  string `json:"pt"`
	} `json:"encryptions"`
}

// TestHPKEAuthVector checks the CIRCL dependency against the final RFC 9180
// test vector for DHKEM(P-256, HKDF-SHA256), HKDF-SHA256, AES-256-GCM, Auth mode.
func TestHPKEAuthVector(t *testing.T) {
	path := circlVectorPath(t)
	f, err := os.Open(path)
	if err != nil {
		t.Skipf("CIRCL vectors unavailable: %v", err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	var vectors []hpkeVector
	if err := json.NewDecoder(gz).Decode(&vectors); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, v := range vectors {
		if v.Mode != 2 || v.KEM != 0x10 || v.KDF != 1 || v.AEAD != 2 {
			continue
		}
		found = true
		skR := mustHex(t, v.SkRm)
		pkS := mustHex(t, v.PkSm)
		enc := mustHex(t, v.Enc)
		opener, err := openAuth(skR, pkS, enc, mustHex(t, v.Info))
		if err != nil {
			t.Fatal(err)
		}
		e := v.Encryptions[0]
		pt, err := opener.Open(mustHex(t, e.CT), mustHex(t, e.AAD))
		if err != nil {
			t.Fatalf("vector open failed: %v", err)
		}
		if !bytes.Equal(pt, mustHex(t, e.PT)) {
			t.Fatal("vector plaintext mismatch")
		}
	}
	if !found {
		t.Fatal("RFC 9180 Auth vector for suite 0x0010/0x0001/0x0002 not found")
	}
	if Suite != hpke.NewSuite(hpke.KEM_P256_HKDF_SHA256, hpke.KDF_HKDF_SHA256, hpke.AEAD_AES256GCM) {
		t.Fatal("unexpected suite")
	}
}

func mustHex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func circlVectorPath(t *testing.T) string {
	t.Helper()
	gopath := os.Getenv("GOMODCACHE")
	if gopath == "" {
		gopath = filepath.Join(os.Getenv("HOME"), "go", "pkg", "mod")
		if p := os.Getenv("GOPATH"); p != "" {
			gopath = filepath.Join(strings.Split(p, string(os.PathListSeparator))[0], "pkg", "mod")
		}
	}
	return filepath.Join(gopath, "github.com", "cloudflare", "circl@"+CIRCLVersion, "hpke", "testdata", "vectors_rfc9180_5f503c5.json.gz")
}
