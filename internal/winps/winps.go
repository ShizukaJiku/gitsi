// Package winps starts Windows PowerShell (powershell.exe) with an environment that does not inherit PowerShell 7's modules.
//
// When gitsi runs from PowerShell 7 it inherits its PSModulePath, which lists PowerShell 7's modules first. A powershell.exe
// (5.1) started with that environment tries to load them and fails on basic cmdlets (Get-FileHash, Get-ExecutionPolicy,
// Add-Type). PowerShell 7 fixes the variable when it starts powershell.exe itself; an external program like gitsi must do it.
package winps

import (
	"context"
	"os"
	"os/exec"
	"strings"
)

// The firewall rule gitsi's hub keeps for SSH. They only read, and print nothing when the rule does not exist (-Name with a wildcard
// is not an error then). `setup hub` and `doctor` share them.
const (
	// SSHRuleAddresses prints the addresses the rule admits, one per line.
	SSHRuleAddresses = `$ErrorActionPreference = 'Stop'
Get-NetFirewallRule -Name 'gitsi-ssh*' | Where-Object { $_.Name -eq 'gitsi-ssh' } | Get-NetFirewallAddressFilter | ForEach-Object { $_.RemoteAddress }`
	// SSHRulePort prints the port it opens.
	SSHRulePort = `$ErrorActionPreference = 'Stop'
Get-NetFirewallRule -Name 'gitsi-ssh*' | Where-Object { $_.Name -eq 'gitsi-ssh' } | Get-NetFirewallPortFilter | ForEach-Object { $_.LocalPort }`
	// OtherSSHRules prints the names of the other enabled rules that open the same port.
	// shortcut: a rule for a range of ports, for every port or for sshd.exe is not found; widen it if one turns up.
	OtherSSHRules = `$ErrorActionPreference = 'Stop'
$port = (Get-NetFirewallRule -Name 'gitsi-ssh*' | Where-Object { $_.Name -eq 'gitsi-ssh' } | Get-NetFirewallPortFilter).LocalPort
if ($port) {
  Get-NetFirewallPortFilter -Protocol TCP | Where-Object { $_.LocalPort -contains $port } | Get-NetFirewallRule |
    Where-Object { $_.Name -ne 'gitsi-ssh' -and $_.Direction -eq 'Inbound' -and $_.Enabled -eq 'True' -and $_.Action -eq 'Allow' } |
    ForEach-Object { $_.Name }
}`
)

// Env returns environ without PSModulePath: without the variable, each PowerShell (5.1 or 7) builds its own default. It suits
// any child process; the variable is irrelevant to anything that is not PowerShell.
func Env(environ []string) []string {
	out := make([]string, 0, len(environ))
	for _, kv := range environ {
		if k, _, _ := strings.Cut(kv, "="); strings.EqualFold(k, "PSModulePath") {
			continue
		}
		out = append(out, kv)
	}
	return out
}

var quotes = strings.NewReplacer("'", "''", "\u2018", "\u2018\u2018", "\u2019", "\u2019\u2019", "\u201a", "\u201a\u201a", "\u201b", "\u201b\u201b")

// Quote writes s as a PowerShell string in single quotes. PowerShell also ends such a string at a typographic single quote.
func Quote(s string) string { return "'" + quotes.Replace(s) + "'" }

// Command builds powershell.exe with args and the process environment cleaned (Env).
func Command(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "powershell.exe", args...)
	cmd.Env = Env(os.Environ())
	return cmd
}
