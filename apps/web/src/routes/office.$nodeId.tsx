import { Link, createFileRoute } from "@tanstack/react-router";
import { useQuery } from "@tanstack/react-query";
import { Trans } from "@lingui/react/macro";
import { msg } from "@lingui/core/macro";
import { buttonVariants } from "@workspace/ui/components/button";
import { nodeOptions, requireAuth } from "@/lib/queries";
import { pageTitle } from "@/lib/i18n";
import { useDocumentTitle, useFavicon } from "@/lib/use-page-head";
import { faviconFor } from "@/components/node-icon";
import { PPOfficeEditor } from "@/components/pp-office-frame";

/**
 * A PP Office document on a page of its own, outside the drive shell: the
 * editor brings its own title, menus, people and comments, so the shell around
 * it would only say them twice.
 */
export const Route = createFileRoute("/office/$nodeId")({
  head: () => ({ meta: [{ title: pageTitle(msg`Opening`) }] }),
  beforeLoad: async ({ context, location }) => {
    await requireAuth(context.queryClient, location.href);
  },
  component: OfficePage,
});

function OfficePage() {
  const { nodeId } = Route.useParams();
  const { data: node, error } = useQuery(nodeOptions(nodeId));
  useDocumentTitle(node?.name);
  useFavicon(node ? faviconFor(node.name) : undefined);

  return (
    <div className="flex h-svh flex-col">
      {node ? (
        <PPOfficeEditor key={node.id} node={node} />
      ) : error ? (
        <div className="flex flex-1 flex-col items-center justify-center gap-3">
          <p className="text-destructive text-sm">{error.message}</p>
          <Link to="/drive" className={buttonVariants({ variant: "outline" })}>
            <Trans>Back to Drive</Trans>
          </Link>
        </div>
      ) : (
        <p className="text-muted-foreground flex flex-1 items-center justify-center text-sm">
          <Trans>Opening editor…</Trans>
        </p>
      )}
    </div>
  );
}
