import { Link, Outlet, createFileRoute, redirect, useLocation } from "@tanstack/react-router";
import { FolderPlus, Users } from "lucide-react";
import { useEffect } from "react";
import type { CSSProperties } from "react";
import { Trans } from "@lingui/react/macro";
import { msg } from "@lingui/core/macro";
import { buttonVariants } from "@workspace/ui/components/button";
import { fetchSpaces, requireAuth, useExternalShared, useMe, useSpaces } from "@/lib/queries";
import { useUiStore } from "@/lib/ui-store";
import { useActiveSpaceId } from "@/lib/use-active-space";
import { DriveWriteProvider } from "@/components/drive-write";
import { AppSidebar } from "@/components/app-sidebar";
import { HeaderSlotProvider } from "@/components/header-slot";
import { SiteHeader } from "@/components/site-header";
import { TransferTray } from "@/components/transfer-tray";
import { CommandPalette } from "@/components/command-palette";
import { NodePanels } from "@/components/node-panels";
import { SettingsHashBridge } from "@/components/settings/settings-hash-bridge";
import { SidebarInset, SidebarProvider } from "@workspace/ui/components/sidebar";
import { pageTitle } from "@/lib/i18n";
export const Route = createFileRoute("/drive")({
  head: () => ({ meta: [{ title: pageTitle(msg`Drive`) }] }),
  beforeLoad: async ({ context, location }) => {
    const { queryClient } = context;
    // The spaces list doesn't depend on who signs in, so it goes out
    // alongside the auth check rather than behind it; nested routes pick up
    // the same in-flight query through the cache. The noop catch keeps a 401
    // from surfacing as unhandled when auth redirects to /login first.
    const spacesPromise = fetchSpaces(queryClient);
    spacesPromise.catch(() => {});
    const me = await requireAuth(queryClient, location.href);
    // A guest has no space to land in: what was shared with them is the
    // whole of their drive.
    if (me.kind === "guest" && /^\/drive\/?$/.test(location.pathname)) {
      throw redirect({ to: "/drive/shared", search: { dir: undefined } });
    }
    if (/^\/drive\/?$/.test(location.pathname)) {
      const spaces = await spacesPromise;
      if (spaces.length > 0) {
        const last = useUiStore.getState().lastSpaceId;
        // The remembered space may have been deleted since it was recorded;
        // failing that, the person's own drive comes before any organization.
        const target =
          spaces.find((s) => s.id === last)?.id ??
          spaces.find((s) => s.id === me.personal_space_id)?.id ??
          spaces[0].id;
        throw redirect({
          to: "/drive/$spaceId",
          params: { spaceId: target },
          search: { dir: undefined },
        });
      }
    }
  },
  component: DriveLayout,
});

function DriveLayout() {
  const spaces = useSpaces();
  // The external-shares browser — and a file opened from it — lives outside
  // any space, so it shows even for somebody who belongs to none.
  const onExternal = useLocation({ select: (l) => /^\/drive\/shared(\/|$)/.test(l.pathname) });
  const showLanding = spaces.data?.length === 0 && !onExternal;
  const spaceId = useActiveSpaceId();
  const setPaletteOpen = useUiStore((s) => s.setPaletteOpen);
  // A guest has nothing to search: the palette's endpoints are closed to them.
  const guest = useMe().data?.kind === "guest";

  // Bound once for the whole drive, so ⌘K works from the listing, a panel or
  // the rail. The palette itself only handles keys while it is open.
  useEffect(() => {
    if (guest) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key.toLowerCase() === "k" && (e.metaKey || e.ctrlKey)) {
        e.preventDefault();
        setPaletteOpen(true);
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [guest, setPaletteOpen]);

  return (
    // `HeaderSlotProvider` and `DriveWriteProvider` wrap the provider, never
    // sit between it and `SidebarInset`: the inset's margin/rounding is
    // `peer-data-[variant=inset]`, which only matches while the inset is a
    // direct sibling of the sidebar.
    <HeaderSlotProvider>
      <DriveWriteProvider>
        {/* `SidebarProvider` is only `min-h-svh`; the drive clamps to the
            viewport and scrolls inside the listing, so the shell pins the
            height here. Miss this and the listing grows the page instead of
            its own scroller — which is also what the marquee band measures
            against. */}
        <SidebarProvider
          className="h-svh overflow-hidden"
          style={
            {
              "--header-height": "calc(var(--spacing) * 12)",
            } as CSSProperties
          }
        >
          <AppSidebar variant="inset" spaceId={spaceId} />

          <SidebarInset className="min-h-0 overflow-hidden">
            {/* One header, always on top: navigation on the left, and on a file its controls on the right. */}
            <SiteHeader />
            <div className={showLanding ? "flex flex-1 flex-col" : "hidden"}>
              <LandingPage />
            </div>
            <div className={showLanding ? "hidden" : "flex min-h-0 flex-1 flex-col"}>
              <Outlet />
            </div>
          </SidebarInset>

          {/* Mounted by the shell so uploads survive navigating between folders. */}
          <TransferTray />
          {!guest && <CommandPalette />}
          {/* Versions — opened from the listing, Recent or an open file. */}
          <NodePanels />
          {/* Renders nothing: it only turns `#settings/<pane>` into an open
              settings dialog. It lives here rather than at the root because
              the fragment means nothing on the login page or a share link. */}
          <SettingsHashBridge />
        </SidebarProvider>
      </DriveWriteProvider>
    </HeaderSlotProvider>
  );
}

function LandingPage() {
  const hasExternal = (useExternalShared().data?.length ?? 0) > 0;

  // Spaces follow the identity provider's organizations and are never made
  // here, so a person in none has nothing to create: the fix is upstream.
  return (
    <div className="flex flex-1 flex-col items-center justify-center gap-4 p-8">
      <FolderPlus className="text-muted-foreground size-16" />
      <h1 className="text-xl font-semibold">
        <Trans>You are not in any space yet</Trans>
      </h1>
      {hasExternal ? (
        <>
          <p className="text-muted-foreground max-w-sm text-center">
            <Trans>People outside your organization have shared files with you.</Trans>
          </p>
          <Link to="/drive/shared" search={{ dir: undefined }} className={buttonVariants()}>
            <Users data-icon="inline-start" /> <Trans>Open Shared from outside</Trans>
          </Link>
        </>
      ) : (
        <p className="text-muted-foreground max-w-sm text-center">
          <Trans>
            Spaces follow the organizations you belong to at your identity provider. Ask an
            administrator to add you to one — it appears here the next time you sign in.
          </Trans>
        </p>
      )}
    </div>
  );
}
