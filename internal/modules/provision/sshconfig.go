package provision

import (
	"fmt"
	"regexp"
	"strings"
)

const (
	blockStart = "# >>> gitsi >>>"
	blockEnd   = "# <<< gitsi <<<"
)

// quoteIfSpaces quotes a path with spaces: ssh_config splits arguments on spaces (C:/Users/Jane Doe/...).
func quoteIfSpaces(p string) string {
	if strings.ContainsAny(p, " \t") && !strings.Contains(p, `"`) {
		return `"` + p + `"`
	}
	return p
}

// HostBlock generates the ~/.ssh/config block to reach the hub (used by git through the alias). Client only: no ForwardAgent, no
// RemoteForward.
func HostBlock(alias, host, user string, port int, keyFile string) []string {
	b := []string{
		blockStart,
		"Host *", // an older client reads the options of every host, and refuses them all for one it does not know
		"    IgnoreUnknown WarnWeakCrypto,UseKeychain",
		"Host " + alias,
		"    HostName " + host,
		"    User " + user,
	}
	if port != 0 {
		b = append(b, fmt.Sprintf("    Port %d", port))
	}
	b = append(b,
		"    IdentityFile "+quoteIfSpaces(strings.ReplaceAll(keyFile, `\`, "/")),
		"    IdentitiesOnly yes",
		"    StrictHostKeyChecking accept-new",
		"    ServerAliveInterval 30",
		"    ForwardAgent no",
		"    ForwardX11 no",
		"    WarnWeakCrypto no",
		blockEnd,
	)
	return b
}

// sectionRe starts a new section of ssh_config: what ends a Host block, whatever the indentation.
var sectionRe = regexp.MustCompile(`(?i)^\s*(host|match)(\s|=)`)

// MergeSSHConfig keeps everything that is not gitsi's: it removes the marked block and also a hand-written "Host <alias>" block
// (up to the next Host or Match; if it stayed, ssh would use the first one), and appends the new block at the end. The comments
// right above that next section are its own and stay.
func MergeSSHConfig(existing []string, alias string, block []string) []string {
	hostRe := regexp.MustCompile(`^\s*(?i:Host)\s+` + regexp.QuoteMeta(alias) + `\s*$`)
	var kept, comments []string // comments: those seen last inside a hand-written block
	mode := ""
	for i, l := range existing {
		switch mode {
		case "marked":
			if strings.HasPrefix(l, blockEnd) {
				mode = ""
			}
			continue
		case "manual":
			text := strings.TrimSpace(l)
			switch {
			case sectionRe.MatchString(l) || strings.HasPrefix(l, blockStart):
				mode = ""
				if !strings.HasPrefix(l, blockStart) {
					kept = append(kept, comments...)
				}
				comments = nil
			case strings.HasPrefix(text, "#"):
				comments = append(comments, l)
				continue
			default:
				if text != "" {
					comments = nil // they were inside the block
				}
				continue
			}
		}
		if strings.HasPrefix(l, blockStart) {
			// Without its closing marker (removed by hand) it does not discard "to the end", which would lose the user's other
			// hosts: only the marker goes, and gitsi's host below it as a hand-written block.
			if blockCloses(existing[i+1:]) {
				mode = "marked"
			}
			continue
		}
		if hostRe.MatchString(l) {
			mode = "manual"
			continue
		}
		kept = append(kept, l)
	}
	kept = append(kept, comments...) // at the end of the file: nothing says they were the block's
	for len(kept) > 0 && strings.TrimSpace(kept[len(kept)-1]) == "" {
		kept = kept[:len(kept)-1]
	}
	if len(kept) > 0 {
		kept = append(kept, "")
	}
	return append(kept, block...)
}

// blockCloses reports whether the closing marker comes before any other opening one.
func blockCloses(lines []string) bool {
	for _, l := range lines {
		switch {
		case strings.HasPrefix(l, blockEnd):
			return true
		case strings.HasPrefix(l, blockStart):
			return false
		}
	}
	return false
}
