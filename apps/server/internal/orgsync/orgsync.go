// Package orgsync mirrors identity-provider organizations onto pp-hub spaces.
//
// The identity provider is the source of truth for organizations, membership
// and suspension, the same way a Google Workspace admin console is for
// Gmail/Drive — and, just as Workspace does not push a live roster into
// every app, pp-hub does not keep a background job pulling one. What it
// knows comes from two places, in order of how much a deployment must give:
//
//   - ReconcileUser, from the organization claims in an ID token (their
//     names are configurable, config.OrgClaimSettings), converges one
//     signed-in person's own membership. It never touches anyone else's rows.
//     This is all a deployment needs: any OIDC provider that can emit the
//     claims works, and changes reach pp-hub at that person's next sign-in.
//   - RefreshUser, only when a Directory is configured, does the same lookup
//     outside the token, throttled, so an organization joined after sign-in
//     shows up the next time the person lists their spaces. It also asks
//     whether the account may still sign in, so a suspension ends the session
//     at that listing.
//
// A space that mirrors an organization is otherwise ordinary: pp-hub adds
// and removes its own members, decides who administers it, and never writes
// anything back to the identity provider. See
// docs/architecture/organization-provisioning.md.
package orgsync

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/nhatbui/pp-hub/apps/server/internal/audit"
	"github.com/nhatbui/pp-hub/apps/server/internal/spaces"
	"github.com/nhatbui/pp-hub/apps/server/internal/store"
)

// ErrNotLinked: the space mirrors no organization, so there is no upstream
// to check.
var ErrNotLinked = errors.New("orgsync: space is not linked to an organization")

// ErrSuspended: the console no longer lets this account sign in. The account's
// sessions are already ended when it is returned.
var ErrSuspended = errors.New("orgsync: account is suspended upstream")

// Sources recorded on a departure row — how pp-hub learned somebody left.
const (
	SourceSignin = "signin"
)

// Directory is the optional read-only lookup into the identity provider that
// makes membership and suspension current between sign-ins. pp-cloud-console
// and Logto-style Management APIs are implementations (Client); a deployment
// with neither runs claim-only, where the ID token at sign-in is all pp-hub
// knows.
type Directory interface {
	User(ctx context.Context, userID string) (Account, error)
	UserOrganizations(ctx context.Context, userID string) (Claims, error)
	Organization(ctx context.Context, orgID string) (Organization, error)
}

type Service struct {
	q      *store.Queries
	spaces *spaces.Service
	// client is nil in claim-only mode.
	client Directory
	// adminRole is the role name, in the roles claim, that makes a member
	// the administrator of the space mirroring their organization.
	adminRole string
	// issuer is the `iss` a space's members are keyed on. It must be the
	// same string auth.resolveUser writes, or a membership claim about this
	// account would land on a different row than sign-in creates.
	issuer string
	// audit records the one account change this package still makes:
	// a suspension CheckSuspension found at sign-in or on a listing.
	audit *audit.Service

	// refreshed throttles RefreshUser: when each account last read its
	// organizations from the directory.
	refreshMu sync.Mutex
	refreshed map[pgtype.UUID]time.Time
}

// NewService builds the service. client may be nil for claim-only mode; an
// empty adminRole means "admin".
func NewService(q *store.Queries, sp *spaces.Service, client Directory, issuer, adminRole string) *Service {
	if adminRole == "" {
		adminRole = "admin"
	}
	return &Service{
		q: q, spaces: sp, client: client, adminRole: adminRole, issuer: issuer, audit: audit.New(q),
		refreshed: make(map[pgtype.UUID]time.Time),
	}
}

// RefreshInterval is how often RefreshUser asks the directory about one
// account.
const RefreshInterval = 15 * time.Second

