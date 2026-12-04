import { useCallback, useState } from "react";
import { toast } from "sonner";
import { plural } from "@lingui/core/macro";
import { useLingui } from "@lingui/react/macro";
// Node (file/folder) and version hooks.

import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  ApiError,
  copyNode,
  createDocument,
  createFolder,
  convertToPPOffice,
  convertToTeamFolder,
  createTeamFolder,
  deleteNode,
  emptyTrash,
  getChildren,
  getNode,
  getVersions,
  getTree,
  getTrash,
  getShared,
  getExternalShared,
  getNodeChildren,
  getNodePath,
  getNodePeople,
  moveImpact,
  moveNode,
  purgeNode,
  renameNode,
  restoreNode,
  restoreVersion,
} from "@/lib/api";
import type { DocumentKind, MoveImpact, Node, Principal } from "@/lib/api";
import { keys } from "./keys";

/**
 * Query options factory for children listing.
 *
 * No `placeholderData`: a folder never borrows another folder's rows while it
 * loads. That used to keep the previous folder on screen — clickable, feeding
 * the details panel and the breadcrumb — until the new answer swapped it out,
 * which is exactly the flicker it was meant to hide. A folder already in the
 * cache still renders its own rows instantly and refetches behind them; one
 * that is not shows its skeleton.
 */
export function childrenOptions(spaceId: string, parentId?: string) {
  return {
    queryKey: keys.children(spaceId, parentId),
    queryFn: () => getChildren(spaceId, parentId),
  } as const;
}

export function useChildren(spaceId: string, parentId?: string) {
  return useQuery(childrenOptions(spaceId, parentId));
}

/** A single node, for surfaces routed by node id alone (the editor page). */
export function nodeOptions(nodeId: string | undefined) {
  return {
    queryKey: keys.node(nodeId ?? ""),
    queryFn: () => getNode(nodeId as string),
    enabled: !!nodeId,
  };
}

export function useNode(nodeId: string | undefined) {
  return useQuery(nodeOptions(nodeId));
}

/**
 * Who gains and who loses access if these nodes move to `parentId`. Asked
 * while the move dialog is open, so the destination is `enabled`-gated: no
 * destination, no request.
 */
export function useMoveImpact(nodeIds: string[], parentId: string | undefined, enabled: boolean) {
  return useQuery({
    queryKey: ["move-impact", nodeIds.join(","), parentId ?? null],
    queryFn: async () => {
      const all = await Promise.all(nodeIds.map((id) => moveImpact(id, parentId)));
      // One warning for the whole selection: the same colleague losing three
      // files is one person losing access, not three lines.
      const merge = (pick: (i: MoveImpact) => Principal[]) => {
        const byKey: Record<string, Principal> = {};
        for (const impact of all) for (const p of pick(impact)) byKey[`${p.kind}:${p.name}`] = p;
        return Object.values(byKey);
      };
      return {
        losing: merge((i) => i.losing),
        gaining: merge((i) => i.gaining),
      } satisfies MoveImpact;
    },
    enabled: enabled && nodeIds.length > 0,
    // A refusal is an answer, not a flake: asking again only keeps the
    // server's sentence off the dialog for another second.
    retry: (failures, e) => failures < 1 && !(e instanceof ApiError && e.status < 500),
  });
}

/**
 * Invalidates the file listing for a space (root + every open folder), the
 * apps' node lists in the rail, and the page caches: every write that reshapes
 * a listing — create, rename, move, trash, restore — may retitle a page or
 * reshape a page tree too, and an app node is renamed, copied, trashed and
 * restored through the same mutations.
 */
export function useInvalidateChildren(spaceId: string) {
  const qc = useQueryClient();
  return () =>
    Promise.all([
      qc.invalidateQueries({ queryKey: ["children", spaceId] }),
      qc.invalidateQueries({ queryKey: keys.extNodesRoot(spaceId) }),
      qc.invalidateQueries({ queryKey: keys.pages }),
    ]);
}

export function useConvertToPPOffice(spaceId: string) {
  const invalidate = useInvalidateChildren(spaceId);
  return useMutation({ mutationFn: convertToPPOffice, onSuccess: invalidate });
}

export function useCreateFolder(spaceId: string, parentId?: string) {
  const invalidate = useInvalidateChildren(spaceId);
  return useMutation({
    mutationFn: (name: string) => createFolder(spaceId, name, parentId),
    onSuccess: invalidate,
  });
}

export function useCreateDocument(spaceId: string, parentId?: string) {
  const invalidate = useInvalidateChildren(spaceId);
  return useMutation({
    mutationFn: ({
      kind,
      name,
      template,
    }: {
      kind: DocumentKind;
      name: string;
      template?: { id: string; locale: string };
    }) => createDocument(spaceId, kind, name, parentId, template),
    onSuccess: invalidate,
  });
}

