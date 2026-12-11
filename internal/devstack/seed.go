package devstack

import (
	"errors"
	"fmt"
	"net"
	"strings"
)

// TargetSeed says how to copy a remote destination's data into its local stand-in. It names the edge variables that hold the
// parts of the connection, the same way a check names its tls/path variables, so the engine stays free of any one technology:
// the commands per kind live in the movers table below.
type TargetSeed struct {
	Kind        string   `json:"kind"`
	DatabaseVar string   `json:"database_var"`
	UserVar     string   `json:"user_var"`
	Schemas     []string `json:"schemas,omitempty"`
	// LoadHint is what to do with the dump on the hub, written by the author ({database} is filled). The project's own loader
	// (a folder convention, an init step) is not the engine's to know.
	LoadHint string `json:"load_hint,omitempty"`
}

// mover is the per-kind data a seed needs: the throwaway image that carries the client tools, the extract command run on the
// edge against the real destination, and, when the destination's address needs a minted token as its password, the scope to
// ask the edge's token provider for. No technology name lives outside this table.
type mover struct {
	image      string
	extract    string // filled with {host} {port} {db} {user} {schemas} {out}
	tokenScope string // non-empty: PGPASSWORD is an access token for this scope (Azure Entra passwordless)
}

var movers = map[string]mover{
	"postgres": {
		image:      "postgres:18-alpine",
		extract:    `pg_dump "host={host} port={port} dbname={db} user={user} sslmode=require" --schema-only --no-owner --no-privileges {schemas} -f /out/{out}`,
		tokenScope: "https://ossrdbms-aad.database.windows.net/.default",
	},
}

func (s TargetSeed) validate() error {
	if _, ok := movers[s.Kind]; !ok {
		return fmt.Errorf("unknown seed kind %q", s.Kind)
	}
	for _, key := range []string{s.DatabaseVar, s.UserVar} {
		if !variablePattern.MatchString(key) {
			return errors.New("seed needs a database_var and a user_var")
		}
	}
	for _, schema := range s.Schemas {
		if !namePattern.MatchString(schema) {
			return fmt.Errorf("invalid seed schema %q", schema)
		}
	}
	return nil
}

// SeedKeys reports the edge variables a seeded destination reads, so config asks for them on the edge like a check's.
func (s TargetSeed) keys() []string { return []string{s.DatabaseVar, s.UserVar} }

// SeedScripts builds, from the destination and the edge's values, the extract script to run on the edge (its connection and
// password already filled) and the load line to print for the hub. It fills values from the edge, so load the edge values
// first; it is otherwise pure, so tests drive it in memory.
func (e Engine) SeedScripts(name string, t Target) (extract, load string, err error) {
	if t.Seed == nil {
		return "", "", fmt.Errorf("%s has no seed block", name)
	}
	s := *t.Seed
	m := movers[s.Kind]
	host, port, err := net.SplitHostPort(e.EdgeValue(t.AddressVar))
	if err != nil {
		return "", "", fmt.Errorf("%s: edge variable %s must be host:port", name, t.AddressVar)
	}
	db, user := e.EdgeValue(s.DatabaseVar), e.EdgeValue(s.UserVar)
	if db == "" || user == "" {
		return "", "", fmt.Errorf("%s: set %s and %s on the edge first", name, s.DatabaseVar, s.UserVar)
	}
	var schemas []string
	for _, schema := range s.Schemas {
		schemas = append(schemas, "-n "+schema)
	}
	out := db + "-schema.sql"
	cmd := strings.NewReplacer("{host}", host, "{port}", port, "{db}", db, "{user}", user,
		"{schemas}", strings.Join(schemas, " "), "{out}", out).Replace(m.extract)

	// The extract runs the client tools from a throwaway container, so the edge installs nothing. ASCII and non-fatal, per the
	// edge-script rules. ${PWD} is where the dump lands.
	var b strings.Builder
	b.WriteString("# Extract " + name + " from DEV. Run on the edge, in the folder the dump should land in.\n")
	if m.tokenScope != "" {
		b.WriteString("$env:PGPASSWORD = (azd auth token --scope " + m.tokenScope + " --output json | ConvertFrom-Json).token\n")
		b.WriteString("if (-not $env:PGPASSWORD) { Write-Host 'azd auth token failed: run azd auth login'; return }\n")
	}
	b.WriteString("docker run --rm -e PGPASSWORD -v ${PWD}:/out " + m.image + " " + cmd + "\n")
	extract = b.String()

	load = s.LoadHint
	if load == "" {
		load = "load " + out + " into the local destination"
	}
	load = strings.ReplaceAll(load, "{database}", db)
	return extract, load, nil
}
