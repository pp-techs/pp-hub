# Organization provisioning — design

> **Status: implemented.** Supersedes `logto-org-sync.md`. The identity
> provider — Logto, or pp-cloud-console — is the source of truth for
> organizations, their members and roles, names, and account suspension.
> pp-hub reads that and mirrors it onto spaces. It never writes organizations,
> members or roles back. Who may do what inside a space is in
> [permissions.md](permissions.md).

## Ownership boundary

| The identity provider owns                            | pp-hub owns                                           |
| ----------------------------------------------------- | ----------------------------------------------------- |
| Which organizations exist, and their names            | Spaces, files, groups, grants, shares, public links   |
| Who belongs to each organization, and their role      | A space's own members, admins and departure handovers |
| Whether an account may sign in (suspension, deletion) | Local session revocation when suspension is observed  |
| Creating, renaming, deleting organizations            | Deleting a space (the organization is left upstream)  |

Consequences:

- Adding, removing or promoting a member of an organization's space is done in
  the console. pp-hub has no endpoint for it.
- A space mirroring an organization cannot be renamed in pp-hub; the name is
  the organization's.
- Creating a company is not a pp-hub action. A space appears when the first
  member of an organization signs in.

## When pp-hub reads the console

There is no background sync: no webhook, no sweep, no job queue. The console is
asked only where pp-hub is already asking something of it.

1. **Sign-in.** The ID token's `organizations` and `organization_roles` claims
   are reconciled into the signing-in person's own membership (`ReconcileUser`).
   The sign-in application must be granted `urn:logto:scope:organizations` and
   `urn:logto:scope:organization_roles`. If the `organizations` claim is absent,
   membership is left as it is and a warning is logged.
2. **Listing spaces.** `RefreshUser` asks `GET /api/v1/users/{id}` for the
   person's organizations and reconciles them. It is throttled to one call per
   account per 15 seconds, so an organization joined after sign-in appears the
   next time the person lists their spaces.
3. **Mirror creation and unlinking.** Creating a mirror space reads the
   organization's name (`GET /api/v1/organizations/{id}`). A 404 on a linked
   space's organization unlinks it (see below).

## Reconciling one person

`ReconcileUser(user, claims)` converges one person and touches no one else's rows.

- **Joining.** For each organization in the claims, the mirror space is found or
  created, and the person is added as a member. If the organization's `admin`
  role appears in `organization_roles` (case-insensitive, and only for an
  organization the `organizations` claim also lists), they are an admin of
  that space. Rejoining clears any pending departure for them.
- **Leaving.** For each linked space the person is still in but whose
  organization is absent from the claims, the console is checked first. If the
  organization is gone (404), the space is unlinked and kept. Otherwise the
  person's membership is revoked now, including their group memberships, and a
  departure is queued for a space admin to complete.
- **Creating a mirror space.** The signing-in person becomes its owner, because
  `spaces.owner_id` is required. Ownership carries no authority of its own: admin
  rights come from the claims like everyone else's. Other members get their own
  rows when they sign in, not at creation.
- **Detached organizations.** A space deleted in pp-hub detaches its
  organization (`detached_orgs`). Later sign-ins of members who still carry that
  organization in their token do not recreate the space.

## Members of a mirror space

- The member list shows only people who have signed in to pp-hub. Nobody is
  pre-provisioned from the console roster, so an invitee appears after their
  first sign-in.
- Member add, remove and admin changes are not available in pp-hub for
  organization spaces. The routes were removed.
- Groups, folder grants, shares and file operations behave as they do for any
  space.

## Departures

- Access ends at the moment the departure is observed. Group memberships end
  with it, so grants carried by those groups stop working for the person.
- The handover — reassigning or archiving what the departed person owned — is
  not automatic. An admin completes it with
  `POST /api/v1/spaces/{spaceID}/departures/{userID}/complete`.
- The only departure source today is `signin`: the person's sign-in claims no
  longer list the organization. The `source` column is kept for future values.

## Deletion does not travel

- **Space deleted in pp-hub:** the organization stays in the console and is
  detached here, so the next sign-in does not recreate an empty space.
- **Organization deleted in the console:** the next check that finds it gone
  unlinks the space. The space keeps its members and content and stops mirroring.
  It is not emptied.

