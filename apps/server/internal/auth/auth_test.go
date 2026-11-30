package auth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/nhatbui/pp-hub/apps/server/internal/config"
	"github.com/nhatbui/pp-hub/apps/server/internal/orgsync"
	"github.com/nhatbui/pp-hub/apps/server/internal/store"
)

// safeNext is the only thing standing between /auth/login?next=… and an open
// redirect, and the interesting cases are all the ones that look like a path
// without being one.
func TestSafeNext(t *testing.T) {
	cases := map[string]string{
		"/drive/abc":                    "/drive/abc",
		"/drive/abc?dir=x#y":            "/drive/abc?dir=x#y",
		"/":                             "/",
		"":                              "",
		"drive/abc":                     "",
		"//evil.example":                "",
		"//evil.example/drive":          "",
		`/\evil.example`:                "",
		`/\/evil.example`:               "",
		"https://evil.example":          "",
		"http://evil.example/drive":     "",
		"javascript:alert(1)":           "",
		"/drive\r\nSet-Cookie: a=b":     "",
		"/drive\x00":                    "",
		"////evil.example":              "",
		"/redirect?to=https://evil.com": "/redirect?to=https://evil.com",
	}
	for in, want := range cases {
		if got := safeNext(in); got != want {
			t.Errorf("safeNext(%q) = %q, want %q", in, got, want)
		}
	}
}

// A backslash is a forward slash to a browser in the authority position, so
// "/\evil.example" is a protocol-relative URL even though net/url parses it as
// a path. This is the case net/url alone gets wrong.
func TestSafeNextRejectsBackslashAuthority(t *testing.T) {
	if got := safeNext(`/\evil.example/path`); got != "" {
		t.Fatalf("backslash authority accepted as %q", got)
	}
}

// Providers disagree about whether email_verified is a bool or a string, and
// encoding/json failing on the string form would take every other claim in the
// token down with it.
func TestBoolishAcceptsBothSpellings(t *testing.T) {
	cases := map[string]bool{
		`{"email_verified": true}`:    true,
		`{"email_verified": false}`:   false,
		`{"email_verified": "true"}`:  true,
		`{"email_verified": "false"}`: false,
	}
	for raw, want := range cases {
		var c idClaims
		if err := json.Unmarshal([]byte(raw), &c); err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
		if bool(c.EmailVerified) != want {
			t.Errorf("%s: got %v, want %v", raw, bool(c.EmailVerified), want)
		}
	}
}

// An absent claim must read false, not fail: it is how "this provider does not
// say" reaches the account-adoption decision, and adopting on a claim nobody
// made is exactly the hijack the check exists to prevent.
func TestBoolishAbsentIsFalse(t *testing.T) {
	var c idClaims
	if err := json.Unmarshal([]byte(`{"email": "a@b.c"}`), &c); err != nil {
		t.Fatal(err)
	}
	if bool(c.EmailVerified) {
		t.Fatal("absent email_verified read as true")
	}
}

func TestBoolishRejectsNonsense(t *testing.T) {
	var c idClaims
	if err := json.Unmarshal([]byte(`{"email_verified": "yes please"}`), &c); err == nil {
		t.Fatal("unparseable email_verified accepted")
	}
}

// In a split-horizon deployment discovery answers on an internal hostname, so
// the authorization URL it hands back is one the browser cannot reach.
func TestRebaseOrigin(t *testing.T) {
	const internal = "http://logto:3001/oidc"
	const external = "https://id.example.com/oidc"

	got := rebaseOrigin("http://logto:3001/oidc/auth?x=1", internal, external)
	if want := "https://id.example.com/oidc/auth?x=1"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}

	// Same origin on both sides — the overwhelmingly common case — must be a
	// no-op rather than a reconstruction of the URL.
	if got := rebaseOrigin("http://x/y?a=b", internal, internal); got != "http://x/y?a=b" {
		t.Errorf("identity rebase changed the URL: %q", got)
	}

	// A URL from some third origin is left alone: rebasing it would point the
	// browser somewhere the IdP never advertised.
	if got := rebaseOrigin("https://elsewhere.example/auth", internal, external); got != "https://elsewhere.example/auth" {
		t.Errorf("unrelated origin rewritten: %q", got)
	}

	if got := rebaseOrigin("", internal, external); got != "" {
		t.Errorf("empty URL became %q", got)
	}
}

// The transaction cookie is the state/nonce/verifier triple, and a callback
// cannot validate anything if it does not survive the round trip intact.
func TestOIDCTxRoundTrip(t *testing.T) {
	in := oidcTx{State: "s-value", Nonce: "n-value", Verifier: "v-value", Next: "/drive/x"}
	blob, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var out oidcTx
	if err := json.Unmarshal(blob, &out); err != nil {
		t.Fatal(err)
	}
	if out != in {
		t.Fatalf("got %+v, want %+v", out, in)
	}
}

type recordingReconciler struct {
	reconciled []orgsync.Claims
}

func (f *recordingReconciler) ReconcileUser(_ context.Context, _ store.User, c orgsync.Claims) error {
	f.reconciled = append(f.reconciled, c)
	return nil
}