// RefreshUser converges one person's memberships from the directory itself
// rather than from an ID token, so an organization created or joined there
// shows up the next time the client lists spaces — not only at the next
// sign-in. It also asks whether the account may still sign in, and returns
// ErrSuspended if not; the sessions are ended by then. Throttled to one round of
// directory calls per account per RefreshInterval; accounts this server did not
// issue are left alone. A no-op without a directory.
func (s *Service) RefreshUser(ctx context.Context, user store.User) error {
	if s == nil || s.client == nil || user.OidcIss != s.issuer || user.OidcSub == "" || !s.refreshDue(user.ID) {
		return nil
	}
	suspended, err := s.CheckSuspension(ctx, user)
	if err != nil {
		return err
	}
	if suspended {
		return ErrSuspended
	}
	claims, err := s.client.UserOrganizations(ctx, user.OidcSub)
	if err != nil {
		return err
	}
	return s.ReconcileUser(ctx, user, claims)
}

func (s *Service) refreshDue(userID pgtype.UUID) bool {
	now := time.Now()
	s.refreshMu.Lock()
	defer s.refreshMu.Unlock()
	if last, ok := s.refreshed[userID]; ok && now.Sub(last) < RefreshInterval {
		return false
	}
	if len(s.refreshed) > 10_000 {
		for id, at := range s.refreshed {
			if now.Sub(at) >= RefreshInterval {
				delete(s.refreshed, id)
			}
		}
	}
	s.refreshed[userID] = now
	return true
}

// admins maps organization id to whether the user holds adminRole there.
// Claims is defined in client.go, next to UserOrganizations, which produces
// the same shape outside an ID token.
func (c Claims) admins(adminRole string) map[string]bool {
	out := make(map[string]bool, len(c.Organizations))
	for _, org := range c.Organizations {
		out[org] = false
	}
	for _, entry := range c.OrganizationRoles {
		// The last colon: an organization id may be a URN, a role name is not.
		i := strings.LastIndex(entry, ":")
		if i < 0 || !strings.EqualFold(entry[i+1:], adminRole) {
			continue
		}
		org := entry[:i]
		// Only for organizations the `organizations` claim also listed: a
		// role without a membership is not a membership.
		if _, member := out[org]; member {
			out[org] = true
		}
	}
	return out
}

// ReconcileUser converges one person's membership from their own claims
// (an ID token, or RefreshUser's lookup).
//
// It is deliberately one-sided about what it trusts: the claims describe
// this user and nobody else, so it adds and removes only their rows. Who
// else belongs to each organization, and what role they hold, is the
// console's business — pp-hub never reads another member's claims to find
// out.
func (s *Service) ReconcileUser(ctx context.Context, user store.User, claims Claims) error {
	want := claims.admins(s.adminRole)

	for orgID, isAdmin := range want {
		space, ok, err := s.ensureSpace(ctx, orgID, claims.OrganizationNames[orgID], user)
		if err != nil {
			return fmt.Errorf("space for organization %s: %w", orgID, err)
		}
		if !ok {
			continue // its space was deleted here; see detached_orgs
		}
		if err := s.applyMembership(ctx, space.ID, user.ID, isAdmin); err != nil {
			return err
		}
	}

	// The other direction: a space this account is still a member of, whose
	// organization the claims no longer list, is a departure nobody told
	// us about.
	mine, err := s.q.ListMySpaces(ctx, user.ID)
	if err != nil {
		return err
	}
	for _, space := range mine {
		if !space.IdpOrgID.Valid {
			continue // unlinked: nothing upstream claims to know better
		}
		if _, still := want[space.IdpOrgID.String]; still {
			continue
		}
		// Missing from the claims can also mean the organization itself is
		// gone, and deletion does not travel: that space is unlinked and
		// kept, not emptied.
		gone, err := s.orgGone(ctx, space)
		if err != nil {
			slog.WarnContext(ctx, "organization lookup before a sign-in departure; leaving it for next time",
				"org", space.IdpOrgID.String, "user", user.ID.String(), "err", err)
			continue
		}
		if gone {
			continue
		}
		if err := s.depart(ctx, space.ID, user.ID, SourceSignin); err != nil {
			return err
		}
	}
	return nil
}

