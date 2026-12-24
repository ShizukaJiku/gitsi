package devstack

import (
	"bytes"
	"crypto/sha1"
	"crypto/x509"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf16"

	"github.com/ShizukaJiku/gitsi/internal/fsx"
)

// Trust declares the certificate authorities the consumers of remote destinations must accept. gitsi mounts them in every
// consumer and the project says which variable makes its technology read them: gitsi knows none.
type Trust struct {
	File string `json:"file"` // PEM, relative to the manifest
	// Env goes to every consumer of a remote destination, EnvFor to one component. {ca} is the PEM file inside the container and
	// {truststore} the same authorities as a Java truststore (JKS, password "changeit").
	Env    map[string]string            `json:"env"`
	EnvFor map[string]map[string]string `json:"env_for"`

	authorities []*x509.Certificate
}

const (
	trustMount         = "/gitsi-trust"
	trustPEM           = "ca.pem"
	trustJKS           = "truststore.jks"
	trustStorePassword = "changeit"
)

func (t *Trust) load(dir string, m Manifest) error {
	if t == nil {
		return nil
	}
	if !relative(t.File) {
		return errors.New("trust.file must be a file of the project, relative to the manifest")
	}
	raw, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(t.File)))
	if err != nil {
		return fmt.Errorf("trust.file: %w", err)
	}
	for block, rest := pem.Decode(raw); block != nil; block, rest = pem.Decode(rest) {
		if block.Type != "CERTIFICATE" {
			return fmt.Errorf("trust.file %s: it must hold only certificates, and has a %s", t.File, block.Type)
		}
		c, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return fmt.Errorf("trust.file %s: %w", t.File, err)
		}
		t.authorities = append(t.authorities, c)
	}
	if len(t.authorities) == 0 {
		return fmt.Errorf("trust.file %s has no PEM certificate", t.File)
	}
	if err := m.checkComponents(sortedKeys(t.EnvFor)); err != nil {
		return fmt.Errorf("trust.env_for: %w", err)
	}
	for _, set := range append(slices.Collect(maps.Values(t.EnvFor)), t.Env) {
		for key := range set {
			if !environmentKey.MatchString(key) {
				return fmt.Errorf("trust: invalid variable name %q", key)
			}
		}
	}
	return nil
}

// files are what the consumers mount. The same authorities always give the same bytes.
func (t *Trust) files() map[string][]byte {
	var text bytes.Buffer
	for _, c := range t.authorities {
		_ = pem.Encode(&text, &pem.Block{Type: "CERTIFICATE", Bytes: c.Raw}) // a buffer does not fail
	}
	return map[string][]byte{trustPEM: text.Bytes(), trustJKS: javaKeyStore(t.authorities)}
}

// folder is named after its content: other authorities are another mount, which recreates the consumers.
func (t *Trust) folder(work string) string {
	return filepath.Join(work, "trust", fingerprint(t.files()[trustPEM]))
}

