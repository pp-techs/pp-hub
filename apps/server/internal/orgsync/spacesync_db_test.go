package orgsync_test

import (
	"context"
	"fmt"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/nhatbui/pp-hub/apps/server/internal/orgsync"
	"github.com/nhatbui/pp-hub/apps/server/internal/store"
)

func reloadSpace(t *testing.T, q *store.Queries, id pgtype.UUID) store.Space {
	t.Helper()
	sp, err := q.GetSpace(context.Background(), id)
	if err != nil {
		t.Fatalf("reload space: %v", err)
	}
	return sp
}

// The same fact can arrive first at a sign-in, as an organization missing
// from the token. It must unlink, not make the person a departure.
func TestSignInDoesNotEvictFromASpaceWhoseOrganizationWasDeleted(t *testing.T) {
	q, sp, console, svc := testEnv(t)
	ctx := context.Background()
	space, orgID := linkedSpace(t, q, sp)
	user := consoleAccount(t, q, console, testIssuer, "member")
	if err := svc.ReconcileUser(ctx, user, orgsync.Claims{Organizations: []string{orgID}}); err != nil {
		t.Fatalf("join: %v", err)
	}

	console.missingOrgs[orgID] = true
	if err := svc.ReconcileUser(ctx, user, orgsync.Claims{Organizations: []string{}}); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if err := sp.RequireMember(ctx, space.ID, user.ID); err != nil {
		t.Errorf("deleted organization evicted a member: %v", err)
	}
	if reloadSpace(t, q, space.ID).IdpOrgID.Valid {
		t.Error("space still linked to a deleted organization")
	}
}

// A space deleted here leaves its organization upstream, and its members
// still carry it in their tokens. Their next sign-in must not bring an empty
// space back.
func TestSignInDoesNotRecreateADetachedOrganizationsSpace(t *testing.T) {
	q, _, console, svc := testEnv(t)
	ctx := context.Background()
	user := consoleAccount(t, q, console, testIssuer, "returning")
	orgID := "org-detached-" + user.OidcSub
	if err := q.DetachOrg(ctx, store.DetachOrgParams{OrgID: orgID}); err != nil {
		t.Fatalf("detach: %v", err)
	}
	t.Cleanup(func() { _ = q.ReattachOrg(context.Background(), orgID) })

	if err := svc.ReconcileUser(ctx, user, orgsync.Claims{Organizations: []string{orgID}}); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if _, err := q.GetSpaceByOrgID(ctx, pgtype.Text{String: orgID, Valid: true}); err == nil {
		t.Error("sign-in recreated the space of a detached organization")
	}
}

// The name is the organization's: a space created for an organization takes
// the name the console gives it.
func TestNewMirrorTakesTheOrganizationName(t *testing.T) {
	q, _, console, svc := testEnv(t)
	ctx := context.Background()
	console.orgName = "Renamed Upstream"
	user := consoleAccount(t, q, console, testIssuer, "namer")
	orgID := fmt.Sprintf("org-named-%d", os.Getpid())

	if err := svc.ReconcileUser(ctx, user, orgsync.Claims{Organizations: []string{orgID}}); err != nil {
		t.Fatalf("join: %v", err)
	}
	space, err := q.GetSpaceByOrgID(ctx, pgtype.Text{String: orgID, Valid: true})
	if err != nil {
		t.Fatalf("no space for the organization: %v", err)
	}
	t.Cleanup(func() { _ = q.DeleteSpace(ctx, space.ID) })
	if space.Name != "Renamed Upstream" {
		t.Errorf("space name = %q, want the organization's", space.Name)
	}
}
