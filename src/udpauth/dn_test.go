package udpauth

import (
	"encoding/asn1"
	"testing"
	"unicode/utf16"
)

type rawAttr struct {
	oid   asn1.ObjectIdentifier
	tag   int
	bytes []byte
}

var (
	oidCN = asn1.ObjectIdentifier{2, 5, 4, 3}
	oidOU = asn1.ObjectIdentifier{2, 5, 4, 11}
	oidO  = asn1.ObjectIdentifier{2, 5, 4, 10}
	oidSN = asn1.ObjectIdentifier{2, 5, 4, 5}
)

// rawSubject builds an RDNSequence in ASN.1 order (least specific first).
func rawSubject(t *testing.T, rdns ...[]rawAttr) []byte {
	t.Helper()
	type atv struct {
		Type  asn1.ObjectIdentifier
		Value asn1.RawValue
	}
	var seq []asn1.RawValue
	for _, rdn := range rdns {
		var set []atv
		for _, a := range rdn {
			set = append(set, atv{Type: a.oid, Value: asn1.RawValue{Class: asn1.ClassUniversal, Tag: a.tag, Bytes: a.bytes}})
		}
		der, err := asn1.MarshalWithParams(set, "set")
		if err != nil {
			t.Fatal(err)
		}
		seq = append(seq, asn1.RawValue{FullBytes: der})
	}
	der, err := asn1.Marshal(seq)
	if err != nil {
		t.Fatal(err)
	}
	return der
}

func utf8Attr(oid asn1.ObjectIdentifier, v string) rawAttr {
	return rawAttr{oid, asn1.TagUTF8String, []byte(v)}
}

func bmp(v string) []byte {
	var out []byte
	for _, u := range utf16.Encode([]rune(v)) {
		out = append(out, byte(u>>8), byte(u))
	}
	return out
}

func TestParseDNRoundTripsEscapedValues(t *testing.T) {
	for _, s := range []string{
		`CN=upstream-1,OU=Diode,O=Example`,
		`CN=a\,b\+c\;d\<e\>f\"g\\h,O=Example`,
		`CN=\#leading hash,O=Example`,
		`CN=\ leading and trailing\ ,O=Example`,
		`CN=Åsa Ödegård ☃,O=Exämple`,
		`2.5.4.5=12345,CN=x`,
		`CN=a+OU=b,O=c`,
	} {
		dn := mustDN(t, s)
		again := mustDN(t, dn.String())
		if !dn.Equal(again) {
			t.Fatalf("%q: round trip via %q changed DN", s, dn.String())
		}
	}
}

func TestParseDNRejectsInvalid(t *testing.T) {
	for _, s := range []string{"", "CN", "CN=", "=x", "CN=a,", "XX-UNKNOWN=a", "CN=a\\", "CN=a\\zz", "CN=a\x01b", "CN=#zz"} {
		if _, err := ParseDN(s); err == nil {
			t.Errorf("ParseDN(%q) accepted invalid DN", s)
		}
	}
}

func TestDNMatchingRules(t *testing.T) {
	base := mustDN(t, "CN=upstream-1,OU=Diode,O=Example")
	for _, tc := range []struct {
		other string
		equal bool
	}{
		{"CN=upstream-1,OU=Diode,O=Example", true},
		{"cn=upstream-1,ou=Diode,o=Example", true},                   // attribute names are case-insensitive
		{"2.5.4.3=upstream-1,2.5.4.11=Diode,2.5.4.10=Example", true}, // numeric OIDs
		{"CN=Upstream-1,OU=Diode,O=Example", false},                  // values are case-sensitive
		{"CN=upstream-1 ,OU=Diode,O=Example", false},                 // whitespace preserved
		{"CN=upstream-1,OU=Other,O=Example", false},                  // differing OU
		{"OU=Diode,CN=upstream-1,O=Example", false},                  // RDN order matters
		{"CN=upstream-1,OU=Diode,OU=Extra,O=Example", false},
	} {
		if got := base.Equal(mustDN(t, tc.other)); got != tc.equal {
			t.Errorf("Equal(%q) = %v, want %v", tc.other, got, tc.equal)
		}
	}
	multi := mustDN(t, "CN=a+OU=b,O=c")
	if !multi.Equal(mustDN(t, "OU=b+CN=a,O=c")) {
		t.Error("attributes inside a multi-valued RDN must be unordered")
	}
	if multi.Equal(mustDN(t, "CN=a,OU=b,O=c")) {
		t.Error("a multi-valued RDN must differ from separate RDNs")
	}
}

