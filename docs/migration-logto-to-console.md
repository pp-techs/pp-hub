# Migrating a pp-hub from Logto to pp-cloud-console

For an existing install whose people, organizations and files must survive the switch of identity
provider. Scripts: [`deploy/migration/logto-to-console/`](../deploy/migration/logto-to-console/).
Written from the code, and the SQL steps rehearsed on a restored copy of a development database
(see [What was and was not tested](#what-was-and-was-not-tested)).

Nothing in pp-hub's schema changes. The migration is: **create the same people and organizations in
the console, re-point each space at its console organization, switch the environment, let people
sign in again.**

## What pp-hub does at a person's first console sign-in

Read from `auth.resolveUser` and `orgsync.ReconcileUser`; every risk below follows from these rules.

1. **Account match is by exact e-mail** (`GetUserByEmail`: `WHERE email = $1`, case-sensitive) and
   only if the console reports `email_verified`. A match re-points the existing account (files,
   shares, personal space stay). **No match creates a new, empty account** and the old one is orphaned.
2. **Per linked space the person belongs to** (`spaces.idp_org_id`):
   - console organization lists them: they are added, and their role is applied (`admin` = member of
     the space's Admin group; any other role removes them from it);
   - console organization exists but does **not** list them: they are **removed** from the space and
     from its groups immediately (`RevokeMembership`), and a departure is queued for an admin;
   - console organization unknown (404, which every Logto organization id is, being no UUID): the
     space is **unlinked and kept**, members unchanged.
3. Existing browser sessions keep working but are not synced until the person signs in again.
4. Personal spaces and spaces never linked are not touched.

## Risks, in the order they bite

| #   | Risk                                                                                                                                                                                                                            | Where you see it                       | What to do                                                                                                                                          |
| --- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | -------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------- |
| 1   | **Duplicate empty accounts.** Console account spelled differently from pp-hub's stored e-mail (`Foo@x.com` vs `foo@x.com`).                                                                                                     | inventory 5-6, preflight D/H, verify 2 | Create console accounts with **exactly** pp-hub's spelling.                                                                                         |
| 2   | **People removed from their space** (and from custom groups) because the console organization does not list them.                                                                                                               | preflight D, verify 5-6                | Make console membership a superset of every mapped space before cutover.                                                                            |
| 3   | **Role changes / a space with no admin.** Console `member` demotes a pp-hub admin.                                                                                                                                              | preflight E, F                         | Set console roles to match, or accept the listed changes.                                                                                           |
| 4   | **Nobody can sign in who has no console account.** Their personal space is stranded.                                                                                                                                            | preflight G                            | Create them first, or consciously leave them out.                                                                                                   |
| 5   | **Passwords do not migrate.** The console accepts only argon2id; Logto's hashes are not portable. It sends no e-mail and has no reset flow.                                                                                     | n/a                                    | Invitation links (below), or Google sign-in for existing accounts.                                                                                  |
| 6   | **No bulk user import in the console.** Its API lists and suspends users but cannot create them.                                                                                                                                | n/a                                    | Accounts are created when an invitation is accepted. Direct SQL is possible (see below) but unsupported.                                            |
| 7   | **Issuer is permanent.** `PP_OIDC_ISSUER` becomes the console's `PUBLIC_URL` and is stored on every account.                                                                                                                    | n/a                                    | Decide the final https hostname first.                                                                                                              |
| 8   | **Machine client must be granted the console API.** Its token's resource must equal `PUBLIC_URL + "/api/"`, with scopes `users:read organizations:read`. Hit locally: a client granted another origin's resource gets no token. | pp-hub log at start-up                 | Grant it in the console before starting pp-hub.                                                                                                     |
| 9   | **Connected agents (Claude, ChatGPT) must reconnect.** Their OAuth tokens are Logto's. Personal access tokens (`pph_`) and WebDAV tokens are unaffected.                                                                        | inventory 9                            | Announce. The console needs a resource `https://<hub>/mcp/`; token verification against console-issued ES256 tokens is **not tested**, rehearse it. |
| 10  | **Releases.** Production runs image 1.8.3, which still needs `PP_LOGTO_*` and Logto's Management API. The `PP_IDP_*` build is not released.                                                                                     | Dokploy env                            | Image and env change in the same window.                                                                                                            |
| 11  | **Console is not deployed anywhere yet** (no production compose; pentest and OIDC conformance not done per its scope doc).                                                                                                      | n/a                                    | Treat as a prerequisite project, with backups before anything else.                                                                                 |
| 12  | Logto may serve other applications.                                                                                                                                                                                             | Logto console, Applications            | Check before decommissioning; keep it running for the rollback window anyway.                                                                       |

## Getting people and organizations into the console

Source of truth for who belongs where is **Logto** (list organizations, members and roles from its
Management API: `GET /api/organizations`, `GET /api/organizations/{id}/users`; confirm the exact
shape against your Logto version). pp-hub's own tables are a convenient cross-check, not the source:
members who have not signed in since the last sync may be missing there.

Supported path, using only the console's API (machine token with `organizations:write`, or an owner):

1. `POST /api/v1/organizations {name, slug, adminEmail}`: creates the organization and an invitation
   for its first admin. Keep the returned **organization UUID** next to the Logto organization id: that
   is `org_map.csv`.
2. `POST /api/v1/organizations/{id}/invitations {email, role}` per member, `role` = `admin` or
   `member`, **e-mail exactly as pp-hub stores it**.
3. The console shows the link; it does not send mail. Hand each person their link (7 days). Accepting
   creates the account with a verified e-mail and the chosen password and adds the membership.
   Someone who already has a console account must be signed in to accept.

Alternative for a few people: insert rows into the console's `users` (`email_verified = true`,
`password_hash` null) and `memberships` directly, then let them in with the Google connector (it signs
in existing accounts by verified e-mail; platform staff are excluded and keep password + TOTP). This
bypasses the audit trail; do it only with a console backup in hand.

## Runbook

**T-7 days: the console**

- Deploy it (Dokploy, own Postgres with a role allowed to create `pp_organization`, `CONSOLE_SECRET_KEY`
  of 32+ random characters kept in a password manager, https `PUBLIC_URL`). Back up its database to
  R2 and test one restore. Enroll the owner's TOTP and keep the recovery codes.
- Register the pp-hub **web** application (redirect `<hub>/auth/callback`, first-party) and the
  **machine** application (scopes above, granted `PUBLIC_URL/api/`). Create the resource
  `https://<hub>/mcp/`.

**T-5 days: people and organizations**

- Run `01-inventory.sql` on the production hub database (read-only). Read sections 5 and 6 first.
- Create organizations and invitations as above. Export the three CSVs (commands in `00-inputs.sql`;
  from the console database: `select email, email_verified, status from users` and the memberships
  join), load them, run `03-preflight.sql`. Repeat until D, E, F, G, H are empty or accepted
  one by one.

**T-1 day: rehearsal.** Restore last night's hub backup into a scratch database, run `02` to `06`
against it, start the new hub image against the real console with a throwaway `PP_EXTERNAL_URL` or a
staging copy, and sign in as a real admin, a plain member and an agent client.

**T0: cutover window (announce it)**

1. Take a Dokploy backup and `pg_dump` of the hub database; confirm both exist.
2. Stop pp-hub (all of its services, including the worker).
3. `02-snapshot.sql`, then `04-remap.sql` dry run, read its numbers, then again with `-v commit=1`.
4. In Dokploy: new image tag, `PP_OIDC_ISSUER`, `PP_OIDC_CLIENT_ID/SECRET`, `PP_IDP_ENDPOINT`,
   `PP_IDP_M2M_CLIENT_ID/SECRET`, `PP_IDP_API_RESOURCE`; remove `PP_LOGTO_*`, `PP_OIDC_PHONE_SCOPE`.
   Note the old values somewhere first.
5. Start it. Check the log for `oidc ready` with the console as issuer.
6. Smoke test in this order: owner signs in and sees the right spaces and roles; open a file and an
   Office document; one plain member; reconnect one agent.
7. Invite everyone to sign in. Do it in waves if the organization is large, running step 5 below
   between waves.

**T0 to T+2 days: verify.** `05-verify.sql` after the first sign-ins and again each morning: duplicates,
lost members, lost group memberships, pending departures. A lost member is fixed by adding them to the
console organization and having them sign in again; their group memberships come back from the
snapshot (`group_members_before`) by hand.

**Rollback** (any time in the window, cheaper the earlier): stop pp-hub, `06-rollback.sql` dry run then
`-v commit=1`, restore the old image tag and env values, start. People sign in again. Accounts created
after the snapshot are listed for a human decision; names and e-mails refreshed from the console are
not reverted.

**T+14 days.** If nobody asked for a rollback and nothing else uses it, stop Logto and keep its volume
backup.

## What was and was not tested

Tested: scripts `01` to `06` against a restored copy of a development hub database, with a synthetic
mapping: the inventory sections, preflight reporting a case mismatch, a missing account, a role
demotion and a space left without an admin; `02` refusing a second snapshot; `04` as a dry run and
committed (spaces re-pointed, sessions of the old issuer deleted); `05` reporting a duplicate account, a
lost member and a recorded departure; `06` restoring identity, link and membership and listing the
duplicate. Separately, a throwaway `orgsync` test (not kept in the repository) showed that without the
remap a first sign-in creates a new empty space and unlinks the old one, and with it the person ends
up in the single original space.

Not tested, and not covered by anything in the repository: the first console sign-in adopting an
existing account (read from the code, no test); an agent token issued by the console passing
`VerifyAccessToken`; any production data, volume or timing; the Logto Management API calls above.
