package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/nhatbui/pp-hub/apps/server/internal/alert"
	"github.com/nhatbui/pp-hub/apps/server/internal/audit"
	"github.com/nhatbui/pp-hub/apps/server/internal/auth"
	"github.com/nhatbui/pp-hub/apps/server/internal/bootstrap"
	"github.com/nhatbui/pp-hub/apps/server/internal/collab"
	"github.com/nhatbui/pp-hub/apps/server/internal/config"
	"github.com/nhatbui/pp-hub/apps/server/internal/exthost"
	"github.com/nhatbui/pp-hub/apps/server/internal/fs"
	"github.com/nhatbui/pp-hub/apps/server/internal/gc"
	"github.com/nhatbui/pp-hub/apps/server/internal/httpapi"
	"github.com/nhatbui/pp-hub/apps/server/internal/mail"
	"github.com/nhatbui/pp-hub/apps/server/internal/notifications"
	"github.com/nhatbui/pp-hub/apps/server/internal/notify"
	"github.com/nhatbui/pp-hub/apps/server/internal/obs"
	"github.com/nhatbui/pp-hub/apps/server/internal/office"
	"github.com/nhatbui/pp-hub/apps/server/internal/officeedit"
	"github.com/nhatbui/pp-hub/apps/server/internal/orgsync"
	"github.com/nhatbui/pp-hub/apps/server/internal/personal"
	"github.com/nhatbui/pp-hub/apps/server/internal/ppoffice"
	"github.com/nhatbui/pp-hub/apps/server/internal/preview"
	"github.com/nhatbui/pp-hub/apps/server/internal/publish"
	"github.com/nhatbui/pp-hub/apps/server/internal/share"
	"github.com/nhatbui/pp-hub/apps/server/internal/spaces"
	"github.com/nhatbui/pp-hub/apps/server/internal/store"
	"github.com/nhatbui/pp-hub/apps/server/internal/sysconfig"
	"github.com/nhatbui/pp-hub/apps/server/internal/uploads"
	"github.com/nhatbui/pp-hub/apps/server/internal/users"
	"github.com/nhatbui/pp-hub/apps/server/internal/wopi"
)