## Accounts and suspension

- Suspension is decided in the console. A suspended account cannot sign in there,
  and pp-hub refuses a sign-in for an account whose local `suspended_at` is set.
- **Suspension during an open session:** pp-hub sees it at the person's next
  sign-in or space listing, and ends their sessions then. Other requests do not
  ask the console, so a session that makes no listing keeps working until the
  person next lists their spaces or the session expires.

## Failure behaviour

| Failure                                             | Result                                                 |
| --------------------------------------------------- | ------------------------------------------------------ |
| Directory unreachable at sign-in                    | Not asked at sign-in; the token alone decides.         |
| Directory unreachable during a listing refresh      | Logged. The list is served from what is already known. |
| Organization returns 404 while checking a departure | Space unlinked and kept; no departure.                 |
| Other directory error while checking a departure    | Logged; departure deferred to the next check.          |
| ID token carries no organizations claim             | Membership left unchanged; warning logged.             |

## Claim-only mode

pp-hub needs no management credentials. With no `PP_IDP_*` set it learns
membership from the organization claims in the ID token at sign-in and from
nothing else, so any OIDC provider that can emit them works: Logto, Keycloak,
Entra, Okta, or pp-cloud-console. A directory connection is an optional
addition, not a requirement.

|                                      | Claim-only                                                                                                           | With a directory                                  |
| ------------------------------------ | -------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------- |
| Membership and role                  | At that person's next sign-in                                                                                        | Also when they list their spaces (throttled)      |
| Suspension                           | A suspended account cannot sign in at the provider; an open session lives until it ends                              | Ends the session at the next throttled listing    |
| New space name                       | `PP_OIDC_ORG_NAMES_CLAIM`, else the organization id; an admin renames it                                             | The directory's name, then the claim, then the id |
| Organization deleted at the provider | Members' next sign-in no longer lists it, so each is treated as having left: access is revoked and a handover queued | The space is unlinked and kept, with its members  |

The last row is the real cost of claim-only: without something to ask,
"deleted" and "everyone left" look the same.

## Configuration

Where the claims live (any provider):

| Variable                  | Default                                                            | Meaning                                                                                           |
| ------------------------- | ------------------------------------------------------------------ | ------------------------------------------------------------------------------------------------- |
| `PP_OIDC_ORG_SCOPES`      | `urn:logto:scope:organizations urn:logto:scope:organization_roles` | Scopes requested at sign-in. Empty for a provider that needs none or refuses unknown scopes       |
| `PP_OIDC_ORGS_CLAIM`      | `organizations`                                                    | Claim with the organization ids, an array of strings (a lone string also counts), e.g. `groups`   |
| `PP_OIDC_ROLES_CLAIM`     | `organization_roles`                                               | Claim with `<organizationId>:<role>` entries, split at the last colon. Absent: nobody administers |
| `PP_OIDC_ADMIN_ROLE`      | `admin`                                                            | Role name, matched case-insensitively, that administers the space                                 |
| `PP_OIDC_ORG_NAMES_CLAIM` | `organization_names`                                               | Optional object of organization id to display name                                                |

The directory, optional, all-or-nothing (a half-set connection is a startup error):

| Variable                   | Meaning                                                                                                     |
| -------------------------- | ----------------------------------------------------------------------------------------------------------- |
| `PP_IDP_ENDPOINT`          | Base URL of the directory: pp-cloud-console's `PUBLIC_URL`                                                  |
| `PP_IDP_M2M_CLIENT_ID`     | Machine-to-machine credentials: a `machine` application with `organizations:read`, `users:read`             |
| `PP_IDP_M2M_CLIENT_SECRET` |                                                                                                             |
| `PP_IDP_API_RESOURCE`      | Audience of the M2M token; defaults to `<PP_IDP_ENDPOINT>/api/`, which must equal what the directory serves |

The directory speaks pp-cloud-console's read-only API (`/api/v1/users/{id}`,
`/api/v1/organizations/{id}`), not Logto's Management API. The code sits behind
`orgsync.Directory`, so another provider is another implementation of three
methods, not a change to the sync.

## Decisions

- **Suspension during an open session** is checked at each throttled listing
  refresh (`CheckSuspension` from `RefreshUser`), not left to expire. Cost: one
  extra console call per throttled refresh.
