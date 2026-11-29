---
"@pp-hub/release": major
---

pp-hub no longer depends on Logto, or on any one identity provider. Membership comes from claims in the ID token, so any OIDC provider that can send them works. **Upgrading needs operator action.**

**What changes for you**

- `PP_LOGTO_ENDPOINT`, `PP_LOGTO_M2M_CLIENT_ID`, `PP_LOGTO_M2M_CLIENT_SECRET`, `PP_LOGTO_API_RESOURCE`, `PP_LOGTO_ORG_ROLE_ADMIN` and `PP_LOGTO_WEBHOOK_KEY` are gone and are ignored if still set. The server starts without any of them: that is claim-only mode, and a change at the provider reaches pp-hub at that person's next sign-in.
- Where the claims live is configurable: `PP_OIDC_ORG_SCOPES`, `PP_OIDC_ORGS_CLAIM`, `PP_OIDC_ROLES_CLAIM`, `PP_OIDC_ADMIN_ROLE`, `PP_OIDC_ORG_NAMES_CLAIM`. The defaults are the Logto names, so a Logto install keeps working with no new variables.
- `PP_IDP_ENDPOINT`, `PP_IDP_M2M_CLIENT_ID`, `PP_IDP_M2M_CLIENT_SECRET` and `PP_IDP_API_RESOURCE` are an optional directory connection to pp-cloud-console's read-only API (not Logto's Management API). Set all or none: a half-set connection refuses to start.
- The Logto webhook endpoint (`/hooks/logto`) is removed. Remove the webhook from Logto.

**What pp-hub no longer does**

- It never writes to the identity provider. Organizations, members and roles are managed there; pp-hub only reads them.
- Creating a space, adding or removing members, making someone a space admin, and linking a space to an organization are no longer done inside pp-hub. Do them at the identity provider; they take effect at the person's next sign-in.
- If an organization is deleted at the provider and nothing can be asked about it (claim-only), each member's next sign-in treats it as having left: access is revoked and a handover is queued for an admin. With a directory the space is unlinked and kept.

Back up the database first. No schema migration is involved. To go back, redeploy the previous image and restore the `PP_LOGTO_*` variables. See `docs/architecture/organization-provisioning.md` and `docs/migration-logto-to-console.md`.
