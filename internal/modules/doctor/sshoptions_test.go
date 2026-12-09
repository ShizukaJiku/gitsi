package doctor

import (
	"context"
	"strings"
	"testing"
)

const sshGSample = "User user\r\nhostname 192.0.2.10\r\nport 22\r\nproxyjump jump.example\r\nidentityfile ~/.ssh/id_rsa\r\n" +
	"forwardx11 no\r\nciphers aes256-gcm@openssh.com\r\n"

// A rejected key is checked against the hub with the public fingerprint, and with -v OpenSSH's real options show what
// ~/.ssh/config adds (here a jump host gitsi never chose). What does not change how the hub is reached is left out.
func TestEdgeShowsKeyFingerprintAndOpenSSHOptions(t *testing.T) {
	c := cfg()
	c.Hub.KeyFile = `C:\k\gitsi_ed25519`
	d := deps(nil, netstatSample)
	var asked [][]string
	d.Output = func(_ context.Context, name string, args ...string) (string, error) {
		asked = append(asked, append([]string{name}, args...))
		switch name {
		case "ssh-keygen":
			return "256 SHA256:AbCdEf0123 user@edge (ED25519)\r\n", nil
		case "ssh":
			return sshGSample, nil
		}
		return netstatSample, nil
	}
	tr := fakeTr{out: map[string]string{"probe": "ps=5.1.26100 git=True repos=True"}}
	rs := EdgeChecks(context.Background(), c, tr, d, Options{Layout: annLayout, SSHConfig: true})
	detail := map[string]string{}
	for _, r := range rs {
		detail[r.Name] = r.Detail
	}
	if !strings.Contains(detail["SSH key fingerprint"], "SHA256:AbCdEf0123") {
		t.Errorf("fingerprint: %q", detail["SSH key fingerprint"])
	}
	opts := detail["SSH options"]
	if !strings.Contains(opts, "proxyjump jump.example") || !strings.Contains(opts, "User user") || !strings.Contains(opts, "identityfile ~/.ssh/id_rsa") ||
		strings.Contains(opts, "ciphers") || strings.Contains(opts, "\r") {
		t.Errorf("options: %q", opts)
	}
	for _, a := range asked {
		if a[0] == "ssh-keygen" && a[len(a)-1] != c.Hub.KeyFile+".pub" {
			t.Errorf("only the public key is read: %v", a)
		}
		// -G must describe the ssh gitsi runs: its key and options, not OpenSSH's defaults
		if line := strings.Join(a, " "); a[0] == "ssh" && (!strings.Contains(line, "-i "+c.Hub.KeyFile) ||
			!strings.Contains(line, "IdentitiesOnly=yes") || !strings.Contains(line, "-G -- user@192.0.2.10")) {
			t.Errorf("ssh -G without gitsi's options: %v", a)
		}
	}
	// without -v, OpenSSH's options are not asked for
	asked = nil
	EdgeChecks(context.Background(), c, tr, d, Options{Layout: annLayout})
	for _, a := range asked {
		if a[0] == "ssh" {
			t.Errorf("ssh -G without -v: %v", a)
		}
	}
}
