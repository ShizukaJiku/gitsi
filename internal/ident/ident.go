// Package ident is the one rule for how an edge names itself on the hub: user@machine, and each of the two parts alone.
package ident

import (
	"regexp"
	"strings"
)

var (
	// part is a machine or a user name as a watch session sends it. An edge before 3.11 may put '@' in one.
	part = regexp.MustCompile(`^[A-Za-z0-9._@-]{1,64}$`)
	// full is user@machine: neither part holds an '@', so the two can be told apart.
	full = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}@[A-Za-z0-9._-]{1,64}$`)
)

// Part reports whether s is a machine or a user name.
func Part(s string) bool { return part.MatchString(s) }

// Valid reports whether s is an identity, user@machine.
func Valid(s string) bool { return full.MatchString(s) }

// Named reports whether s names an edge where a plain name chosen by hand is also accepted: an identity, or one name that
// starts with a letter or a digit (never an option, "." or "..").
func Named(s string) bool {
	return Valid(s) || Part(s) && !strings.ContainsRune("._@-", rune(s[0]))
}
