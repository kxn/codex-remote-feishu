package acp

import "testing"

func TestPermissionApprovalSelectsAdvertisedOptionByKind(t *testing.T) {
	for _, test := range []struct {
		name    string
		options []permissionOption
		want    string
	}{
		{"arbitrary once id", []permissionOption{{ID: "deny-this", Kind: "reject_once"}, {ID: "approve-this-change", Kind: "allow_once"}}, "approve-this-change"},
		{"session only", []permissionOption{{ID: "deny-this", Kind: "reject_once"}, {ID: "approve-session", Kind: "allow_always"}}, "approve-session"},
		{"kind overrides arbitrary ids", []permissionOption{{ID: "once", Kind: "reject_once"}, {ID: "reject", Kind: "allow_always"}}, "reject"},
		{"prefer once", []permissionOption{{ID: "approve-session", Kind: "allow_always"}, {ID: "approve-this-change", Kind: "allow_once"}}, "approve-this-change"},
	} {
		t.Run(test.name, func(t *testing.T) {
			for _, response := range []map[string]any{{"approved": true}, {"decision": "accept"}} {
				if got := resolvePermissionOptionIDWithOptions(response, test.options); got != test.want {
					t.Fatalf("selected %q want %q", got, test.want)
				}
			}
		})
	}
}

func TestPermissionDeclineUsesAdvertisedKind(t *testing.T) {
	options := []permissionOption{{ID: "reject", Kind: "allow_always"}, {ID: "choice-42", Kind: "reject_once"}}
	if got := resolvePermissionOptionIDWithOptions(map[string]any{"approved": false}, options); got != "choice-42" {
		t.Fatalf("decline selected %q", got)
	}
	if got := deepseekPermissionFallbackOptionID(options[:1], false); got != "" {
		t.Fatalf("invented decline option %q", got)
	}
}
