package provision

import (
	"slices"
	"strings"
	"testing"
)

func TestMergeSSHConfigKeepsOthersAndReplacesAManualBlock(t *testing.T) {
	existing := strings.Split("Host other\n    HostName x.y\n\nHost gitsi-hub\n    HostName stale\n    User stale\n\nHost final\n    HostName z", "\n")
	block := HostBlock("gitsi-hub", "192.0.2.3", "user", 0, `C:\Users\u\.ssh\k`)
	got := strings.Join(MergeSSHConfig(existing, "gitsi-hub", block), "\n")

	for _, want := range []string{"Host other", "HostName x.y", "Host final", "HostName z", "HostName 192.0.2.3", "IdentityFile C:/Users/u/.ssh/k"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "stale") {
		t.Errorf("the hand-written block was not removed:\n%s", got)
	}
	if strings.Count(got, "Host gitsi-hub") != 1 {
		t.Errorf("there must be a single gitsi-hub block:\n%s", got)
	}
}

// The block declares only the configured alias. What says to ignore the option older clients do not know is for every host: ssh reads
// the whole file whichever host it goes to, and a client that finds an option it does not know refuses them all.
func TestHostBlockDeclaresOnlyTheConfiguredAlias(t *testing.T) {
	b := HostBlock("gitsi-hub", "h", "u", 0, "k")
	want := []string{blockStart, "Host *", "    IgnoreUnknown WarnWeakCrypto,UseKeychain", "Host gitsi-hub"}
	if !slices.Equal(b[:4], want) || strings.Count(strings.Join(b, "\n"), "Host ") != 2 {
		t.Fatalf("%q", b)
	}
}

func TestMergeSSHConfigIdempotent(t *testing.T) {
	block := HostBlock("gitsi-hub", "h", "u", 2222, "k")
	once := MergeSSHConfig(nil, "gitsi-hub", block)
	twice := MergeSSHConfig(once, "gitsi-hub", block)
	if strings.Join(once, "\n") != strings.Join(twice, "\n") {
		t.Fatalf("it is not idempotent:\n%v\n---\n%v", once, twice)
	}
	if !strings.Contains(strings.Join(once, "\n"), "Port 2222") {
		t.Fatal("the port is missing")
	}
}

func TestHostBlockHasNoReverseForwarding(t *testing.T) {
	b := strings.Join(HostBlock("a", "h", "u", 0, "k"), "\n")
	for _, bad := range []string{"RemoteForward", "ForwardAgent yes", "GatewayPorts"} {
		if strings.Contains(b, bad) {
			t.Fatalf("the block must not contain %q", bad)
		}
	}
}

// A block whose closing marker was removed by hand: only the marker and gitsi's own host go, never the rest of the file.
func TestMergeSSHConfigKeepsTheRestWithoutAnEndMarker(t *testing.T) {
	block := HostBlock("gitsi-hub", "192.0.2.1", "u", 0, "k")
	for name, existing := range map[string][]string{
		"no end marker":        {blockStart, "Host gitsi-hub", "    HostName 192.0.2.9", "Host work", "    User ana"},
		"a later block has it": {blockStart, "Host gitsi-hub", "Host work", "    User ana", blockStart, "Host gitsi-hub", blockEnd},
	} {
		got := MergeSSHConfig(existing, "gitsi-hub", block)
		want := append([]string{"Host work", "    User ana", ""}, block...)
		if !slices.Equal(got, want) {
			t.Errorf("%s: %q", name, got)
		}
	}
}

// Indentation is optional in ssh_config: a hand-written block ends at the next Host or Match, not at the first unindented line,
// and the comments above that next one stay with it.
func TestMergeSSHConfigReplacesAnUnindentedManualBlock(t *testing.T) {
	block := HostBlock("gitsi-hub", "192.0.2.1", "u", 0, "k")
	existing := []string{"Host work", "User ana", "Host gitsi-hub", "HostName 192.0.2.9", "# old note", "User bob", "", "# the other one", "host other", "User cal"}
	want := append([]string{"Host work", "User ana", "# the other one", "host other", "User cal", ""}, block...)
	if got := MergeSSHConfig(existing, "gitsi-hub", block); !slices.Equal(got, want) {
		t.Fatalf("%q", got)
	}
	got := MergeSSHConfig([]string{"Host gitsi-hub", "User bob", "MATCH user ana", "Port 2"}, "gitsi-hub", block)
	if !slices.Equal(got, append([]string{"MATCH user ana", "Port 2", ""}, block...)) {
		t.Fatalf("%q", got)
	}
}
