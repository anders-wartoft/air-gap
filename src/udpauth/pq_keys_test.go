package udpauth

import (
	"path/filepath"
	"testing"
)

func TestHybridRecipientKeyProvisioning(t *testing.T) {
	public, private, err := GenerateHybridRecipientKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	publicPath, privatePath := filepath.Join(dir, "recipient.pub"), filepath.Join(dir, "recipient.key")
	writeFile(t, publicPath, public)
	writeFile(t, privatePath, private)
	pub, err := loadPQPublic(publicPath)
	if err != nil {
		t.Fatal(err)
	}
	priv, err := loadPQPrivate(privatePath)
	if err != nil {
		t.Fatal(err)
	}
	if pqFingerprint(pub) != pqFingerprint(priv.PublicKey()) {
		t.Fatal("generated recipient keys do not match")
	}
	writeFile(t, publicPath, append(public, public...))
	if _, err := loadPQPublic(publicPath); err == nil {
		t.Fatal("extra PEM block accepted")
	}
	writeFile(t, privatePath, public)
	if _, err := loadPQPrivate(privatePath); err == nil {
		t.Fatal("public key accepted as private key")
	}
}