// defaultOrgClaims are the settings an unconfigured deployment gets.
var defaultOrgClaims = config.OrgClaimSettings{
	Orgs: "organizations", Roles: "organization_roles", Names: "organization_names", AdminRole: "admin",
}

func decodeOrgs(t *testing.T, raw string, s config.OrgClaimSettings) idClaims {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatal(err)
	}
	return idClaims{Orgs: parseOrgClaims(m, s)}
}

// An empty `organizations` claim is the provider saying "no organizations" and
// must reconcile — that is how leaving the last one is noticed at sign-in. An
// absent claim means the provider was not set up to send it, and reconciling
// it as empty would evict every member as they sign in.
func TestOrganizationClaimAbsentIsNotEmpty(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/auth/callback", nil)

	absent := &recordingReconciler{}
	(&Service{orgs: absent}).reconcileOrgs(req, store.User{}, decodeOrgs(t, `{"email":"a@b.test"}`, defaultOrgClaims))
	if len(absent.reconciled) != 0 {
		t.Errorf("a token without the claim was reconciled as %v", absent.reconciled)
	}

	empty := &recordingReconciler{}
	(&Service{orgs: empty}).reconcileOrgs(req, store.User{}, decodeOrgs(t, `{"email":"a@b.test","organizations":[]}`, defaultOrgClaims))
	if len(empty.reconciled) != 1 {
		t.Errorf("an empty organizations claim was not reconciled")
	}

	null := &recordingReconciler{}
	(&Service{orgs: null}).reconcileOrgs(req, store.User{}, decodeOrgs(t, `{"organizations":null}`, defaultOrgClaims))
	if len(null.reconciled) != 0 {
		t.Errorf("a null organizations claim was reconciled as %v", null.reconciled)
	}
}

// A provider that is not Logto names its own claims; the configured names are
// read and the defaults are not.
func TestOrganizationClaimNamesAreConfigurable(t *testing.T) {
	s := config.OrgClaimSettings{Orgs: "groups", Roles: "grp_roles", Names: "grp_names", AdminRole: "owner"}
	c := decodeOrgs(t, `{
		"groups": ["acme", "globex"],
		"grp_roles": ["acme:owner"],
		"grp_names": {"acme": "Acme Co"},
		"organizations": ["ignored"]
	}`, s)
	if c.Orgs == nil {
		t.Fatal("configured organizations claim not read")
	}
	if got := c.Orgs.Organizations; len(got) != 2 || got[0] != "acme" || got[1] != "globex" {
		t.Errorf("organizations = %v, want [acme globex]", got)
	}
	if got := c.Orgs.OrganizationRoles; len(got) != 1 || got[0] != "acme:owner" {
		t.Errorf("roles = %v", got)
	}
	if got := c.Orgs.OrganizationNames["acme"]; got != "Acme Co" {
		t.Errorf("name for acme = %q, want Acme Co", got)
	}
}

// Missing roles and names are normal: everybody is a plain member and a space
// is named after its id. A provider that sends a single group as a bare string
// still counts.
func TestOrganizationClaimToleratesMissingOptionalClaims(t *testing.T) {
	c := decodeOrgs(t, `{"organizations":"solo"}`, defaultOrgClaims)
	if c.Orgs == nil || len(c.Orgs.Organizations) != 1 || c.Orgs.Organizations[0] != "solo" {
		t.Fatalf("single-string claim = %+v", c.Orgs)
	}
	if len(c.Orgs.OrganizationRoles) != 0 || c.Orgs.OrganizationNames != nil {
		t.Errorf("absent optional claims produced %+v", c.Orgs)
	}
}

type suspensionReconciler struct {
	recordingReconciler
	suspended bool
	err       error
}

func (f *suspensionReconciler) CheckSuspension(context.Context, store.User) (bool, error) {
	return f.suspended, f.err
}

// A suspension is a mirror of the identity provider, and the only thing that
// clears it elsewhere needs a session a suspended person cannot have. Sign-in
// must therefore re-ask the provider, or a lifted suspension refuses that
// person for good — and anything short of a clear "may sign in" must still
// refuse.
func TestSuspendedSignInIsRecheckedUpstream(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/auth/callback", nil)
	marked := func() store.User {
		return store.User{SuspendedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true}}
	}
	cases := []struct {
		name string
		orgs Reconciler
		want bool
	}{
		{"provider says active", &suspensionReconciler{suspended: false}, true},
		{"provider says still suspended", &suspensionReconciler{suspended: true}, false},
		{"provider unreachable", &suspensionReconciler{err: errors.New("down")}, false},
		{"claim-only has nobody to ask", &suspensionReconciler{err: orgsync.ErrNoDirectory}, false},
		{"reconciler cannot check", &recordingReconciler{}, false},
		{"no reconciler", nil, false},
	}
	for _, c := range cases {
		u := marked()
		got := (&Service{orgs: c.orgs}).reactivatedUpstream(req, &u)
		if got != c.want {
			t.Errorf("%s: reactivated = %v, want %v", c.name, got, c.want)
		}
		if got && u.SuspendedAt.Valid {
			t.Errorf("%s: reactivated but the suspension mark was kept", c.name)
		}
		if !got && !u.SuspendedAt.Valid {
			t.Errorf("%s: refused but the suspension mark was cleared", c.name)
		}
	}
}
