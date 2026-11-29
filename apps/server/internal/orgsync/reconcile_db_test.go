package orgsync_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nhatbui/pp-hub/apps/server/internal/config"
	"github.com/nhatbui/pp-hub/apps/server/internal/orgsync"
	"github.com/nhatbui/pp-hub/apps/server/internal/spaces"
	"github.com/nhatbui/pp-hub/apps/server/internal/store"
)

// Reconciliation is a diff between an HTTP response and several tables, and
// the tables are the half that can go wrong invisibly — a revoked member who
// keeps a group row still holds every grant that group carries. So this runs
// against a real Postgres and a real HTTP server, and skips loudly without
// one:
//
//	PP_TEST_DATABASE_URL=postgres://pphub:pphub@localhost:5433/pphub go test ./internal/orgsync/
const testIssuer = "https://console.test"

// fakeConsole serves the pp-cloud-console calls sign-in and the per-user
// refresh make, plus the OAuth token endpoint. An account's organizations
// ride on its own record, as GET /api/v1/users/{id} answers them.
type fakeConsole struct {
	server  *httptest.Server
	orgName string
	// accounts is the console's users by id; an id missing here answers 404,
	// as a deleted account does.
	accounts map[string]map[string]any
	// missingOrgs answer 404, as a deleted organization does.
	missingOrgs map[string]bool
	orgLookups  int
}

func newFakeConsole(t *testing.T) *fakeConsole {
	t.Helper()
	f := &fakeConsole{orgName: "Acme", accounts: map[string]map[string]any{}, missingOrgs: map[string]bool{}}
	mux := http.NewServeMux()
	mux.HandleFunc("/oauth/token", func(w http.ResponseWriter, r *http.Request) {
		if id, secret, ok := r.BasicAuth(); !ok || id != "m2m" || secret != "secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		writeJSON(w, map[string]any{"access_token": "token", "expires_in": 3600})
	})
	mux.HandleFunc("/api/v1/organizations/", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		orgID := strings.TrimPrefix(r.URL.Path, "/api/v1/organizations/")
		if f.missingOrgs[orgID] {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		writeJSON(w, map[string]any{"id": orgID, "name": f.orgName})
	})
	mux.HandleFunc("/api/v1/users/", func(w http.ResponseWriter, r *http.Request) {
		u, ok := f.accounts[strings.TrimPrefix(r.URL.Path, "/api/v1/users/")]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		f.orgLookups++
		writeJSON(w, u)
	})
	f.server = httptest.NewServer(mux)
	t.Cleanup(f.server.Close)
	return f
}

