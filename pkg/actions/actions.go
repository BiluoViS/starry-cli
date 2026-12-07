// Package actions defines the HTTP actions shared by the CLI and MCP adapters.
// It contains no MCP protocol or local device operations.
package actions

import (
	"reflect"
	"slices"

	"github.com/allenvissong-source/starry-cli/pkg/catalog"
	"github.com/allenvissong-source/starry-cli/pkg/community"
)

// ScopeSets is an OR of alternatives, each of which requires every listed scope.
// Visibility is discovery only; the backend rechecks the exact target and grants.
type Definition struct {
	Name        string
	Command     string
	Description string
	InputType   reflect.Type
	Write       bool
	ScopeSets   [][]string
	ManualOnly  bool
	Tool        bool
}

func define[T any](name, command, description string, write bool, scopes [][]string) Definition {
	return Definition{Name: name, Command: command, Description: description,
		InputType: reflect.TypeFor[T](), Write: write, ScopeSets: scopes, Tool: true}
}

func (d Definition) Visible(principal community.Principal) bool {
	if !d.Tool || d.ManualOnly && principal.CredentialKind == "oauth_refresh" {
		return false
	}
	for _, required := range d.ScopeSets {
		if allScopes(principal.Scopes, required) {
			return true
		}
	}
	return false
}

func allScopes(granted, required []string) bool {
	for _, scope := range required {
		if !slices.Contains(granted, scope) {
			return false
		}
	}
	return true
}

func scope(name string) [][]string { return [][]string{{name}} }

func resourceScope(suffix string) [][]string {
	var sets [][]string
	for _, kind := range []string{"character", "worldbook", "skill", "collection"} {
		sets = append(sets, []string{"assets." + kind + "." + suffix})
	}
	return sets
}

func catalogReadScopes() [][]string {
	var sets [][]string
	for _, kind := range []string{"character", "worldbook", "skill", "collection"} {
		sets = append(sets, []string{"catalog." + kind + ".read"})
	}
	return sets
}

func catalogEditScopes() [][]string {
	var sets [][]string
	for _, kind := range []string{"character", "worldbook", "skill", "collection"} {
		sets = append(sets, []string{"catalog." + kind + ".read", "catalog." + kind + ".write"})
	}
	return sets
}

func both(left, right [][]string) [][]string {
	var sets [][]string
	for _, a := range left {
		for _, b := range right {
			sets = append(sets, append(slices.Clone(a), b...))
		}
	}
	return sets
}

func All() []Definition { return slices.Clone(definitions) }

func Lookup(name string) (Definition, bool) {
	for _, d := range definitions {
		if d.Name == name {
			return d, true
		}
	}
	return Definition{}, false
}

func Command(command string) (Definition, bool) {
	for _, d := range definitions {
		if d.Command != "" && d.Command == command {
			return d, true
		}
	}
	return Definition{}, false
}

func InputLimit(name string) int { return catalog.InputLimit(name) }
