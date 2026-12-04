import { useQuery } from "@tanstack/react-query";
import { ApiError, createPPOfficeSession, getPPOfficeConfig } from "@/lib/api";
import { keys } from "./keys";

/** Whether this instance has PP Office. False while unknown, and for guests, who may not ask. */
export function usePPOfficeEnabled(): boolean {
  const config = useQuery({
    queryKey: keys.ppOffice,
    queryFn: getPPOfficeConfig,
    staleTime: Infinity,
    retry: false,
  });
  return config.data?.enabled === true;
}

/**
 * Tokens live five minutes. Renewing every minute is how soon an open editor
 * learns its access changed, after the server has revoked the old token.
 */
const RENEW_EVERY = 60 * 1000;

/** The server saying this person may no longer have the document open. */
export function isSessionRefused(error: unknown): boolean {
  return error instanceof ApiError && [401, 403, 404].includes(error.status);
}

/**
 * The editor session of an open document, renewed while it stays open — each
 * renewal asks about permissions again. Not kept once it closes, so the token
 * does not sit in the cache.
 */
export function usePPOfficeSession(nodeId: string) {
  return useQuery({
    queryKey: keys.ppOfficeSession(nodeId),
    queryFn: () => createPPOfficeSession(nodeId),
    gcTime: 0,
    staleTime: RENEW_EVERY,
    refetchInterval: (query) => (isSessionRefused(query.state.error) ? false : RENEW_EVERY),
    refetchIntervalInBackground: true,
    // A machine waking from sleep holds an expired token.
    refetchOnWindowFocus: true,
    refetchOnReconnect: true,
    retry: (count, error) => !isSessionRefused(error) && count < 2,
  });
}
