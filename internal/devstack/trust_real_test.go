package devstack

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A self-signed CA placed in the gateway's proxy-ca folder ends up trusted by a Maven build's JVM, and the mechanism is a
// no-op without one.
func TestJavaTrustStoreImportsTheHubAdministratorsCAs(t *testing.T) {
	jdk := os.Getenv("JDK_21")
	if jdk == "" {
		t.Skip("set JDK_21 to a real JDK to run this")
	}
	gatewayDir := t.TempDir()
	t.Setenv("GITSI_GATEWAY_DIR", gatewayDir)

	if files, err := trustedCAFiles(); err != nil || len(files) != 0 {
		t.Fatalf("an empty folder must offer nothing: %v %v", files, err)
	}

	caDir := filepath.Join(gatewayDir, "proxy-ca")
	if err := os.MkdirAll(caDir, 0o700); err != nil {
		t.Fatal(err)
	}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	template := x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "gitsi test CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, KeyUsage: x509.KeyUsageCertSign, BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, &template, &template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	pemPath := filepath.Join(caDir, "test.crt")
	f, err := os.Create(pemPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := pem.Encode(f, &pem.Block{Type: "CERTIFICATE", Bytes: der}); err != nil {
		t.Fatal(err)
	}
	f.Close()

	if files, err := trustedCAFiles(); err != nil || len(files) != 1 || files[0] != pemPath {
		t.Fatalf("the folder's certificate must be offered: %v %v", files, err)
	}

	e := Engine{Work: t.TempDir(), Run: Exec}
	trustStore, cleanup, err := e.javaTrustStore(context.Background(), jdk)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if trustStore == "" {
		t.Fatal("expected a trust store path")
	}
	if _, err := os.Stat(trustStore); err != nil {
		t.Fatal(err)
	}
	keytool := filepath.Join(jdk, "bin", "keytool.exe")
	out, err := exec.Command(keytool, "-list", "-v", "-keystore", trustStore, "-storepass", "changeit", "-alias", "gitsi-proxy-0").CombinedOutput()
	if err != nil || !strings.Contains(string(out), "gitsi test CA") {
		t.Fatalf("the imported CA must be listed: %v %s", err, out)
	}
	cleanup()
	if _, err := os.Stat(trustStore); !os.IsNotExist(err) {
		t.Fatal("cleanup must remove the trust store copy")
	}

	// no CAs: the mechanism does nothing
	t.Setenv("GITSI_GATEWAY_DIR", t.TempDir())
	if ts, _, err := e.javaTrustStore(context.Background(), jdk); err != nil || ts != "" {
		t.Fatalf("without CAs there is nothing to do: %q %v", ts, err)
	}
	if ts, _, err := e.javaTrustStore(context.Background(), ""); err != nil || ts != "" {
		t.Fatalf("without a JDK there is nothing to do: %q %v", ts, err)
	}
}