func main() {
	if err := run(); err != nil {
		slog.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func run() error {
	obs.InitLogging()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// The server owns migrations; cmd/worker waits for them.
	deps, closeDeps, err := bootstrap.New(ctx, bootstrap.Options{Migrate: true})
	if err != nil {
		return err
	}
	defer closeDeps()
	cfg, queries, blobs := deps.Cfg, deps.Queries, deps.Blobs
	if err := cfg.Identity.Validate(); err != nil {
		return err
	}

	// Up before OIDC discovery so a server stuck waiting for its IdP is still
	// scrapeable. A bind failure is logged, not fatal: losing metrics must
	// not stop file serving.
	metrics := obs.NewMetrics(deps.Pool, queries, cfg.BlobRoot)
	if cfg.MetricsAddr != "" {
		go func() {
			slog.InfoContext(ctx, "metrics listening", "addr", cfg.MetricsAddr)
			if err := metrics.Serve(ctx, cfg.MetricsAddr); err != nil {
				slog.ErrorContext(ctx, "metrics listener", "err", err)
			}
		}()
	}

	usersSvc := users.NewService(queries, blobs)
	authSvc, err := waitForOIDC(ctx, cfg, queries, usersSvc)
	if err != nil {
		return err
	}

	fsSvc := fs.NewService(queries, blobs)
	spacesSvc := spaces.NewService(queries, blobs)
	shareSvc := share.NewService(queries)
	// A purpose-bound subkey, never the master secret: a leaked WOPI token
	// must not be a session, and rotating one class must not rotate the other.
	wopiSvc := wopi.NewService(queries, cfg.DeriveKey(wopi.KeyPurpose))
	// Only the pure-Go renderers run in-process. PDF and video need poppler
	// and ffmpeg, which live in cmd/worker; jobs for those kinds stay pending
	// until such a worker exists, and are never claimed-and-failed here.
	previewWorker := preview.NewWorker(queries, blobs,
		preview.ImageRenderer{}, preview.SVGRenderer{}, preview.TextRenderer{}).
		WithExtractors(preview.TextExtractor{})
	// Content search (M27) and the page index (M43) follow a node's current
	// version: a restored older version commits nothing, so it is
	// re-extracted here instead.
	fsSvc.SetRestoreHook(func(ctx context.Context, ver store.NodeVersion) {
		if err := previewWorker.Reindex(ctx, ver); err != nil {
			slog.WarnContext(ctx, "enqueue text extraction", "err", err)
		}
	})
	// Files stored before content search existed get indexed without an
	// operator step; the scan skips everything already indexed or queued.
	// Documents stored before pages (M43) get their page index the same way,
	// after the text scan so a version it just queued is not queued twice.
	go func() {
		if n, err := preview.BackfillText(ctx, queries); err != nil {
			slog.WarnContext(ctx, "text extraction backfill", "enqueued", n, "err", err)
			return
		} else if n > 0 {
			slog.InfoContext(ctx, "text extraction backfill", "enqueued", n)
		}
		if n, err := preview.BackfillPages(ctx, queries); err != nil {
			slog.WarnContext(ctx, "page index backfill", "enqueued", n, "err", err)
		} else if n > 0 {
			slog.InfoContext(ctx, "page index backfill", "enqueued", n)
		}
	}()
	// In-app notifications (M29). One service per process: its broker holds
	// the open streams, and the mention job below delivers through it, so
	// the job runs here and never in cmd/worker.
	notificationsSvc := notifications.NewService(queries, blobs, shareSvc)
	// Apps (M44, M51): uploaded by an administrator and loaded from the
	// database; their files are served from the artifact origin when there
	// is one, the same isolation published sites get.
	extHost := exthost.New(exthost.Config{
		Pool: deps.Pool, Store: queries, FS: fsSvc, Share: shareSvc, Notifications: notificationsSvc,
		SecretKey:   cfg.DeriveKey("exthost/backend-secret"),
		ExternalURL: cfg.ExternalURL,
		AssetBase:   appAssetBase(cfg.ArtifactURL, cfg.ExternalURL),
	})
	fsSvc.SetExtHooks(extHost)
	if err := extHost.Start(ctx); err != nil {
		return err
	}
	fsSvc.SetVersionHook(func(ctx context.Context, ver store.NodeVersion, name string) {
		if err := previewWorker.Enqueue(ctx, ver, name); err != nil {
			slog.WarnContext(ctx, "enqueue preview", "err", err)
		}
		if err := notificationsSvc.EnqueueMentions(ctx, ver); err != nil {
			slog.WarnContext(ctx, "enqueue mention notifications", "err", err)
		}
	})
	go previewWorker.Run(ctx)
	go notificationsSvc.Run(ctx)

	// Reclaims disk from blobs nothing references any more (without it,
	// every permanent delete leaks its bytes forever), re-hashes stored
	// blobs to find damage, and reconciles the store with the blobs table.
	go gc.NewWorker(queries, blobs, cfg.BlobScrubBytesPerDay).Run(ctx)

	// Purges tombstones past their space's retention window. Retention
	// defaults to 0 (never), so this is inert until a space opts in.
	go gc.NewTrashWorker(fsSvc).Run(ctx)

	// Sweep expired WOPI locks, dead sessions, aged security events and
	// read notifications past notifications.ReadRetention.
	//
	// The first two are pure housekeeping — an expired lock is ignored and an
	// expired session is refused on lookup — but the third is a retention
	// policy, and a default of "forever" is not one: the table takes a row on
	// every sign-in and every failed attempt, so an unbounded log is a slow
	// leak that also makes the console useless to read. File access events
	// are the bulk of it and have their own, shorter, retention.
	syscfg := sysconfig.NewService(queries, cfg)
	if err := syscfg.Reload(ctx, "default"); err != nil {
		slog.WarnContext(ctx, "sysconfig initial load", "err", err)
	}
	fsSvc.SetVersionRetention(func() int { return syscfg.VersionRetentionCount("default") })
	shareSvc.SetExternalSharing(syscfg.ExternalSharingEnabled)
	// Publishing (M50): where sites are served from (PP_ARTIFACT_URL, or
	// this origin under /a) and both keys are fixed at startup; the
	// instance switch is read on every request.
	publishSvc := publish.New(publish.Config{
		Store:       queries,
		Blobs:       blobs,
		TokenKey:    cfg.DeriveKey(publish.TokenKeyPurpose),
		GrantKey:    cfg.DeriveKey(publish.GrantKeyPurpose),
		ArtifactURL: cfg.ArtifactURL,
		ExternalURL: cfg.ExternalURL,
		MaxBytes:    cfg.MaxPublicationBytes,
		Enabled:     syscfg.ArtifactsEnabled,
	})

	// Resumable uploads stage under the blob root; the sweep drops those
	// idle past uploads.TTL, with their bytes.
	uploadsSvc, err := uploads.NewService(queries, cfg.UploadDir())
	if err != nil {
		return err
	}
	go uploadsSvc.Run(ctx, 15*time.Minute)

	// An office editor's session lives in the Document Server's memory until
	// the last person leaves, so a restart of either process in between loses
	// it. Asking for a save on a timer keeps what is lost to minutes.
	var officeForcesaver *office.Forcesaver
	if cfg.OnlyOfficeIntURL != "" {
		officeForcesaver = &office.Forcesaver{
			URL:    cfg.OnlyOfficeIntURL,
			Secret: cfg.OnlyOfficeJWTSecret,
			Keys:   queries.ListOfficeEditorLockTokens,
		}
	}
	if officeForcesaver != nil && cfg.OfficeAutosaveInterval > 0 {
		go officeForcesaver.Run(ctx, cfg.OfficeAutosaveInterval)
	}
	// The HTTP edge takes these as interfaces; a nil *Forcesaver stored in one
	// would read as present and panic on first use, so they stay nil without it.
	var officeSaver office.SessionSaver
	if officeForcesaver != nil {
		officeSaver = officeForcesaver
	}
	mailer := mail.New(syscfg.SMTP)
	notifier := notify.New(queries, mailer, syscfg, cfg.ExternalURL)
	go notifier.Run(ctx)

	auditSvc := audit.New(queries)
	// Raises security alerts from the log: a row, a metric and admin email.
	go alert.NewWatcher(queries, auditSvc, syscfg, notifier, metrics.Alerts).Run(ctx)
	go func() {
		ticker := time.NewTicker(5 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := wopiSvc.Sweep(ctx); err != nil {
					slog.WarnContext(ctx, "lock sweep", "err", err)
				}
				if n, err := authSvc.PurgeExpiredSessions(ctx); err != nil {
					slog.WarnContext(ctx, "session sweep", "err", err)
				} else if n > 0 {
					slog.InfoContext(ctx, "expired sessions purged", "count", n)
				}
				if n, err := authSvc.PurgeExpiredAgentTokens(ctx); err != nil {
					slog.WarnContext(ctx, "agent token sweep", "err", err)
				} else if n > 0 {
					slog.InfoContext(ctx, "expired agent tokens purged", "count", n)
				}
				_ = syscfg.Reload(ctx, "default")
				cutoff := pgtype.Timestamptz{Time: time.Now().Add(-syscfg.AuditRetention("default")), Valid: true}
				readCutoff := pgtype.Timestamptz{Time: time.Now().Add(-syscfg.ReadAuditRetention("default")), Valid: true}
				if n, err := auditSvc.Purge(ctx, cutoff, readCutoff); err != nil {
					slog.WarnContext(ctx, "security event sweep", "err", err)
				} else if n > 0 {
					slog.InfoContext(ctx, "aged security events purged", "count", n)
				}
				if n, err := notificationsSvc.Purge(ctx, time.Now().Add(-notifications.ReadRetention)); err != nil {
					slog.WarnContext(ctx, "notification sweep", "err", err)
				} else if n > 0 {
					slog.InfoContext(ctx, "read notifications purged", "count", n)
				}
				if n, err := preview.PurgeDoneJobs(ctx, queries, time.Now().Add(-preview.DoneJobRetention)); err != nil {
					slog.WarnContext(ctx, "job sweep", "err", err)
				} else if n > 0 {
					slog.InfoContext(ctx, "finished jobs purged", "count", n)
				}
				if _, err := shareSvc.PruneInvitationLog(ctx); err != nil {
					slog.WarnContext(ctx, "invitation log sweep", "err", err)
				}
				if _, err := queries.PruneGuestOTPs(ctx); err != nil {
					slog.WarnContext(ctx, "guest code sweep", "err", err)
				}
				if n, err := publishSvc.SweepExpired(ctx); err != nil {
					slog.WarnContext(ctx, "publication sweep", "err", err)
				} else if n > 0 {
					slog.InfoContext(ctx, "expired publications deleted", "count", n)
				}
			}
		}
	}()
	// Membership is a projection of the identity provider's organizations,
	// read from the ID token at sign-in and, when a directory is configured,
	// from the provider itself when a person lists their spaces. There is no
	// background sync: the provider is only asked where it is already being
	// asked something. Without a directory the token is all there is.
	var directory orgsync.Directory
	if cfg.Identity.Enabled() {
		directory = orgsync.NewClient(cfg.Identity)
	} else {
		slog.Info("no PP_IDP_ENDPOINT: running claim-only, membership changes reach pp-hub at the next sign-in")
	}
	orgSvc := orgsync.NewService(queries, spacesSvc, directory, cfg.OIDCIssuerExt, cfg.OrgClaims.AdminRole)
	authSvc.SetReconciler(orgSvc)
	// Personal spaces and invitations to addresses with no account: both
	// happen at sign-in, once membership is current.
	authSvc.SetSignInHook(personal.New(queries, spacesSvc, shareSvc, syscfg, auditSvc).OnSignIn)

	// The block editor's rooms (M39). Started below, once the listener is
	// bound: starting clears the locks a previous process's rooms left.
	collabHub := collab.New(fsSvc, shareSvc, queries, metrics.Collab,
		collab.Config{Origin: httpapi.OriginOf(cfg.ExternalURL)})
	// The single-page app, served on the API's own origin. Unset, the server
	// is API-only and something else (Vite in development) serves the bundle.
	var web *httpapi.WebApp
	if cfg.WebDir != "" {
		web, err = httpapi.NewWebApp(cfg.WebDir, cfg.OnlyOfficeURL, cfg.ExternalURL, cfg.ArtifactURL, cfg.PPOfficeURL)
		if err != nil {
			return err
		}
		slog.InfoContext(ctx, "serving web app", "dir", cfg.WebDir)
	}
	// Hostile Office parsing runs across a Unix socket, never in this
	// process with its database pool, CAS and session secrets.
	var officeEditor officeedit.Engine
	if cfg.OfficeAgentSocket != "" {
		officeEditor = officeedit.NewClient(cfg.OfficeAgentSocket)
	}
	ppOffice := ppoffice.New(cfg.PPOfficeURL, cfg.PPOfficeSecret, cfg.PPOfficeAPIKey)
	if ppOffice != nil {
		fsSvc.SetPPOfficeCopier(ppOffice)
		go ppOffice.RunDeletions(ctx, queries)
	}
	api := httpapi.NewServer(httpapi.Deps{
		PPOffice:       ppOffice,
		Auth:           authSvc,
		Spaces:         spacesSvc,
		FS:             fsSvc,
		Share:          shareSvc,
		Wopi:           wopiSvc,
		Preview:        previewWorker,
		Users:          usersSvc,
		Store:          queries,
		Pool:           deps.Pool,
		Blobs:          blobs,
		OrgSync:        orgSvc,
		Uploads:        uploadsSvc,
		Collab:         collabHub,
		OfficeEditor:   officeEditor,
		ExternalURL:    cfg.ExternalURL,
		OnlyOfficeURL:  cfg.OnlyOfficeURL,
		WopiServerURL:  cfg.WopiServerURL,
		MaxUploadBytes: cfg.MaxUploadBytes,
		TrustedProxies: cfg.TrustedProxies,
		SysConfig:      syscfg,
		Mail:           mailer,
		Notifier:       notifier,
		Notifications:  notificationsSvc,
		Metrics:        metrics.HTTP,
		Ext:            extHost,
		Web:            web,
		Publish:        publishSvc,
		OfficeSaver:    officeSaver,
	})
	if ppOffice != nil {
		go api.RunPPOfficeAccess(ctx)
	}
	srv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           api.Router(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	// WOPI has a listener of its own: nothing on the public one answers
	// /wopi, because those routes are authorized by a token in the URL and
	// exempt from the origin check and the rate limit. See Server.WopiRouter.
	wopiSrv := &http.Server{
		Addr:              cfg.WopiAddr,
		Handler:           api.WopiRouter(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	wopiLn, err := net.Listen("tcp", cfg.WopiAddr)
	if err != nil {
		return fmt.Errorf("wopi listener: %w", err)
	}

	// The listener first, the hub after it. Starting the hub releases every
	// room lock in the database, which is only right when no other process
	// is hosting rooms — and a process still serving on this address is
	// exactly what a failed bind reveals (a second copy started by mistake,
	// or a restart racing the old one's drain). Cleared before the bind, its
	// rooms would lose their locks to a process that then exits.
	ln, err := listenThenStart(cfg.Addr, func() error { return collabHub.Start(ctx) })
	if err != nil {
		_ = wopiLn.Close()
		return err
	}
	errCh := make(chan error, 2)
	go func() {
		slog.InfoContext(ctx, "listening", "addr", ln.Addr().String(), "external", cfg.ExternalURL)
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()
	go func() {
		slog.InfoContext(ctx, "wopi listening", "addr", wopiLn.Addr().String())
		if err := wopiSrv.Serve(wopiLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		// The rooms close once the listener has: a socket accepted while
		// they flush could open one nothing waits for. Their sockets are
		// hijacked connections, which Shutdown does not wait for, so the hub
		// closes them and writes every room back — alongside the drain of
		// ordinary requests rather than after it, so a slow download cannot
		// spend the grace period the rooms' unsaved edits need, and before
		// the database goes away with this function.
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		roomsClosed := make(chan error, 1)
		srv.RegisterOnShutdown(func() { roomsClosed <- collabHub.Shutdown(shutdownCtx) })
		// Notification streams never end on their own; without this,
		// Shutdown would wait out its whole grace period for them.
		srv.RegisterOnShutdown(notificationsSvc.Shutdown)
		// Likewise an extension's live streams.
		srv.RegisterOnShutdown(extHost.Close)
		err := errors.Join(srv.Shutdown(shutdownCtx), wopiSrv.Shutdown(shutdownCtx))
		return errors.Join(err, <-roomsClosed)
	}
}

// appAssetBase is where packaged apps' files are served (M51):
// PP_ARTIFACT_URL when it is set, so an app's frame is on an origin of its
// own like a published site, else this origin.
func appAssetBase(artifactURL, externalURL string) string {
	base := artifactURL
	if base == "" {
		base = externalURL
	}
	return strings.TrimRight(base, "/") + exthost.AssetPath
}

// listenThenStart binds addr and only then runs start, closing the listener
// if start fails. A bind that fails runs nothing.
func listenThenStart(addr string, start func() error) (net.Listener, error) {
	if addr == "" {
		addr = ":http" // as http.Server.ListenAndServe
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	if err := start(); err != nil {
		_ = ln.Close()
		return nil, err
	}
	return ln, nil
}

// waitForOIDC retries discovery until Logto is up (a cold one takes a while to
// migrate its own schema).
//
// It logs the first failure and then every tenth attempt. Silence here used to
// mean a container that is "running", never healthy, and says nothing for two
// minutes — and the cause is almost always one of two mundane things the error
// names precisely: the issuer is unreachable from inside the container, or the
// `issuer` in its discovery document does not match PP_OIDC_ISSUER (what
// PP_OIDC_ISSUER_EXTERNAL exists to resolve).
func waitForOIDC(ctx context.Context, cfg *config.Config, q *store.Queries, profiles *users.Service) (*auth.Service, error) {
	const maxAttempts = 60
	for attempt := 1; ; attempt++ {
		svc, err := auth.NewService(ctx, cfg, q, profiles)
		if err == nil {
			if attempt > 1 {
				slog.InfoContext(ctx, "oidc discovery succeeded", "attempts", attempt)
			}
			return svc, nil
		} else if attempt >= maxAttempts {
			return nil, fmt.Errorf("oidc not ready after %d attempts: %w", attempt, err)
		}
		if attempt == 1 || attempt%10 == 0 {
			slog.WarnContext(ctx, "oidc discovery failed, retrying",
				"attempt", attempt, "of", maxAttempts,
				"issuer", cfg.OIDCIssuerExt, "err", err)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}
