package orgsync

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/nhatbui/pp-hub/apps/server/internal/audit"
	"github.com/nhatbui/pp-hub/apps/server/internal/store"
)

// Whether a person may use pp-hub at all is the console's decision. pp-hub
// checks it only while it is already talking to the console about that
// person: at sign-in, and when they list their spaces (RefreshUser, throttled).
// Never with a background job polling every account. A suspension made in the
// console reaches pp-hub at that person's next sign-in or listing, and ends
// their open sessions then.

// ErrNoIdentity: the account was not issued by this server's identity
// provider, so there is no upstream account to check.
var ErrNoIdentity = errors.New("orgsync: account has no identity with this identity provider")

// ErrNoDirectory: this deployment runs claim-only, so there is nobody to ask
// about an account between sign-ins.
var ErrNoDirectory = errors.New("orgsync: no directory configured")

// reasonSuspended is recorded on the audit event CheckSuspension writes.
const reasonSuspended = "suspended upstream"

// CheckSuspension asks the console whether this account may sign in, and
// mirrors the answer locally. It runs at sign-in, before a session is issued,
// and from RefreshUser for the person listing their spaces. It is never run for
// anyone else.
//
// An account the console no longer has at all is treated the same as a
// suspended one: identity is the console's, and a missing account is not an
// identity pp-hub can let in.
func (s *Service) CheckSuspension(ctx context.Context, user store.User) (suspended bool, err error) {
	if s.client == nil {
		return false, ErrNoDirectory
	}
	if user.OidcIss != s.issuer || user.OidcSub == "" {
		return false, ErrNoIdentity
	}
	account, err := s.client.User(ctx, user.OidcSub)
	gone := Status(err) == http.StatusNotFound
	if err != nil && !gone {
		return false, err
	}
	suspended = gone || account.Suspended()
	if suspended == user.SuspendedAt.Valid {
		return suspended, nil
	}
	return suspended, s.applySuspension(ctx, user, suspended)
}

// applySuspension writes the suspension and, when suspending, ends every
// other live session: this one is about to fail the sign-in or listing it came from,
// but a reactivation must not silently bring old devices back.
func (s *Service) applySuspension(ctx context.Context, user store.User, suspended bool) error {
	var at pgtype.Timestamptz
	if suspended {
		at = pgtype.Timestamptz{Time: time.Now(), Valid: true}
	}
	if err := s.q.SetUserSuspended(ctx, store.SetUserSuspendedParams{ID: user.ID, SuspendedAt: at}); err != nil {
		return err
	}
	kind := audit.KindUnsuspended
	detail := map[string]any{"via": "console"}
	if suspended {
		kind = audit.KindSuspended
		detail["reason"] = reasonSuspended
		n, err := s.q.DeleteUserSessions(ctx, user.ID)
		if err != nil {
			return err
		}
		detail["sessions_revoked"] = n
	}
	s.audit.RecordSystem(ctx, audit.Event{Kind: kind, UserID: user.ID, Subject: user.Email, Detail: detail}, "")
	slog.InfoContext(ctx, "account suspension mirrored from the console",
		"user", user.ID.String(), "suspended", suspended)
	return nil
}
