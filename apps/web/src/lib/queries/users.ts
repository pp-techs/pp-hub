// User management query hooks.

import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  updateMyProfile,
  uploadAvatar,
  listUsers,
  listSecurityEvents,
  listSessions,
  revokeSession,
  revokeOtherSessions,
  listAgentTokens,
  createAgentToken,
  revokeAgentToken,
  getSpaceMembers,
  getSpaceDepartures,
  completeDeparture,
} from "@/lib/api/users";
import type { AgentTokenPurpose, SecurityEventFilters, SecurityEventPage } from "@/lib/api";
import { keys } from "./keys";
// ─── Profile ─────────────────────────────────────────────────────────────────

// Reading the profile is `useMe()` in ./auth — one identity query, one key.

export function useUpdateProfile() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: updateMyProfile,
    onSuccess: () => qc.invalidateQueries({ queryKey: keys.me }),
  });
}

export function useUploadAvatar() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: uploadAvatar,
    onSuccess: () => qc.invalidateQueries({ queryKey: keys.me }),
  });
}

// ─── Sessions ────────────────────────────────────────────────────────────────

export function useSessions() {
  return useQuery({
    queryKey: keys.sessions,
    queryFn: listSessions,
  });
}

export function useRevokeSession() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: revokeSession,
    onSuccess: () => qc.invalidateQueries({ queryKey: keys.sessions }),
  });
}

export function useRevokeOtherSessions() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: revokeOtherSessions,
    onSuccess: () => qc.invalidateQueries({ queryKey: keys.sessions }),
  });
}

// ─── Agent Tokens ────────────────────────────────────────────────────────────

/**
 * The caller's tokens for one purpose. The server lists both purposes in one
 * response, so both sections share one query and each keeps its own slice.
 */
export function useAgentTokens(purpose: AgentTokenPurpose) {
  return useQuery({
    queryKey: keys.agentTokens,
    queryFn: listAgentTokens,
    select: (tokens) => tokens.filter((t) => t.purpose === purpose),
  });
}

/**
 * No invalidation on success: the dialog that shows the new secret refreshes
 * the list when it closes, so the row does not appear behind it mid-copy.
 */
export function useCreateAgentToken() {
  return useMutation({ mutationFn: createAgentToken });
}

export function useRevokeAgentToken() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: revokeAgentToken,
    onSuccess: () => qc.invalidateQueries({ queryKey: keys.agentTokens }),
  });
}

// ─── Admin ───────────────────────────────────────────────────────────────────
export function usersOptions(limit = 50, offset = 0) {
  return {
    queryKey: [...keys.users, limit, offset],
    queryFn: () => listUsers(limit, offset),
  };
}

export function useUsers(limit = 50, offset = 0) {
  return useQuery(usersOptions(limit, offset));
}

/**
 * How many log rows a page holds. Fixed rather than a parameter: the cache
 * key is (filters, offset), so two callers asking for different page sizes at
 * the same offset would read each other's page.
 */
export const SECURITY_PAGE_SIZE = 50;

/**
 * A page of the instance security log. `placeholderData` keeps the previous
 * page on screen while the next one loads, so paging through a long run of
 * failed sign-ins does not blink the table away under the reader.
 */
export function useSecurityEvents(filters: SecurityEventFilters, offset = 0) {
  return useQuery({
    queryKey: keys.securityEvents(filters, offset),
    queryFn: () => listSecurityEvents({ ...filters, offset, limit: SECURITY_PAGE_SIZE }),
    placeholderData: (prev: SecurityEventPage | undefined) => prev,
  });
}

// ─── Space Members ───────────────────────────────────────────────────────────

export function useSpaceMembers(spaceId: string | null) {
  return useQuery({
    queryKey: keys.members(spaceId ?? ""),
    queryFn: () => getSpaceMembers(spaceId!),
    enabled: !!spaceId,
  });
}

// ─── Pending Handovers ───────────────────────────────────────────────────────

/**
 * People who have left the organization and whose content has not been handed
 * over yet. Admin-gated on the server, so the query waits on the admin check
 * rather than firing and 403-ing.
 */
export function useSpaceDepartures(spaceId: string, enabled = true) {
  return useQuery({
    queryKey: keys.departures(spaceId),
    queryFn: () => getSpaceDepartures(spaceId),
    enabled,
  });
}

export function useCompleteDeparture(spaceId: string) {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (userId: string) => completeDeparture(spaceId, userId),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: keys.members(spaceId) });
      void qc.invalidateQueries({ queryKey: keys.departures(spaceId) });
    },
  });
}
