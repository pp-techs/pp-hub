---
"@pp-hub/release": patch
---

With a directory connection (`PP_IDP_*`), a person whose account was suspended and then reactivated at the identity provider can sign in to pp-hub again. Before, pp-hub kept refusing them with "suspended" until an admin cleared it by hand, because the only code that lifted the mark needed a signed-in session. Claim-only installs are unaffected: they never mark accounts suspended.
