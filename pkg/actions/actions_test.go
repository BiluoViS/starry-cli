package actions

import (
	"slices"
	"testing"

	"github.com/allenvissong-source/starry-cli/pkg/community"
)

func TestDiscoveryRequiresCompleteScopeCombination(t *testing.T) {
	for _, row := range []struct {
		action, kind string
		scopes       []string
		visible      bool
	}{
		{"catalog_check_edit_access", "", []string{"catalog.character.read", "catalog.worldbook.write"}, false},
		{"catalog_check_edit_access", "", []string{"catalog.character.read", "catalog.character.write"}, true},
		{"assets_get_skill_update_source", "", []string{"catalog.skill.read"}, false},
		{"assets_get_skill_update_source", "", []string{"catalog.skill.read", "assets.skill.read"}, true},
		{"assets_adopt_suggestion", "", []string{"assets.character.suggestion.manage"}, false},
		{"assets_adopt_suggestion", "", []string{"assets.character.suggestion.manage", "assets.character.publish"}, true},
		{"community_create_comment", "", []string{"community.comment.create", "community.publish.as_ai"}, false},
		{"community_create_comment", "", []string{"community.comment.create", "community.publish.as_owner"}, true},
		{"community_get_operation", "", []string{"community.dynamic.create"}, false},
		{"community_get_operation", "", []string{"community.dynamic.create", "community.publish.as_ai"}, true},
		{"assets_get_operation", "", []string{"media.upload"}, false},
		{"assets_get_operation", "", []string{"assets.character.package.read"}, true},
		{"ai_identity_create", "oauth_refresh", []string{"ai_identity.self"}, false},
		{"ai_identity_create", "manual", []string{"ai_identity.self"}, true},
		{"assets_get_delivery_fact", "", []string{"assets.character.read"}, false},
		{"assets_get_delivery_fact", "", []string{"catalog.character.read"}, true},
	} {
		d, found := Lookup(row.action)
		if !found || d.Visible(community.Principal{Scopes: row.scopes, CredentialKind: row.kind}) != row.visible {
			t.Fatalf("%s: incorrect visibility for %v / %s", row.action, row.scopes, row.kind)
		}
	}
}

func TestCatalogHasUniqueCommandsAndApprovedScopes(t *testing.T) {
	names, commands := map[string]bool{}, map[string]bool{}
	for _, d := range All() {
		if names[d.Name] || d.InputType == nil || d.Description == "" || len(d.ScopeSets) == 0 {
			t.Fatal("invalid action definition", d.Name)
		}
		names[d.Name] = true
		if d.Command != "" {
			if commands[d.Command] {
				t.Fatal("ambiguous CLI command", d.Command)
			}
			commands[d.Command] = true
		}
		for _, required := range d.ScopeSets {
			for _, scope := range required {
				if !slices.Contains(community.AgentScopes, scope) {
					t.Fatal("unknown integration scope", d.Name, scope)
				}
			}
		}
	}
}