func TestDNFromCertificateStringTypesAndMultiValued(t *testing.T) {
	// ASN.1 order: O, then multi-valued {OU, CN}.
	printable := rawSubject(t,
		[]rawAttr{{oidO, asn1.TagPrintableString, []byte("Example")}},
		[]rawAttr{{oidOU, asn1.TagPrintableString, []byte("Diode")}, {oidCN, asn1.TagPrintableString, []byte("node")}},
	)
	utf := rawSubject(t,
		[]rawAttr{utf8Attr(oidO, "Example")},
		[]rawAttr{utf8Attr(oidCN, "node"), utf8Attr(oidOU, "Diode")},
	)
	bmpSubject := rawSubject(t,
		[]rawAttr{{oidO, 30, bmp("Example")}},
		[]rawAttr{{oidCN, 30, bmp("node")}, {oidOU, 30, bmp("Diode")}},
	)
	var dns []DN
	for _, raw := range [][]byte{printable, utf, bmpSubject} {
		cert, _ := newCert(t, certOpts{rawSubject: raw})
		dn, err := DNFromCertificate(cert)
		if err != nil {
			t.Fatalf("DNFromCertificate: %v", err)
		}
		dns = append(dns, dn)
	}
	for i := 1; i < len(dns); i++ {
		if !dns[0].Equal(dns[i]) {
			t.Fatalf("string types must compare by decoded text: %s vs %s", dns[0], dns[i])
		}
	}
	if !dns[0].Equal(mustDN(t, "CN=node+OU=Diode,O=Example")) {
		t.Fatalf("certificate DN %s does not match configured multi-valued DN", dns[0])
	}
}

func TestDNFromCertificateUnicodeAndEscaping(t *testing.T) {
	raw := rawSubject(t,
		[]rawAttr{utf8Attr(oidO, "Exämple, Inc.")},
		[]rawAttr{utf8Attr(oidSN, "#42")},
		[]rawAttr{utf8Attr(oidCN, " Åsa+☃ ")},
	)
	cert, _ := newCert(t, certOpts{rawSubject: raw})
	dn, err := DNFromCertificate(cert)
	if err != nil {
		t.Fatal(err)
	}
	printed := dn.String()
	parsed, err := ParseDN(printed)
	if err != nil {
		t.Fatalf("utility output %q must parse: %v", printed, err)
	}
	if !parsed.Equal(dn) {
		t.Fatalf("printed DN %q does not round-trip", printed)
	}
	want := `CN=\ Åsa\+☃\ ,SERIALNUMBER=\#42,O=Exämple\, Inc.`
	if printed != want {
		t.Fatalf("String() = %q, want %q", printed, want)
	}
}

func TestDNFromCertificateRejectsNonTextAndControlCharacters(t *testing.T) {
	// crypto/x509 already refuses certificates with non-string subject
	// values, so check the raw-name parser directly for that case.
	if _, err := parseRawName(rawSubject(t, []rawAttr{{oidCN, asn1.TagOctetString, []byte("x")}})); err == nil {
		t.Error("octet string: subject must be rejected")
	}
	for name, raw := range map[string][]byte{
		"control char": rawSubject(t, []rawAttr{utf8Attr(oidCN, "a\x07b")}),
		"empty":        rawSubject(t),
	} {
		cert, _ := newCert(t, certOpts{rawSubject: raw})
		if _, err := DNFromCertificate(cert); err == nil {
			t.Errorf("%s: subject must be rejected", name)
		}
	}
}

func TestDNWithoutCommonNameIsAccepted(t *testing.T) {
	raw := rawSubject(t, []rawAttr{utf8Attr(oidO, "Example")}, []rawAttr{utf8Attr(oidOU, "Diode")})
	cert, _ := newCert(t, certOpts{rawSubject: raw})
	dn, err := DNFromCertificate(cert)
	if err != nil {
		t.Fatal(err)
	}
	if dn.String() != "OU=Diode,O=Example" {
		t.Fatalf("got %q", dn.String())
	}
}

func TestSubjectFromPEMBundleUsesFirstCertificate(t *testing.T) {
	ca, caKey := newCert(t, certOpts{isCA: true, name: recipientName()})
	leaf, _ := newCert(t, certOpts{name: senderName(), parent: ca, parentKey: caKey})
	got, err := SubjectFromCertificateData(certPEM(leaf, ca))
	if err != nil {
		t.Fatal(err)
	}
	if got != testSenderDN {
		t.Fatalf("got %q, want %q", got, testSenderDN)
	}
	if _, err := SubjectFromCertificateData(leaf.Raw); err != nil {
		t.Fatalf("DER input must be accepted: %v", err)
	}
	if _, err := SubjectFromCertificateData([]byte("garbage")); err == nil {
		t.Fatal("garbage must be rejected")
	}
}
