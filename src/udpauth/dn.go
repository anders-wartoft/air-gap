// Package udpauth implements sender-authenticated UDP transport: subject DN
// handling, certificate selection, the AGAU wire format, HPKE Auth-mode
// traffic-key exchange and AES-256-GCM data protection.
package udpauth

import (
	"crypto/x509"
	"encoding/asn1"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// Attribute is one attribute type and value of a relative distinguished name.
type Attribute struct {
	Type  asn1.ObjectIdentifier
	Value string
}

// DN is a parsed subject distinguished name in RFC 4514 order (most specific
// RDN first). Attributes inside a multi-valued RDN are unordered.
type DN struct {
	rdns [][]Attribute
}

var attributeNames = []struct {
	name string
	oid  asn1.ObjectIdentifier
}{
	{"CN", asn1.ObjectIdentifier{2, 5, 4, 3}},
	{"L", asn1.ObjectIdentifier{2, 5, 4, 7}},
	{"ST", asn1.ObjectIdentifier{2, 5, 4, 8}},
	{"O", asn1.ObjectIdentifier{2, 5, 4, 10}},
	{"OU", asn1.ObjectIdentifier{2, 5, 4, 11}},
	{"C", asn1.ObjectIdentifier{2, 5, 4, 6}},
	{"STREET", asn1.ObjectIdentifier{2, 5, 4, 9}},
	{"SERIALNUMBER", asn1.ObjectIdentifier{2, 5, 4, 5}},
	{"DC", asn1.ObjectIdentifier{0, 9, 2342, 19200300, 100, 1, 25}},
	{"UID", asn1.ObjectIdentifier{0, 9, 2342, 19200300, 100, 1, 1}},
}

func oidForName(name string) (asn1.ObjectIdentifier, bool) {
	for _, a := range attributeNames {
		if strings.EqualFold(a.name, name) {
			return a.oid, true
		}
	}
	return nil, false
}

func nameForOID(oid asn1.ObjectIdentifier) string {
	for _, a := range attributeNames {
		if a.oid.Equal(oid) {
			return a.name
		}
	}
	return oid.String()
}

// IsZero reports whether the DN is empty.
func (d DN) IsZero() bool { return len(d.rdns) == 0 }

// Equal compares two DNs by attribute OID and exact decoded value.
func (d DN) Equal(o DN) bool {
	if len(d.rdns) != len(o.rdns) {
		return false
	}
	for i := range d.rdns {
		a, b := sortedRDN(d.rdns[i]), sortedRDN(o.rdns[i])
		if len(a) != len(b) {
			return false
		}
		for j := range a {
			if !a[j].Type.Equal(b[j].Type) || a[j].Value != b[j].Value {
				return false
			}
		}
	}
	return true
}

func sortedRDN(rdn []Attribute) []Attribute {
	out := append([]Attribute(nil), rdn...)
	sort.Slice(out, func(i, j int) bool {
		if ki, kj := out[i].Type.String(), out[j].Type.String(); ki != kj {
			return ki < kj
		}
		return out[i].Value < out[j].Value
	})
	return out
}

// String returns the RFC 4514 representation.
func (d DN) String() string {
	var sb strings.Builder
	for i, rdn := range d.rdns {
		if i > 0 {
			sb.WriteByte(',')
		}
		for j, a := range rdn {
			if j > 0 {
				sb.WriteByte('+')
			}
			sb.WriteString(nameForOID(a.Type))
			sb.WriteByte('=')
			sb.WriteString(escapeValue(a.Value))
		}
	}
	return sb.String()
}

func escapeValue(v string) string {
	var sb strings.Builder
	runes := []rune(v)
	for i, r := range runes {
		switch {
		case strings.ContainsRune(`"+,;<>\`, r):
			sb.WriteByte('\\')
			sb.WriteRune(r)
		case r == 0:
			sb.WriteString(`\00`)
		case (i == 0 || i == len(runes)-1) && r == ' ', i == 0 && r == '#':
			sb.WriteByte('\\')
			sb.WriteRune(r)
		default:
			sb.WriteRune(r)
		}
	}
	return sb.String()
}

func validText(v string) error {
	if v == "" {
		return errors.New("empty attribute value")
	}
	if !utf8.ValidString(v) {
		return errors.New("attribute value is not valid UTF-8")
	}
	for _, r := range v {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) {
			return fmt.Errorf("attribute value contains control character %U", r)
		}
	}
	return nil
}

// ParseDN parses an RFC 4514 distinguished name.
func ParseDN(s string) (DN, error) {
	if s == "" {
		return DN{}, errors.New("empty DN")
	}
	p := dnParser{s: s}
	var dn DN
	var rdn []Attribute
	for {
		a, sep, err := p.attribute()
		if err != nil {
			return DN{}, fmt.Errorf("invalid DN %q: %w", s, err)
		}
		rdn = append(rdn, a)
		switch sep {
		case '+':
			continue
		case ',':
			dn.rdns = append(dn.rdns, rdn)
			rdn = nil
			continue
		}
		dn.rdns = append(dn.rdns, rdn)
		return dn, nil
	}
}

type dnParser struct {
	s   string
	pos int
}

// attribute parses "type=value" and returns the following separator (0 at end).
func (p *dnParser) attribute() (Attribute, byte, error) {
	eq := strings.IndexByte(p.s[p.pos:], '=')
	if eq <= 0 {
		return Attribute{}, 0, errors.New("missing attribute type")
	}
	typ := p.s[p.pos : p.pos+eq]
	p.pos += eq + 1
	oid, err := parseAttrType(typ)
	if err != nil {
		return Attribute{}, 0, err
	}
	var value string
	if p.pos < len(p.s) && p.s[p.pos] == '#' {
		value, err = p.hexValue()
	} else {
		value, err = p.stringValue()
	}
	if err != nil {
		return Attribute{}, 0, err
	}
	if err := validText(value); err != nil {
		return Attribute{}, 0, err
	}
	var sep byte
	if p.pos < len(p.s) {
		sep = p.s[p.pos]
		p.pos++
		if p.pos >= len(p.s) {
			return Attribute{}, 0, errors.New("trailing separator")
		}
	}
	return Attribute{Type: oid, Value: value}, sep, nil
}

func parseAttrType(typ string) (asn1.ObjectIdentifier, error) {
	if typ == "" {
		return nil, errors.New("empty attribute type")
	}
	if typ[0] >= '0' && typ[0] <= '9' {
		parts := strings.Split(typ, ".")
		if len(parts) < 2 {
			return nil, fmt.Errorf("invalid numeric OID %q", typ)
		}
		oid := make(asn1.ObjectIdentifier, len(parts))
		for i, part := range parts {
			n, err := strconv.Atoi(part)
			if err != nil || n < 0 || part == "" || (len(part) > 1 && part[0] == '0') {
				return nil, fmt.Errorf("invalid numeric OID %q", typ)
			}
			oid[i] = n
		}
		return oid, nil
	}
	if oid, ok := oidForName(typ); ok {
		return oid, nil
	}
	return nil, fmt.Errorf("unsupported attribute type %q", typ)
}

func (p *dnParser) hexValue() (string, error) {
	start := p.pos + 1
	end := start
	for end < len(p.s) && p.s[end] != ',' && p.s[end] != '+' {
		end++
	}
	raw, err := hex.DecodeString(p.s[start:end])
	if err != nil || len(raw) == 0 {
		return "", errors.New("invalid hex attribute value")
	}
	var rv asn1.RawValue
	rest, err := asn1.Unmarshal(raw, &rv)
	if err != nil || len(rest) != 0 {
		return "", errors.New("invalid BER attribute value")
	}
	p.pos = end
	return decodeText(rv)
}

func (p *dnParser) stringValue() (string, error) {
	var buf []byte
	for p.pos < len(p.s) {
		c := p.s[p.pos]
		switch {
		case c == ',' || c == '+':
			return string(buf), nil
		case c == '\\':
			if p.pos+1 >= len(p.s) {
				return "", errors.New("dangling escape")
			}
			n := p.s[p.pos+1]
			if strings.IndexByte(`"+,;<>\ #=`, n) >= 0 {
				buf = append(buf, n)
				p.pos += 2
				continue
			}
			if p.pos+2 >= len(p.s) {
				return "", errors.New("invalid escape")
			}
			b, err := hex.DecodeString(p.s[p.pos+1 : p.pos+3])
			if err != nil {
				return "", errors.New("invalid escape")
			}
			buf = append(buf, b[0])
			p.pos += 3
		case strings.IndexByte(`";<>`, c) >= 0:
			return "", fmt.Errorf("unescaped %q", c)
		default:
			buf = append(buf, c)
			p.pos++
		}
	}
	return string(buf), nil
}

func decodeText(rv asn1.RawValue) (string, error) {
	if rv.Class != asn1.ClassUniversal || rv.IsCompound {
		return "", errors.New("non-text attribute value")
	}
	switch rv.Tag {
	case asn1.TagUTF8String, asn1.TagPrintableString, asn1.TagIA5String, 18 /* Numeric */, 26 /* Visible */ :
		if !utf8.Valid(rv.Bytes) {
			return "", errors.New("invalid string encoding")
		}
		return string(rv.Bytes), nil
	case asn1.TagT61String:
		r := make([]rune, len(rv.Bytes))
		for i, b := range rv.Bytes {
			r[i] = rune(b)
		}
		return string(r), nil
	case asn1.TagBMPString:
		if len(rv.Bytes)%2 != 0 {
			return "", errors.New("invalid BMPString")
		}
		u := make([]uint16, len(rv.Bytes)/2)
		for i := range u {
			u[i] = uint16(rv.Bytes[2*i])<<8 | uint16(rv.Bytes[2*i+1])
		}
		return string(utf16.Decode(u)), nil
	case 28: // UniversalString
		if len(rv.Bytes)%4 != 0 {
			return "", errors.New("invalid UniversalString")
		}
		var r []rune
		for i := 0; i < len(rv.Bytes); i += 4 {
			r = append(r, rune(uint32(rv.Bytes[i])<<24|uint32(rv.Bytes[i+1])<<16|uint32(rv.Bytes[i+2])<<8|uint32(rv.Bytes[i+3])))
		}
		return string(r), nil
	}
	return "", fmt.Errorf("non-text attribute value (tag %d)", rv.Tag)
}

// DNFromCertificate decodes the certificate's subject DN.
func DNFromCertificate(cert *x509.Certificate) (DN, error) {
	return parseRawName(cert.RawSubject)
}

func parseRawName(raw []byte) (DN, error) {
	var seq []asn1.RawValue
	rest, err := asn1.Unmarshal(raw, &seq)
	if err != nil || len(rest) != 0 {
		return DN{}, errors.New("malformed subject")
	}
	if len(seq) == 0 {
		return DN{}, errors.New("empty subject DN")
	}
	type atv struct {
		Type  asn1.ObjectIdentifier
		Value asn1.RawValue
	}
	var dn DN
	for i := len(seq) - 1; i >= 0; i-- {
		var set []atv
		rest, err := asn1.UnmarshalWithParams(seq[i].FullBytes, &set, "set")
		if err != nil || len(rest) != 0 || len(set) == 0 {
			return DN{}, errors.New("malformed RDN")
		}
		var rdn []Attribute
		for _, a := range set {
			v, err := decodeText(a.Value)
			if err != nil {
				return DN{}, fmt.Errorf("attribute %s: %w", a.Type, err)
			}
			if err := validText(v); err != nil {
				return DN{}, fmt.Errorf("attribute %s: %w", a.Type, err)
			}
			rdn = append(rdn, Attribute{Type: a.Type, Value: v})
		}
		dn.rdns = append(dn.rdns, rdn)
	}
	return dn, nil
}

// SubjectFromCertificateData returns the RFC 4514 subject of the first
// certificate in PEM or DER data.
func SubjectFromCertificateData(data []byte) (string, error) {
	der := data
	if block, _ := firstCertificatePEM(data); block != nil {
		der = block.Bytes
	} else if strings.Contains(string(data), "-----BEGIN") {
		return "", errors.New("no CERTIFICATE block found")
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return "", fmt.Errorf("parse certificate: %w", err)
	}
	dn, err := DNFromCertificate(cert)
	if err != nil {
		return "", err
	}
	return dn.String(), nil
}

func firstCertificatePEM(data []byte) (*pem.Block, []byte) {
	for {
		block, rest := pem.Decode(data)
		if block == nil {
			return nil, nil
		}
		if block.Type == "CERTIFICATE" {
			return block, rest
		}
		data = rest
	}
}