/**
 * Team folders only ever live at a space's top level, so this invalidates the
 * root listing and the tree rather than the folder the user is standing in.
 */
export function useCreateTeamFolder(spaceId: string) {
  const invalidate = useInvalidateChildren(spaceId);
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (name: string) => createTeamFolder(spaceId, name),
    onSuccess: () => {
      void invalidate();
      void qc.invalidateQueries({ queryKey: ["tree", spaceId] });
    },
  });
}

/**
 * Converting changes what the folder is, not where it is: its row, its place in
 * the tree, its details and everyone's capabilities on it and what is inside.
 * Every cached node and listing is therefore stale, not only the root's.
 */
export function useConvertToTeamFolder(spaceId: string) {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (nodeId: string) => convertToTeamFolder(nodeId),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ["children"] });
      void qc.invalidateQueries({ queryKey: ["node"] });
      void qc.invalidateQueries({ queryKey: ["tree", spaceId] });
      void qc.invalidateQueries({ queryKey: keys.spaces });
      // The folder stops being an owned entry point and becomes a granted one.
      void qc.invalidateQueries({ queryKey: ["shared"] });
    },
  });
}

export function useRenameNode(spaceId: string) {
  const invalidate = useInvalidateChildren(spaceId);
  return useMutation({
    mutationFn: ({ nodeId, name }: { nodeId: string; name: string }) => renameNode(nodeId, name),
    onSuccess: invalidate,
  });
}

export function useDeleteNode(spaceId: string) {
  const invalidate = useInvalidateChildren(spaceId);
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (nodeId: string) => deleteNode(nodeId),
    onSuccess: () => {
      void invalidate();
      // The node just became a trash row.
      void qc.invalidateQueries({ queryKey: keys.trash(spaceId) });
    },
  });
}

export function useCopyNode(spaceId: string) {
  const invalidate = useInvalidateChildren(spaceId);
  const qc = useQueryClient();
  return useMutation({
    mutationFn: ({ nodeId, parentId }: { nodeId: string; parentId?: string }) =>
      copyNode(nodeId, parentId),
    onSuccess: () => {
      void invalidate();
      void qc.invalidateQueries({ queryKey: ["tree", spaceId] });
      // A copy adds references, so the space's usage moved.
      void qc.invalidateQueries({ queryKey: keys.spaces });
    },
  });
}

export function useMoveNode(spaceId: string) {
  const invalidate = useInvalidateChildren(spaceId);
  const qc = useQueryClient();
  return useMutation({
    mutationFn: ({ nodeId, parentId }: { nodeId: string; parentId?: string }) =>
      moveNode(nodeId, parentId),
    onSuccess: () => {
      void invalidate();
      // Both the source and destination folders changed shape.
      void qc.invalidateQueries({ queryKey: ["tree", spaceId] });
    },
  });
}

export function useMoveNodes(spaceId: string) {
  const { t } = useLingui();
  const move = useMoveNode(spaceId);
  const [isPending, setIsPending] = useState(false);

  const moveNodes = useCallback(
    async (
      nodes: Node[],
      targetParentId: string | undefined,
    ): Promise<{ moved: number; movedIds: string[] }> => {
      const toMove = nodes.filter((n) => n.parent_id !== targetParentId);
      if (toMove.length === 0) return { moved: 0, movedIds: [] };

      setIsPending(true);
      let moved = 0;
      const movedIds: string[] = [];
      try {
        await Promise.all(
          toMove.map((node) =>
            move
              .mutateAsync({ nodeId: node.id, parentId: targetParentId })
              .then(() => {
                moved += 1;
                movedIds.push(node.id);
              })
              .catch((e: Error) => {
                const nodeName = node.name;
                toast.error(t`Could not move “${nodeName}”`, { description: e.message });
              }),
          ),
        );
        if (moved > 0) {
          toast.success(plural(moved, { one: "Moved # item", other: "Moved # items" }));
        }
        return { moved, movedIds };
      } finally {
        setIsPending(false);
      }
    },
    [move, t],
  );

  return { moveNodes, isPending: isPending || move.isPending };
}

// ─── Versions ────────────────────────────────────────────────────────────────

export function versionsOptions(nodeId: string | null) {
  return {
    queryKey: keys.versions(nodeId ?? ""),
    queryFn: () => getVersions(nodeId!),
    enabled: nodeId !== null,
  } as const;
}

export function useVersions(nodeId: string | null) {
  return useQuery(versionsOptions(nodeId));
}

