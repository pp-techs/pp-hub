import { createModal } from "@buiducnhat/better-modal";
import { Trans, useLingui } from "@lingui/react/macro";
import { FileInput } from "lucide-react";
import { toast } from "sonner";
import { Button } from "@workspace/ui/components/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@workspace/ui/components/dialog";
import type { Node } from "@/lib/api";
import { openFile } from "@/lib/open-file";
import { useConvertToPPOffice } from "@/lib/queries";

type Props = {
  node: Node;
};

/**
 * Asks before making a PP Office copy of a .docx or .xlsx: it is a second file,
 * and editing one does not change the other. Owns its mutation, since the menu
 * entry that opens it has no hooks to run one from.
 */
export const PPOfficeConvertDialog = createModal<Props, boolean>(
  "pp-office-convert",
  ({ node, modal }) => {
    const { t } = useLingui();
    const convert = useConvertToPPOffice(node.space_id);
    const fileName = node.name;

    return (
      <Dialog open={modal.visible} onOpenChange={(open) => !open && modal.resolve(false)}>
        <DialogContent className="sm:max-w-md">
          <DialogHeader>
            <DialogTitle className="flex items-center gap-2">
              <FileInput className="size-4 shrink-0" />
              <Trans>Convert to PP Office</Trans>
            </DialogTitle>
            <DialogDescription>
              <Trans>
                Makes a PP Office copy of “{fileName}” in the same folder and opens it. The original
                stays as it is, and later changes to one do not reach the other. Some formatting may
                not carry over.
              </Trans>
            </DialogDescription>
          </DialogHeader>
          <DialogFooter>
            <Button type="button" variant="outline" onClick={() => modal.resolve(false)}>
              <Trans>Cancel</Trans>
            </Button>
            <Button
              type="button"
              disabled={convert.isPending}
              onClick={() =>
                convert.mutate(node.id, {
                  onSuccess: ({ node: made, report }) => {
                    const left = Object.entries(report ?? {})
                      .map(([what, count]) => `${what} (${count})`)
                      .join(", ");
                    if (left) {
                      toast.warning(t`Converted, but some content was left out`, {
                        description: left,
                        duration: 15_000,
                      });
                    }
                    modal.resolve(true);
                    openFile(made);
                  },
                  onError: (e) =>
                    toast.error(t`Could not convert “${fileName}”`, { description: e.message }),
                })
              }
            >
              <Trans>Convert</Trans>
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    );
  },
);
