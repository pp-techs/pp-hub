import { useEffect, useLayoutEffect, useRef, useState } from "react";
import { Trans, useLingui } from "@lingui/react/macro";
import { useQueryClient } from "@tanstack/react-query";
import { toast } from "sonner";
import type { Node, PPOfficeSession } from "@/lib/api";
import { ppOfficeTheme } from "@/lib/pp-office-theme";
import { isSessionRefused, keys, usePPOfficeSession, useRenameNode } from "@/lib/queries";
import { useTheme } from "@/components/theme-provider";

/**
 * A PP Office document, in a frame pointing straight at its own origin. The
 * session token is handed over by message, never in the frame's address.
 */
export function PPOfficeEditor({ node }: { node: Node }) {
  const { data: session, error } = usePPOfficeSession(node.id);
  // Access that has gone closes the frame; a renewal that merely failed does
  // not, since the token already handed over still runs out by itself.
  const open = session && !isSessionRefused(error) ? session : undefined;

  // The editor says when the document was renamed there; the file follows,
  // keeping its extension. Only for someone who could have renamed it.
  const rename = useRenameNode(node.space_id);
  const queryClient = useQueryClient();
  const onRenamed = (title: string) => {
    if (open?.mode !== "write") return;
    const extension = /\.pp(doc|sheet)$/i.exec(node.name)?.[0] ?? "";
    const name = `${title}${extension}`;
    if (name === node.name) return;
    rename.mutate(
      { nodeId: node.id, name },
      {
        onSuccess: () => queryClient.invalidateQueries({ queryKey: keys.node(node.id) }),
        onError: (cause) => toast.error(cause.message),
      },
    );
  };

  // A different level of access needs a fresh editor.
  if (open) {
    return <PPOfficeFrame key={`${open.url} ${open.mode}`} session={open} onRenamed={onRenamed} />;
  }
  return error ? (
    <p className="text-destructive flex flex-1 items-center justify-center text-sm">
      {error.message}
    </p>
  ) : (
    <p className="text-muted-foreground flex flex-1 items-center justify-center text-sm">
      <Trans>Opening editor…</Trans>
    </p>
  );
}

function PPOfficeFrame({
  session,
  onRenamed,
}: {
  session: PPOfficeSession;
  onRenamed: (title: string) => void;
}) {
  const { t, i18n } = useLingui();
  // The editor takes this app's language and light or dark. The address carries
  // the theme it starts in; later changes go by message, so as not to reload.
  const { resolvedTheme } = useTheme();
  const [firstTheme] = useState(resolvedTheme);
  const mode = useRef(resolvedTheme);
  const frame = useRef<HTMLIFrameElement>(null);
  const token = useRef(session.token);
  const ready = useRef(false);
  const origin = new URL(session.url).origin;
  const documentId = decodeURIComponent(new URL(session.url).pathname.split("/").pop() ?? "");
  // The listener outlives renders; it calls the newest handler.
  const renamed = useRef(onRenamed);
  useLayoutEffect(() => {
    renamed.current = onRenamed;
  });

  // Before the frame can have loaded, so its first `ready` is not missed.
  useLayoutEffect(() => {
    const onMessage = (event: MessageEvent) => {
      const editor = frame.current?.contentWindow;
      if (!editor || event.source !== editor || event.origin !== origin) return;
      const data = event.data as { type?: unknown; id?: unknown; name?: unknown } | null;
      if (data?.type === "pp-office:renamed") {
        if (data.id === documentId && typeof data.name === "string" && data.name.trim()) {
          renamed.current(data.name.trim());
        }
        return;
      }
      if (data?.type !== "pp-office:ready") return;
      // Again after every reload of the frame.
      ready.current = true;
      editor.postMessage({ type: "pp-office:theme", theme: ppOfficeTheme(mode.current) }, origin);
      editor.postMessage({ type: "pp-office:token", token: token.current }, origin);
    };
    window.addEventListener("message", onMessage);
    return () => window.removeEventListener("message", onMessage);
  }, [origin, documentId]);

  useEffect(() => {
    token.current = session.token;
    if (!ready.current) return;
    frame.current?.contentWindow?.postMessage(
      { type: "pp-office:token", token: session.token },
      origin,
    );
  }, [session.token, origin]);

  useEffect(() => {
    mode.current = resolvedTheme;
    if (!ready.current) return;
    // After the provider, whose effect runs later, has switched the tokens.
    const later = setTimeout(() => {
      frame.current?.contentWindow?.postMessage(
        { type: "pp-office:theme", theme: ppOfficeTheme(resolvedTheme) },
        origin,
      );
    });
    return () => clearTimeout(later);
  }, [resolvedTheme, origin]);

  return (
    <iframe
      ref={frame}
      src={`${session.url}?embed=${encodeURIComponent(window.location.origin)}&lang=${i18n.locale}&theme=${firstTheme}`}
      title={t`PP Office editor`}
      className="min-h-0 flex-1 border-0"
      referrerPolicy="no-referrer"
      // Not allowed to navigate the page that frames it.
      sandbox="allow-scripts allow-same-origin allow-forms allow-modals allow-popups allow-downloads"
      allow="clipboard-read; clipboard-write"
      allowFullScreen
    />
  );
}