export function useRestoreVersion(spaceId: string) {
  const invalidate = useInvalidateChildren(spaceId);
  const qc = useQueryClient();
  return useMutation({
    mutationFn: ({ nodeId, versionId }: { nodeId: string; versionId: string }) =>
      restoreVersion(nodeId, versionId),
    onSuccess: (_d, { nodeId }) => {
      void invalidate();
      void qc.invalidateQueries({ queryKey: keys.versions(nodeId) });
      void qc.invalidateQueries({ queryKey: keys.node(nodeId) });
      // The rendered current version is now the restored one.
      void qc.invalidateQueries({ queryKey: keys.document(nodeId) });
    },
  });
}

// ─── Tree / Trash / Shared (Sidebar) ─────────────────────────────────────────

export function treeOptions(spaceId: string | undefined, parentId?: string, enabled = true) {
  return {
    queryKey: keys.tree(spaceId ?? "", parentId),
    queryFn: () => getTree(spaceId as string, parentId),
    // The rail mounts above the space route, so it renders for a beat with no
    // space selected. Without this the tree would request `/spaces/undefined`.
    enabled: !!spaceId && enabled,
  } as const;
}

export function useTree(spaceId: string | undefined, parentId?: string, enabled = true) {
  return useQuery(treeOptions(spaceId, parentId, enabled));
}

export function useTrash(spaceId: string) {
  return useQuery({
    queryKey: keys.trash(spaceId),
    queryFn: () => getTrash(spaceId),
  });
}

export function useShared(spaceId: string) {
  return useQuery({
    queryKey: keys.shared(spaceId),
    queryFn: () => getShared(spaceId),
  });
}

/** Entry points in spaces the caller is not a member of. */
export function externalSharedOptions() {
  return {
    queryKey: keys.sharedExternal,
    queryFn: getExternalShared,
  } as const;
}

export function useExternalShared() {
  return useQuery(externalSharedOptions());
}

/** A folder's children by node id, for browsing outside one's spaces. */
export function useNodeChildren(nodeId: string | null) {
  return useQuery({
    queryKey: keys.nodeChildren(nodeId ?? ""),
    queryFn: () => getNodeChildren(nodeId!),
    enabled: nodeId !== null,
  });
}

/** Topmost viewable ancestor down to the node itself. */
export function useNodePath(nodeId: string | null) {
  return useQuery({
    queryKey: keys.nodePath(nodeId ?? ""),
    queryFn: () => getNodePath(nodeId!),
    enabled: nodeId !== null,
  });
}

/** Who can be mentioned on a document. */
export function nodePeopleOptions(nodeId: string) {
  return {
    queryKey: keys.nodePeople(nodeId),
    queryFn: () => getNodePeople(nodeId),
    staleTime: 60_000,
  } as const;
}

export function useNodePeople(nodeId: string | null) {
  return useQuery({ ...nodePeopleOptions(nodeId ?? ""), enabled: nodeId !== null });
}

/**
 * Lifting a node out of the trash. The listing, the tree and the trash panel
 * all change, so all three are invalidated; the result says whether the node
 * had to be relocated or renamed on the way back, which the caller reports.
 */
export function useRestoreNode(spaceId: string) {
  const invalidate = useInvalidateChildren(spaceId);
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (nodeId: string) => restoreNode(nodeId),
    onSuccess: () => {
      void invalidate();
      void qc.invalidateQueries({ queryKey: keys.trash(spaceId) });
      void qc.invalidateQueries({ queryKey: ["tree", spaceId] });
    },
  });
}

/**
 * A purge can hand content back rather than destroy it: subtrees the purger
 * does not own move to their owner's top level. That changes folder listings
 * and the tree, not just the trash, so everything node-shaped is invalidated.
 */
export function usePurgeNode(spaceId: string) {
  const invalidate = useInvalidateChildren(spaceId);
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (nodeId: string) => purgeNode(nodeId),
    onSuccess: () => {
      void invalidate();
      void qc.invalidateQueries({ queryKey: keys.trash(spaceId) });
      void qc.invalidateQueries({ queryKey: ["tree", spaceId] });
      // Storage is released, so the rail meter is stale.
      void qc.invalidateQueries({ queryKey: keys.spaces });
    },
  });
}

export function useEmptyTrash(spaceId: string) {
  const invalidate = useInvalidateChildren(spaceId);
  const qc = useQueryClient();
  return useMutation({
    mutationFn: () => emptyTrash(spaceId),
    onSuccess: () => {
      void invalidate();
      void qc.invalidateQueries({ queryKey: keys.trash(spaceId) });
      void qc.invalidateQueries({ queryKey: ["tree", spaceId] });
      void qc.invalidateQueries({ queryKey: keys.spaces });
    },
  });
}
