package auth

import (
	"encoding/json"
	"strings"

	"github.com/nhatbui/pp-hub/apps/server/internal/config"
	"github.com/nhatbui/pp-hub/apps/server/internal/orgsync"
)

// parseOrgClaims reads the organization claims out of a decoded token under
// the names the deployment configured, so any OIDC provider that can emit
// them works.
//
// nil means the organizations claim was absent, which is not the same as
// present and empty: empty is the provider saying "no organizations" and
// leaving every linked space is the right reading of it, while absent means
// the provider was not set up to send the claim, and reading that as "left
// everything" would evict every member at their next sign-in.
//
// The roles and names claims are optional: missing, everybody is a plain
// member and a new space is named after its organization id.
func parseOrgClaims(raw map[string]json.RawMessage, s config.OrgClaimSettings) *orgsync.Claims {
	orgs, ok := stringList(raw[s.Orgs])
	if !ok {
		return nil
	}
	claims := &orgsync.Claims{Organizations: orgs}
	if s.Roles != "" {
		claims.OrganizationRoles, _ = stringList(raw[s.Roles])
	}
	if s.Names != "" {
		claims.OrganizationNames = stringMap(raw[s.Names])
	}
	return claims
}

// stringList decodes a claim that is an array of strings, or a single string
// (some providers send one group that way). ok is false for an absent, null
// or differently shaped claim; a present empty array is a non-nil empty slice.
func stringList(raw json.RawMessage) (list []string, ok bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, false
	}
	if err := json.Unmarshal(raw, &list); err == nil {
		if list == nil {
			list = []string{}
		}
		return list, true
	}
	var one string
	if err := json.Unmarshal(raw, &one); err == nil {
		one = strings.TrimSpace(one)
		if one == "" {
			return []string{}, true
		}
		return []string{one}, true
	}
	return nil, false
}

// stringMap decodes a claim that is an object of string values; anything
// else is no names at all.
func stringMap(raw json.RawMessage) map[string]string {
	if len(raw) == 0 {
		return nil
	}
	var out map[string]string
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil
	}
	return out
}
