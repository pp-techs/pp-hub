package httpapi

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/nhatbui/pp-hub/apps/server/internal/fs"
	"github.com/nhatbui/pp-hub/apps/server/internal/ppoffice"
)

// How long an open editor may keep access its holder has just lost.
const ppOfficeAccessEvery = 10 * time.Second

// The grant is part of the key: a renewal with less access must not hide that
// an earlier token with more still works.
type ppSessionKey struct {
	user, node pgtype.UUID
	grant      ppoffice.Grant
}

type ppIssued struct {
	doc     string
	expires time.Time
}

// ppSessions remembers the tokens this process signed that still work. Access
// is lost by many routes (a share, a space, a group, a move, a suspension), so
// what was granted is rechecked rather than each route calling PP Office. After
// a restart, a token signed before it just runs out.
type ppSessions struct {
	mu   sync.Mutex
	live map[ppSessionKey]ppIssued
}

func (p *ppSessions) record(k ppSessionKey, v ppIssued) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.live == nil {
		p.live = map[ppSessionKey]ppIssued{}
	}
	p.live[k] = v
}

// current returns the sessions still working at now and drops the others.
func (p *ppSessions) current(now time.Time) map[ppSessionKey]ppIssued {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make(map[ppSessionKey]ppIssued, len(p.live))
	for k, v := range p.live {
		if now.After(v.expires) {
			delete(p.live, k)
			continue
		}
		out[k] = v
	}
	return out
}

// forget drops k unless a newer token has taken its place.
func (p *ppSessions) forget(k ppSessionKey, v ppIssued) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.live[k] == v {
		delete(p.live, k)
	}
}

// RunPPOfficeAccess ends open editor sessions whose access has changed, until
// ctx is done.
func (s *Server) RunPPOfficeAccess(ctx context.Context) {
	tick := time.NewTicker(ppOfficeAccessEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			s.sweepPPOfficeAccess(ctx)
		}
	}
}

func (s *Server) sweepPPOfficeAccess(ctx context.Context) {
	if s.ppOffice == nil {
		return
	}
	for k, v := range s.ppSessions.current(time.Now()) {
		changed, err := s.ppAccessChanged(ctx, k)
		if err != nil {
			slog.WarnContext(ctx, "pp office access check failed", "doc", v.doc, "err", err)
			continue
		}
		if !changed {
			continue
		}
		// Kept on failure, so the next round tries again.
		if err := s.ppOffice.Revoke(ctx, uuidString(k.user), v.doc); err != nil {
			slog.WarnContext(ctx, "pp office revoke failed", "doc", v.doc, "err", err)
			continue
		}
		s.ppSessions.forget(k, v)
	}
}

// ppAccessChanged reports whether k's holder would no longer be given had.
func (s *Server) ppAccessChanged(ctx context.Context, k ppSessionKey) (bool, error) {
	user, err := s.store.GetUser(ctx, k.user)
	if errors.Is(err, pgx.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	node, err := s.fs.Get(ctx, k.node)
	if errors.Is(err, fs.ErrNotFound) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	caps, err := s.share.EffectiveCapsForNode(ctx, node, k.user)
	if err != nil {
		return false, err
	}
	now := ppoffice.Grant{Mode: ppOfficeMode(caps), Download: caps.Download}
	return user.SuspendedAt.Valid || !caps.View || now != k.grant, nil
}
