package orgsync_test

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/nhatbui/pp-hub/apps/server/internal/store"
)

// consoleAccount creates a local account issued by the test tenant, signed in
// on one device, and registers its upstream twin with the fake.
func consoleAccount(t *testing.T, q *store.Queries, console *fakeConsole, issuer, label string) store.User {
	t.Helper()
	ctx := context.Background()
	sub := fmt.Sprintf("sub-%s-%d-%s", label, os.Getpid(), t.Name())
	user, err := q.CreateUser(ctx, store.CreateUserParams{
		OidcSub: sub, OidcIss: issuer, Email: sub + "@test.local", Name: label,
	})
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	if _, err := q.CreateSession(ctx, store.CreateSessionParams{
		UserID: user.ID, TokenHash: []byte("hash-" + sub),
		ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(time.Hour), Valid: true},
	}); err != nil {
		t.Fatalf("create session: %v", err)
	}
	console.accounts[sub] = map[string]any{"id": sub, "email": user.Email, "name": label, "status": "active"}
	return user
}

func reload(t *testing.T, q *store.Queries, id pgtype.UUID) store.User {
	t.Helper()
	u, err := q.GetUser(context.Background(), id)
	if err != nil {
		t.Fatalf("reload user: %v", err)
	}
	return u
}

func sessionCount(t *testing.T, q *store.Queries, id pgtype.UUID) int {
	t.Helper()
	rows, err := q.ListUserSessions(context.Background(), id)
	if err != nil {
		t.Fatalf("list sessions: %v", err)
	}
	return len(rows)
}

// The console refuses a suspended account's next sign-in, but a pp-hub
// session is a row that outlives that by up to 90 days. The suspension has
// to land here and end the sessions, and a reactivation has to lift it — the
// console decides both.
func TestSuspensionUpstreamEndsSessionsAndReactivationLiftsIt(t *testing.T) {
	q, _, console, svc := testEnv(t)
	ctx := context.Background()
	user := consoleAccount(t, q, console, testIssuer, "suspendee")

	console.accounts[user.OidcSub]["status"] = "suspended"
	if _, err := svc.CheckSuspension(ctx, user); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if !reload(t, q, user.ID).SuspendedAt.Valid {
		t.Fatal("suspension upstream did not suspend the local account")
	}
	if n := sessionCount(t, q, user.ID); n != 0 {
		t.Errorf("%d sessions survived the suspension", n)
	}

	console.accounts[user.OidcSub]["status"] = "active"
	user = reload(t, q, user.ID)
	if _, err := svc.CheckSuspension(ctx, user); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if reload(t, q, user.ID).SuspendedAt.Valid {
		t.Error("reactivation upstream left the account suspended")
	}
}

// An account removed from the tenant is locked out at once. Its row stays:
// it owns files and history, and the departure handover needs it.
func TestAccountDeletedUpstreamIsSuspendedNotRemoved(t *testing.T) {
	q, _, console, svc := testEnv(t)
	ctx := context.Background()
	user := consoleAccount(t, q, console, testIssuer, "leaver")

	delete(console.accounts, user.OidcSub)
	if _, err := svc.CheckSuspension(ctx, user); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if !reload(t, q, user.ID).SuspendedAt.Valid {
		t.Error("an account the console no longer has is still usable")
	}
	if n := sessionCount(t, q, user.ID); n != 0 {
		t.Errorf("%d sessions survived the deletion", n)
	}
}