// ensureSpace finds or creates the space mirroring an organization for the
// person signing in. ok is false for an organization whose space was
// deleted here (detached_orgs): the member still carries it in their
// claims, and recreating an empty space for it at the next sign-in would
// undo the deletion.
//
// spaces.owner_id is NOT NULL, so creation needs a person — the one
// ReconcileUser is converging. Owning the row buys nothing on its own: an
// admin role is decided by the claims like everything else here, and
// anyone else who belongs to the organization gets their own space-mirror
// row at their own next sign-in, not pre-provisioned by this one.
func (s *Service) ensureSpace(ctx context.Context, orgID, claimedName string, creator store.User) (store.Space, bool, error) {
	space, err := s.q.GetSpaceByOrgID(ctx, pgtype.Text{String: orgID, Valid: true})
	if err == nil {
		return space, true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return store.Space{}, false, err
	}
	if detached, err := s.q.IsOrgDetached(ctx, orgID); err != nil || detached {
		return store.Space{}, false, err
	}

	// The directory is authoritative when there is one; otherwise the name
	// the token carried, and the id only as a last resort — an admin renames
	// the space in pp-hub.
	name := strings.TrimSpace(claimedName)
	if s.client != nil {
		if org, err := s.client.Organization(ctx, orgID); err != nil {
			slog.WarnContext(ctx, "organization lookup", "org", orgID, "err", err)
		} else if org.Name != "" {
			name = org.Name
		}
	}
	if name == "" {
		name = orgID
	}
	space, err = s.spaces.Create(ctx, name, creator.ID)
	if err != nil {
		return store.Space{}, false, err
	}
	if err := s.q.SetSpaceOrg(ctx, store.SetSpaceOrgParams{
		ID: space.ID, IdpOrgID: pgtype.Text{String: orgID, Valid: true},
	}); err != nil {
		return store.Space{}, false, err
	}
	space.IdpOrgID = pgtype.Text{String: orgID, Valid: true}
	slog.InfoContext(ctx, "space created for organization", "org", orgID, "space", space.ID, "name", name)
	return space, true, nil
}

// orgGone reports whether a linked space's organization no longer exists,
// and unlinks the space when so. Deletion does not travel between the two
// systems: the space keeps its members and content and simply stops
// mirroring anything, the same state as a space that was never linked.
//
// Without a directory there is nobody to ask, so an organization missing
// from the claims is read as "this person left" and never as "it was deleted".
func (s *Service) orgGone(ctx context.Context, space store.Space) (bool, error) {
	if s.client == nil {
		return false, nil
	}
	_, err := s.client.Organization(ctx, space.IdpOrgID.String)
	if Status(err) != http.StatusNotFound {
		return false, err
	}
	return true, s.unlink(ctx, space)
}

func (s *Service) unlink(ctx context.Context, space store.Space) error {
	if err := s.q.SetSpaceOrg(ctx, store.SetSpaceOrgParams{ID: space.ID}); err != nil {
		return err
	}
	slog.WarnContext(ctx, "organization deleted upstream; space unlinked and kept",
		"org", space.IdpOrgID.String, "space", space.ID.String(), "name", space.Name)
	return nil
}

// applyMembership makes one person's local rows agree with one
// organization.
func (s *Service) applyMembership(ctx context.Context, spaceID, userID pgtype.UUID, isAdmin bool) error {
	err := s.spaces.RequireMember(ctx, spaceID, userID)
	switch {
	case errors.Is(err, spaces.ErrNotMember):
		if err := s.spaces.AddMember(ctx, spaceID, userID, isAdmin); err != nil {
			return err
		}
	case err != nil:
		return err
	default:
		if err := s.spaces.ApplyAdmin(ctx, spaceID, userID, isAdmin); err != nil {
			return err
		}
	}
	// Rejoining cancels a handover that has not run. Nothing moved, so there
	// is nothing to undo — only a queue entry that stopped being true.
	return s.q.ClearDeparture(ctx, store.ClearDepartureParams{SpaceID: spaceID, UserID: userID})
}

// depart revokes access now and queues the handover for an admin.
func (s *Service) depart(ctx context.Context, spaceID, userID pgtype.UUID, source string) error {
	if err := s.spaces.RevokeMembership(ctx, spaceID, userID); err != nil {
		return err
	}
	return s.q.RecordDeparture(ctx, store.RecordDepartureParams{
		SpaceID: spaceID, UserID: userID, Source: source,
	})
}
