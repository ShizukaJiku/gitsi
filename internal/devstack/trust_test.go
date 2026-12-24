package devstack

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func authority(t *testing.T, name string) *x509.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name}, NotBefore: time.Now().Add(-time.Hour),
		NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	raw, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	c, err := x509.ParseCertificate(raw)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

const trustDeps = `,"routing":{"proxy":"proxy","routes":{}},"dependencies":{"mq":{"listen":19192,"check":{"kind":"tcp"},"dev":{"address":"MQ_ADDR"}}}`

func readTrusting(t *testing.T, trust string, files map[string][]byte) (Manifest, error) {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	body := strings.Replace(manifestWith(`{}`, trustDeps+`,"trust":`+trust), `"uses":["mq"]`, `"requires":["mq"]`, 1)
	file := filepath.Join(dir, "devstack.yml")
	if err := os.WriteFile(file, []byte(`{"x-devstack":{`+body+`}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return Read(t.Context(), nil, file)
}

func TestTrustReachesOnlyTheConsumersOfRemoteDestinations(t *testing.T) {
	root := authority(t, "Example Corp Root")
	text := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: root.Raw})
	m, err := readTrusting(t, `{"file":"corp.pem","env":{"NODE_EXTRA_CA_CERTS":"{ca}"},"env_for":{"app":{"JAVA_OPTS":"-Dstore={truststore}"}}}`, map[string][]byte{"corp.pem": text})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(m.ProjectFiles(), " "), "corp.pem") {
		t.Error("the file must travel with the project")
	}
	e := Engine{Manifest: m, Env: "dev", Work: t.TempDir()}
	file := e.generatedFile("g")
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var model struct {
		Services map[string]struct {
			Environment map[string]string
			Volumes     []string
		}
	}
	if err := json.Unmarshal(raw, &model); err != nil {
		t.Fatal(err)
	}
	app := model.Services["app"]
	if len(model.Services) != 1 || app.Environment["NODE_EXTRA_CA_CERTS"] != "/gitsi-trust/ca.pem" || app.Environment["JAVA_OPTS"] != "-Dstore=/gitsi-trust/truststore.jks" || len(app.Volumes) != 1 {
		t.Fatalf("%s", raw)
	}
	source := strings.TrimSuffix(app.Volumes[0], ":/gitsi-trust:ro")
	if got, err := os.ReadFile(filepath.Join(source, "ca.pem")); err != nil || string(got) != string(text) {
		t.Errorf("%q %v", got, err)
	}
	if got, err := os.ReadFile(filepath.Join(source, "truststore.jks")); err != nil || !strings.Contains(string(got), string(root.Raw)) {
		t.Errorf("truststore: %v", err)
	}
	e.Env = "local"
	if got := e.generatedOverride("g"); got != nil {
		t.Errorf("nothing is remote in local: %s", got)
	}
}

func TestTrustFileIsCheckedWhenTheManifestIsRead(t *testing.T) {
	key := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte("x")})
	for trust, want := range map[string]string{
		`{"file":"gone.pem"}`:      "trust.file",
		`{"file":"../out.pem"}`:    "relative to the manifest",
		`{"file":"empty.pem"}`:     "has no PEM certificate",
		`{"file":"key.pem"}`:       "it must hold only certificates",
		`{"file":"x","files":"x"}`: "unknown field",
	} {
		if _, err := readTrusting(t, trust, map[string][]byte{"empty.pem": nil, "key.pem": key}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", trust, err, want)
		}
	}
}

func TestUntrustedNamesTheAuthorityUntilItIsDeclared(t *testing.T) {
	root := authority(t, "Example Corp Root")
	p := Plan{Components: []Planned{{Name: "mq", Kind: "remote", Consumers: []string{"app"}}}}
	e := Engine{Env: "dev", CheckedRoots: map[string][]byte{"mq": root.Raw}, Manifest: Manifest{Environments: map[string]Environment{"dev": {Targets: map[string]Target{"mq": {}}}}}}
	if got := e.untrusted(p); len(got) != 1 || got[0].Level != "warning" || !strings.Contains(got[0].Message, `"Example Corp Root"`) || !strings.Contains(got[0].Message, "app") {
		t.Fatalf("%+v", got)
	}
	e.Manifest.Trust = &Trust{authorities: []*x509.Certificate{authority(t, "Another")}}
	if got := e.untrusted(p); len(got) != 1 {
		t.Fatalf("another authority is not that one: %+v", got)
	}
	e.Manifest.Trust.authorities = append(e.Manifest.Trust.authorities, root)
	if got := e.untrusted(p); len(got) != 0 {
		t.Fatalf("%+v", got)
	}
	e.Manifest.Trust = nil
	e.Manifest.Environments["dev"].Targets["mq"] = Target{Bindings: map[string]Binding{"app": {Volumes: []string{"./certs:/certs"}}}}
	if got := e.untrusted(p); len(got) != 0 {
		t.Fatalf("its consumers mount their own: %+v", got)
	}
}

func TestTrustSaysWhenADependencyReplacesItsVariableAndWhenItCannotBeWritten(t *testing.T) {
	root := authority(t, "Example Corp Root")
	text := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: root.Raw})
	m, err := readTrusting(t, `{"file":"corp.pem","env":{"JAVA_OPTS":"-Dstore={truststore}"}}`, map[string][]byte{"corp.pem": text})
	if err != nil {
		t.Fatal(err)
	}
	e := Engine{Manifest: m, Env: "dev", Work: t.TempDir()}
	p := Plan{Components: []Planned{{Name: "app"}}}
	if got := e.trustOverridden(p); got != nil {
		t.Errorf("%q", got)
	}
	mq := m.Environments["dev"].Targets["mq"]
	mq.Bindings = map[string]Binding{"app": {Env: map[string]string{"JAVA_OPTS": "-Dmq=1"}}}
	m.Environments["dev"].Targets["mq"] = mq
	if got := e.trustOverridden(p); len(got) != 1 || !strings.Contains(got[0], "dependency mq sets JAVA_OPTS") {
		t.Errorf("%q", got)
	}
	if err := e.writeTrust(); err != nil {
		t.Fatal(err)
	}
	e.Work = filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(e.Work, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := e.writeTrust(); err == nil {
		t.Error("up must not start anything without the authorities")
	}
}