func (f *fakeConsole) settings() config.IdentitySettings {
	return config.IdentitySettings{
		Endpoint:     f.server.URL,
		ClientID:     "m2m",
		ClientSecret: "secret",
		APIResource:  f.server.URL + "/api/",
	}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func testEnv(t *testing.T) (*store.Queries, *spaces.Service, *fakeConsole, *orgsync.Service) {
	t.Helper()
	url := os.Getenv("PP_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("PP_TEST_DATABASE_URL not set; skipping database-backed test")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(pool.Close)
	if err := store.Migrate(ctx, pool); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	q := store.New(pool)
	sp := spaces.NewService(q, nil)
	console := newFakeConsole(t)
	return q, sp, console, orgsync.NewService(q, sp, orgsync.NewClient(console.settings()), testIssuer, "")
}

// linkedSpace creates a space owned by a throwaway account and points it at
// an organization id unique to this run.
func linkedSpace(t *testing.T, q *store.Queries, sp *spaces.Service) (store.Space, string) {
	t.Helper()
	ctx := context.Background()
	orgID := fmt.Sprintf("org-%d-%s", os.Getpid(), t.Name())
	owner, err := q.CreateUser(ctx, store.CreateUserParams{
		OidcSub: "owner-" + orgID, OidcIss: testIssuer,
		Email: "owner-" + orgID + "@test.local", Name: "owner",
	})
	if err != nil {
		t.Fatalf("create owner: %v", err)
	}
	space, err := sp.Create(ctx, "space-"+orgID, owner.ID)
	if err != nil {
		t.Fatalf("create space: %v", err)
	}
	if err := q.SetSpaceOrg(ctx, store.SetSpaceOrgParams{
		ID: space.ID, IdpOrgID: pgtype.Text{String: orgID, Valid: true},
	}); err != nil {
		t.Fatalf("link space: %v", err)
	}
	space.IdpOrgID = pgtype.Text{String: orgID, Valid: true}
	return space, orgID
}

func memberIDs(t *testing.T, q *store.Queries, spaceID pgtype.UUID) map[string]bool {
	t.Helper()
	rows, err := q.ListSpaceMembersDetailed(context.Background(), spaceID)
	if err != nil {
		t.Fatalf("list members: %v", err)
	}
	out := map[string]bool{}
	for _, r := range rows {
		out[r.Email] = r.IsAdmin
	}
	return out
}

func pendingFor(t *testing.T, q *store.Queries, spaceID pgtype.UUID, email string) (store.ListPendingDeparturesRow, bool) {
	t.Helper()
	rows, err := q.ListPendingDepartures(context.Background(), spaceID)
	if err != nil {
		t.Fatalf("list departures: %v", err)
	}
	for _, row := range rows {
		if row.Email == email {
			return row, true
		}
	}
	return store.ListPendingDeparturesRow{}, false
}

// The sign-in path is the one that works with no console API call at all: an
// endpoint is named, the ID token carries the organization claims, and
// nothing calls out. It is also the only thing standing between a linked
// space and a stale membership — pp-cloud-console has no outbound webhook
// yet — so its two directions — joining and leaving — are worth pinning.
func TestSignInClaimsJoinTheLinkedSpaceWithTheOrganizationRole(t *testing.T) {
	q, sp, _, svc := testEnv(t)
	ctx := context.Background()
	space, orgID := linkedSpace(t, q, sp)

	user, err := q.CreateUser(ctx, store.CreateUserParams{
		OidcSub: "sub-arrival-" + orgID, OidcIss: testIssuer,
		Email: "arrival-" + orgID + "@test.local", Name: "arrival",
	})
	if err != nil {
		t.Fatalf("create user: %v", err)
	}

	if err := svc.ReconcileUser(ctx, user, orgsync.Claims{
		Organizations:     []string{orgID},
		OrganizationRoles: []string{orgID + ":admin"},
	}); err != nil {
		t.Fatalf("reconcile from claims: %v", err)
	}
	if err := sp.RequireMember(ctx, space.ID, user.ID); err != nil {
		t.Fatalf("claims did not make them a member: %v", err)
	}
	if !sp.IsAdmin(ctx, space.ID, user.ID) {
		t.Error("the organization's admin role did not reach the Admin group")
	}

	// Demotion upstream must travel too: signing in again with the same
	// membership and no admin role takes the group away.
	if err := svc.ReconcileUser(ctx, user, orgsync.Claims{Organizations: []string{orgID}}); err != nil {
		t.Fatalf("second reconcile: %v", err)
	}
	if sp.IsAdmin(ctx, space.ID, user.ID) {
		t.Error("losing the organization role left them in the Admin group")
	}
}

// A token that no longer lists an organization is a departure nobody told us
// about. It must revoke immediately and queue the handover, exactly as a
// full reconcile does.
func TestSignInClaimsRevokeASpaceTheTokenNoLongerLists(t *testing.T) {
	q, sp, _, svc := testEnv(t)
	ctx := context.Background()
	space, orgID := linkedSpace(t, q, sp)
	email := "gone-" + orgID + "@test.local"

	user, err := q.CreateUser(ctx, store.CreateUserParams{
		OidcSub: "sub-gone-" + orgID, OidcIss: testIssuer, Email: email, Name: "gone",
	})
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	if err := svc.ReconcileUser(ctx, user, orgsync.Claims{Organizations: []string{orgID}}); err != nil {
		t.Fatalf("join: %v", err)
	}

	if err := svc.ReconcileUser(ctx, user, orgsync.Claims{}); err != nil {
		t.Fatalf("reconcile with no organizations: %v", err)
	}
	if err := sp.RequireMember(ctx, space.ID, user.ID); err == nil {
		t.Error("they are still a member of a space their token no longer lists")
	}
	row, ok := pendingFor(t, q, space.ID, email)
	if !ok {
		t.Fatal("no handover was queued for the departure")
	}
	if row.Source != orgsync.SourceSignin {
		t.Errorf("source = %q, want %q", row.Source, orgsync.SourceSignin)
	}
}

// An unlinked space is nobody's projection. A token that says nothing about
// it must not evict its members — which is what makes "link it when you are
// ready" a safe migration rather than a cliff.
func TestSignInClaimsLeaveUnlinkedSpacesAlone(t *testing.T) {
	q, sp, _, svc := testEnv(t)
	ctx := context.Background()

	// Unique per run, like linkedSpace: these rows outlive the test.
	tag := fmt.Sprintf("local-%d-%s", os.Getpid(), t.Name())
	owner, err := q.CreateUser(ctx, store.CreateUserParams{
		OidcSub: "sub-" + tag, OidcIss: testIssuer,
		Email: tag + "@test.local", Name: "local",
	})
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	space, err := sp.Create(ctx, "unlinked-"+tag, owner.ID)
	if err != nil {
		t.Fatalf("create space: %v", err)
	}

	if err := svc.ReconcileUser(ctx, owner, orgsync.Claims{Organizations: []string{"org-elsewhere"}}); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if err := sp.RequireMember(ctx, space.ID, owner.ID); err != nil {
		t.Errorf("an unlinked space lost its member to somebody else's claims: %v", err)
	}
}

// Running it twice must not change anything. Every sign-in calls this, and
// nothing guarantees a person signs in once per session.
func TestReconcileIsIdempotent(t *testing.T) {
	q, sp, _, svc := testEnv(t)
	ctx := context.Background()
	space, orgID := linkedSpace(t, q, sp)
	user, err := q.CreateUser(ctx, store.CreateUserParams{
		OidcSub: "sub-idem-" + orgID, OidcIss: testIssuer,
		Email: "idem-" + orgID + "@test.local", Name: "idem",
	})
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	claims := orgsync.Claims{Organizations: []string{orgID}, OrganizationRoles: []string{orgID + ":admin"}}
	for i := range 3 {
		if err := svc.ReconcileUser(ctx, user, claims); err != nil {
			t.Fatalf("reconcile %d: %v", i, err)
		}
	}
	if got := memberIDs(t, q, space.ID); !got[user.Email] {
		t.Errorf("membership after three reconciles = %v, want them as admin", got)
	}
}

// Leaving the organization must take away access immediately and take away
// nothing else. Group membership is the part that cannot wait: group_members
// references users rather than spaces, so nothing cascades when the
// membership row goes, and a departed colleague would keep every grant their
// groups carry.
func TestDepartureRevokesAccessNowAndQueuesTheHandover(t *testing.T) {
	q, sp, _, svc := testEnv(t)
	ctx := context.Background()
	space, orgID := linkedSpace(t, q, sp)
	email := "leaver-" + orgID + "@test.local"
	leaver, err := q.CreateUser(ctx, store.CreateUserParams{
		OidcSub: "sub-leaver-" + orgID, OidcIss: testIssuer, Email: email, Name: "leaver",
	})
	if err != nil {
		t.Fatalf("create leaver: %v", err)
	}
	if err := svc.ReconcileUser(ctx, leaver, orgsync.Claims{Organizations: []string{orgID}}); err != nil {
		t.Fatalf("join: %v", err)
	}
	everyone, err := q.GetEveryoneGroup(ctx, space.ID)
	if err != nil {
		t.Fatalf("everyone group: %v", err)
	}

	if err := svc.ReconcileUser(ctx, leaver, orgsync.Claims{}); err != nil {
		t.Fatalf("leave: %v", err)
	}
	if err := sp.RequireMember(ctx, space.ID, leaver.ID); err == nil {
		t.Error("the departed member is still a member of the space")
	}
	still, err := q.IsGroupMember(ctx, store.IsGroupMemberParams{
		GroupID: everyone.ID, UserID: leaver.ID,
	})
	if err != nil {
		t.Fatalf("group membership: %v", err)
	}
	if still {
		t.Error("departed member still sits in the Everyone group — its grants are live for them")
	}
	row, ok := pendingFor(t, q, space.ID, email)
	if !ok {
		t.Fatal("no pending departure for the leaver")
	}
	if row.Source != orgsync.SourceSignin {
		t.Errorf("source = %q, want %q", row.Source, orgsync.SourceSignin)
	}

	// Rejoining cancels the handover. Nothing was moved, so there is nothing
	// to undo — only a queue entry that stopped being true.
	if err := svc.ReconcileUser(ctx, leaver, orgsync.Claims{Organizations: []string{orgID}}); err != nil {
		t.Fatalf("rejoin: %v", err)
	}
	if _, ok := pendingFor(t, q, space.ID, email); ok {
		t.Error("rejoining left the handover queued")
	}
	if err := sp.RequireMember(ctx, space.ID, leaver.ID); err != nil {
		t.Errorf("rejoined member is not a member: %v", err)
	}
}

// An organization created or joined upstream after the session began reaches
// the person the next time their spaces are listed — no sign-out, no
// webhook. The lookup is throttled per account.
func TestRefreshUserPicksUpANewOrganization(t *testing.T) {
	q, sp, console, svc := testEnv(t)
	ctx := context.Background()
	orgID := fmt.Sprintf("org-refresh-%d", os.Getpid())
	user, err := q.CreateUser(ctx, store.CreateUserParams{
		OidcSub: "sub-refresh-" + orgID, OidcIss: testIssuer,
		Email: "refresh-" + orgID + "@test.local", Name: "refresh", EmailVerified: true,
	})
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	console.accounts[user.OidcSub] = map[string]any{
		"id": user.OidcSub, "email": user.Email, "name": "refresh", "status": "active",
		"organizations": []map[string]any{{"id": orgID, "role": "admin"}},
	}

	if err := svc.RefreshUser(ctx, user); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	lookups := console.orgLookups
	space, err := q.GetSpaceByOrgID(ctx, pgtype.Text{String: orgID, Valid: true})
	if err != nil {
		t.Fatalf("no space for the new organization: %v", err)
	}
	t.Cleanup(func() { _ = q.DeleteSpace(ctx, space.ID) })
	if !sp.IsAdmin(ctx, space.ID, user.ID) {
		t.Error("the organization's admin role did not carry over")
	}

	if err := svc.RefreshUser(ctx, user); err != nil {
		t.Fatalf("second refresh: %v", err)
	}
	if console.orgLookups != lookups {
		t.Errorf("a second listing within the interval must not ask the console again; asked %d more times", console.orgLookups-lookups)
	}

	// Accounts another issuer made are not this tenant's to ask about.
	other := user
	other.OidcIss = "https://elsewhere.test"
	other.ID = pgtype.UUID{Bytes: [16]byte{1}, Valid: true}
	if err := svc.RefreshUser(ctx, other); err != nil || console.orgLookups != lookups {
		t.Errorf("a foreign account must not be looked up: err=%v lookups=%d", err, console.orgLookups-lookups)
	}
}

// A suspension made in the console reaches pp-hub at the person's next
// listing: the listing is refused and their sessions end.
func TestRefreshUserRefusesASuspendedAccount(t *testing.T) {
	q, _, console, svc := testEnv(t)
	ctx := context.Background()
	user := consoleAccount(t, q, console, testIssuer, "listing-suspendee")

	console.accounts[user.OidcSub]["status"] = "suspended"
	if err := svc.RefreshUser(ctx, user); !errors.Is(err, orgsync.ErrSuspended) {
		t.Fatalf("refresh of a suspended account: err=%v, want ErrSuspended", err)
	}
	if !reload(t, q, user.ID).SuspendedAt.Valid {
		t.Error("the listing did not mirror the suspension")
	}
	if n := sessionCount(t, q, user.ID); n != 0 {
		t.Errorf("%d sessions survived a suspension seen at listing", n)
	}
}

// Claim-only mode has no directory to ask, so everything pp-hub needs must
// come from the token: the space is named by the organization names claim,
// the configured role administers it, and a listing refresh is a no-op
// rather than a call into nothing.
func TestClaimOnlyBuildsTheSpaceFromTheToken(t *testing.T) {
	q, sp, _, _ := testEnv(t)
	svc := orgsync.NewService(q, sp, nil, testIssuer, "owner")
	ctx := context.Background()
	orgID := fmt.Sprintf("org-claimonly-%d", os.Getpid())
	user, err := q.CreateUser(ctx, store.CreateUserParams{
		OidcSub: "sub-claimonly-" + orgID, OidcIss: testIssuer,
		Email: "claimonly-" + orgID + "@test.local", Name: "claimonly",
	})
	if err != nil {
		t.Fatalf("create user: %v", err)
	}

	if err := svc.ReconcileUser(ctx, user, orgsync.Claims{
		Organizations:     []string{orgID},
		OrganizationRoles: []string{orgID + ":owner"},
		OrganizationNames: map[string]string{orgID: "Acme Co"},
	}); err != nil {
		t.Fatalf("reconcile without a directory: %v", err)
	}
	space, err := q.GetSpaceByOrgID(ctx, pgtype.Text{String: orgID, Valid: true})
	if err != nil {
		t.Fatalf("no space was created for the organization: %v", err)
	}
	if space.Name != "Acme Co" {
		t.Errorf("space named %q, want the name from the token", space.Name)
	}
	if !sp.IsAdmin(ctx, space.ID, user.ID) {
		t.Error("the configured admin role did not reach the Admin group")
	}

	if err := svc.RefreshUser(ctx, user); err != nil {
		t.Errorf("RefreshUser without a directory = %v, want a no-op", err)
	}
	if _, err := svc.CheckSuspension(ctx, user); !errors.Is(err, orgsync.ErrNoDirectory) {
		t.Errorf("CheckSuspension without a directory = %v, want ErrNoDirectory", err)
	}
}
