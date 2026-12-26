package main

import (
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/pem"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
)

func TestCertificateNamesAndVerifiesWithTheWrittenCA(t *testing.T) {
	cert, caPEM, err := selfSigned("10.0.0.5")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := cert.PrivateKey.(*ecdsa.PrivateKey); !ok {
		t.Fatalf("key is %T, want ECDSA", cert.PrivateKey)
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	if leaf.PublicKeyAlgorithm != x509.ECDSA || leaf.PublicKey.(*ecdsa.PublicKey).Curve.Params().Name != "P-256" {
		t.Fatalf("not ECDSA P-256: %v", leaf.PublicKeyAlgorithm)
	}
	block, _ := pem.Decode(caPEM)
	if block == nil {
		t.Fatal("the CA is not PEM")
	}
	ca, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(ca)
	for _, name := range []string{"localhost", "127.0.0.1", "10.0.0.5"} {
		if _, err := leaf.Verify(x509.VerifyOptions{DNSName: name, Roots: pool}); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := leaf.Verify(x509.VerifyOptions{DNSName: "example.com", Roots: pool}); err == nil {
		t.Error("verified for a name it does not hold")
	}
	if len(leaf.IPAddresses) != 2 || !leaf.IPAddresses[1].Equal(net.ParseIP("10.0.0.5")) {
		t.Errorf("IP SANs: %v", leaf.IPAddresses)
	}
}

func TestHostNameFromListenIsAdded(t *testing.T) {
	cert, _, err := selfSigned("demo.lab")
	if err != nil {
		t.Fatal(err)
	}
	leaf, _ := x509.ParseCertificate(cert.Certificate[0])
	if len(leaf.DNSNames) != 2 || leaf.DNSNames[1] != "demo.lab" {
		t.Errorf("DNS SANs: %v", leaf.DNSNames)
	}
}

// A second server on the same address must not replace the CA of the one that runs.
func TestAddressInUseLeavesTheCAFile(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	dir := t.TempDir()
	token, ca := filepath.Join(dir, "token"), filepath.Join(dir, "ca.pem")
	os.WriteFile(token, []byte("tok"), 0o600)
	os.WriteFile(ca, []byte("running"), 0o600)
	if err := run([]string{"-listen", ln.Addr().String(), "-token-file", token, "-ca-out", ca}, io.Discard); err == nil {
		t.Fatal("two servers on one address")
	}
	if b, _ := os.ReadFile(ca); string(b) != "running" {
		t.Fatalf("the CA file was replaced: %q", b)
	}
}