func (t *Trust) write(work string) error {
	dir := t.folder(work)
	if err := os.MkdirAll(dir, 0o755); err != nil { // a container may read it as any user, and an authority is public
		return err
	}
	for name, content := range t.files() {
		path := filepath.Join(dir, name)
		if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, content) {
			continue
		}
		if err := fsx.WriteFileAtomic(path, content, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// env is what component receives to use the mounted authorities.
func (t *Trust) env(component string) map[string]string {
	in := strings.NewReplacer("{ca}", trustMount+"/"+trustPEM, "{truststore}", trustMount+"/"+trustJKS)
	out := map[string]string{}
	for _, set := range []map[string]string{t.Env, t.EnvFor[component]} {
		for key, value := range set {
			out[key] = in.Replace(value)
		}
	}
	return out
}

// writeTrust puts the declared authorities where the consumers mount them. Docker does not notice a file that is missing inside a
// mounted folder: a failure here stops the up.
func (e Engine) writeTrust() error {
	if e.Manifest.Trust == nil || len(e.remoteConsumers()) == 0 {
		return nil
	}
	if err := e.Manifest.Trust.write(e.Work); err != nil {
		return fmt.Errorf("write the certificate authorities: %w", err)
	}
	return nil
}

// trustOverridden warns of the variables of trust that a dependency also sets for the same component: the dependency's value wins,
// so that component does not read the authorities.
func (e Engine) trustOverridden(p Plan) []string {
	t := e.Manifest.Trust
	if t == nil {
		return nil
	}
	var out []string
	targets, consumers := e.Manifest.Environments[e.Env].Targets, e.remoteConsumers()
	for _, item := range p.Components {
		if !slices.Contains(consumers, item.Name) {
			continue
		}
		ours := t.env(item.Name)
		for _, name := range sortedKeys(targets) {
			env := targets[name].Bindings[item.Name].Env
			for _, key := range sortedKeys(env) {
				if value, ok := ours[key]; ok && value != env[key] {
					out = append(out, fmt.Sprintf("%s: dependency %s sets %s too, and its value replaces the one of trust: write there both, with the paths %s/%s and %s/%s",
						item.Name, name, key, trustMount, trustPEM, trustMount, trustJKS))
				}
			}
		}
	}
	return out
}

// remoteConsumers are the components that use some remote destination of the environment.
func (e Engine) remoteConsumers() []string {
	targets := e.Manifest.Environments[e.Env].Targets
	var out []string
	for _, name := range sortedKeys(e.Manifest.Components) {
		for destination, t := range targets {
			_, bound := t.Bindings[name]
			if bound || slices.Contains(t.Consumers, name) || slices.Contains(e.Manifest.Components[name].Requires, destination) {
				out = append(out, name)
				break
			}
		}
	}
	return out
}

// untrusted warns of the remote destinations whose certificate comes from an authority containers do not know: the edge verified
// them with its own store, which a company's machine fills, and the hub says which of those authorities are public.
func (e Engine) untrusted(p Plan) []Finding {
	var out []Finding
	targets := e.Manifest.Environments[e.Env].Targets
	for _, item := range p.Components {
		root, err := x509.ParseCertificate(e.CheckedRoots[item.Name])
		if err != nil || item.Kind != "remote" || len(item.Consumers) == 0 {
			continue
		}
		// shortcut: "public" is what this machine's store trusts, so a company authority installed on the hub itself is not reported
		if _, err := root.Verify(x509.VerifyOptions{}); err == nil {
			continue
		}
		if t := e.Manifest.Trust; t != nil && slices.ContainsFunc(t.authorities, root.Equal) {
			continue
		}
		// shortcut: volumes of the dependency are taken as its own certificates, without reading them
		if bound := targets[item.Name].Bindings; !slices.ContainsFunc(item.Consumers, func(c string) bool { return len(bound[c].Volumes) == 0 }) {
			continue
		}
		name := root.Subject.CommonName
		if name == "" {
			name = root.Subject.String()
		}
		out = append(out, Finding{Side: "hub", Level: "warning", Subject: item.Name,
			Message: fmt.Sprintf("%s: its certificate comes from %q, which is not a public authority: %s will refuse it unless its image has that authority",
				item.Name, name, strings.Join(item.Consumers, ", ")),
			Fix: "`gitsi devstack doctor -env " + e.Env + " -ca-out <file>.pem` on the edge writes the authorities; declare that file in trust.file of the manifest"})
	}
	return out
}

// javaKeyStore writes certificates as a JKS truststore, which every Java reads whatever its default type.
func javaKeyStore(certificates []*x509.Certificate) []byte {
	var b bytes.Buffer
	number := func(n uint32) { b.Write(binary.BigEndian.AppendUint32(nil, n)) }
	text := func(s string) { b.Write(binary.BigEndian.AppendUint16(nil, uint16(len(s)))); b.WriteString(s) }
	number(0xFEEDFEED)
	number(2) // format version
	number(uint32(len(certificates)))
	for i, c := range certificates {
		number(2) // a trusted certificate
		text(fmt.Sprintf("gitsi-%d", i))
		b.Write(make([]byte, 8)) // creation date: fixed, so the same authorities give the same file
		text("X.509")
		number(uint32(len(c.Raw)))
		b.Write(c.Raw)
	}
	sum := sha1.New() // the format's own integrity check, not a protection
	for _, unit := range utf16.Encode([]rune(trustStorePassword)) {
		sum.Write(binary.BigEndian.AppendUint16(nil, unit))
	}
	sum.Write([]byte("Mighty Aphrodite"))
	sum.Write(b.Bytes())
	return sum.Sum(b.Bytes())
}
