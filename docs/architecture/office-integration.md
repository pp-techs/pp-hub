# Office Integration (WOPI + OnlyOffice)

## Supported File Types

OnlyOffice Document Server renders and edits the following formats natively via WOPI:

| Format family   | Extensions                               | MIME type (registered in `preview.init`)                                         |
| --------------- | ---------------------------------------- | -------------------------------------------------------------------------------- |
| Word processing | `.docx`, `.doc`, `.odt`, `.rtf`, `.epub` | `application/rtf`, `application/epub+zip` registered via `mime.AddExtensionType` |
| Spreadsheets    | `.xlsx`, `.xls`, `.csv`, `.ods`          | —                                                                                |
| Presentations   | `.pptx`, `.ppt`, `.odp`                  | —                                                                                |
| PDF             | `.pdf`                                   | `application/pdf` (WOPI app `pdf`)                                               |

A PDF opens in OnlyOffice's PDF editor like any office file — view, comment, fill
forms and, with edit access, edit (`/hosting/wopi/pdf/{view,edit}` in the Document
Server's discovery, verified against 10.0). Saving writes a new version through `PutFile`,
and an open PDF holds the file lock like a `.docx`. The quick preview in the drive (the
preview modal and the details panel) still shows the browser's own viewer from `/content`,
and thumbnails still come from the preview pipeline. `.epub` and `.rtf` open in the editor
and have no inline preview; see [preview-pipeline.md](preview-pipeline.md).

The backend `handleEditSession` validates the file's MIME type via `isOfficeMime` before
returning an editor URL — only the MIME types in the list above pass.

`application/octet-stream` is deliberately **not** on that list, and used to be. It is what
`fs.PutFile` stores whenever Go's MIME table does not recognise an uploaded file's extension
— `PutFile`'s fallback for anything unfamiliar — so accepting it turned the allowlist into
"any file with an unfamiliar name", which is the opposite of an allowlist. The practical
effect was that an arbitrary blob could be handed to the Document Server to parse. A file
whose MIME really is unknown now gets "file type not supported by editor" instead, which is
the truth.

## WOPI Host Endpoints

Mounted under `/wopi` on a **separate listener** (`PP_WOPI_ADDR`, default `:8081`; `Server.WopiRouter()`):

| Endpoint                                                              | Purpose                                                                                                               |
| --------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------- |
| `GET /wopi/files/{id}`                                                | `CheckFileInfo` — returns `BaseFileName, Size, OwnerId, UserId, UserCanWrite, Version, SupportsUpdate, SupportsLocks` |
| `GET /wopi/files/{id}/contents`                                       | `GetFile` — streams the blob of `current_version_id`; **rank ≥ 1** for rendering in view mode                         |
| `POST /wopi/files/{id}/contents`                                      | `PutFile` — writes new blob, appends `node_version` (which counts the blob reference); **rank 3**                     |
| `POST /wopi/files/{id}` (`X-WOPI-Override: LOCK/UNLOCK/REFRESH_LOCK`) | Lock management against `file_locks`; **rank 3**                                                                      |

The public listener (`:8080`, which also serves the SPA) has **no `/wopi` route**
(`TestWopiIsNotOnThePublicRouter`). `PP_WOPI_SERVER_URL` is `http://server:8081` in compose, and
that value is what becomes the `WOPISrc` the Document Server fetches, so the browser never calls
`/wopi/`. Port 8081 is `expose`d on the compose networks only — not `EXPOSE`d in the image, never
published, never given a domain. Serving it publicly turned the access token from a credential
that mattered only inside the network into an internet-wide bearer token — on the one route group
exempt from both the same-origin check and the rate limiter, because the Document Server sends no
`Origin` and is authorized by the signed token instead. A deployment that runs OnlyOffice outside
the compose network must publish or route **8081** (not 8080) to the Document Server, restricted
to its address, and set `PP_WOPI_SERVER_URL` to that URL (the worker uses it too). See
[deployment.md](../deployment.md#the-wopi-listener).

## WOPI Access Token

- HMAC-signed, TTL ~10h, payload: `user_id`, `node_id`, `perm` — the rank, on the scale
  `rankFromCaps` produces: 3 = edit, 2 = download, 1 = view, 0 = no access.
- Issued by the server when the web app opens an editor.
- OnlyOffice's callbacks authenticate with this token — no session cookies cross the service boundary.

## Editor URL (OnlyOffice 9.x and 10)

- Compose sets `WOPI_ENABLED=true`; OnlyOffice serves `/hosting/discovery` and the editor at `/hosting/wopi/{documentType}/{mode}` (`word|cell|slide`, mapped from the file extension; `edit` or `view`, see below).
- The browser loads the editor by **POSTing a form** into an iframe with `access_token` and `access_token_ttl` in the body — 9.x does not accept the token as a query param on this route.
- `PP_WOPI_SERVER_URL` must be reachable **from the OnlyOffice container** and, since 10.0, **named by an ipfilter rule** (`* allowed` no longer counts; without one the frame shows only "Access forbidden"). Compose writes that rule in the `onlyoffice` entrypoint: `server` in production, `wopi-proxy` in development. Development cannot point at `host.docker.internal` — OrbStack resolves it to `0.250.250.254`, which OnlyOffice 10 refuses outright for WOPI — so `wopi-proxy` (socat) forwards to the host server's WOPI listener. See [deployment.md](../deployment.md#onlyoffice-10-name-the-wopi-host).
- Saving: a clean close writes back within seconds. What a person types is held in the Document Server's **memory** until the last editor leaves, and only then does it send `PutFile` (a new version) — see [Saving and restarts](#saving-and-restarts). After an unclean disconnect the Document Server holds the session for `expire.presence` = 300 s and `documentsCron` runs every 2 minutes, so `PutFile` arrives roughly 5–10 minutes later.

## Read-Only Sessions

`POST /nodes/{id}/edit-session` takes **`CapView`**. Reading an office document
is viewing it: OnlyOffice opens in read-only mode (`/view`), and the Document
Server fetches the document so the browser can render it.

What the caller holds decides the _session_ capability:

| Caller        | Token `perm` | Editor URL | `CheckFileInfo.UserCanWrite` | `PutFile` / lock ops | `DisablePrint` / `DisableExport` |
| :------------ | :----------- | :--------- | :--------------------------- | :------------------- | :------------------------------- |
| `CapEdit`     | 3            | `/edit`    | `true`                       | allowed              | `false`                          |
| `CapDownload` | 2            | `/view`    | `false`                      | **403**              | `false`                          |
| `CapView`     | 1            | `/view`    | `false`                      | **403**              | `true`                           |

A read-only session is rank **1** (view-only) or rank **2** (view + download).
`GetFile` requires rank ≥ 1 so OnlyOffice can fetch the file bytes to render
the view. When rank is 1 (view without download), `CheckFileInfo` sets
`DisablePrint: true, DisableExport: true, DisableCopy: true` so the viewer
cannot export or save a copy from the OnlyOffice UI.

**Shared links.** An anonymous visitor on `/s/{token}` views office files
through `GET /s/{token}/edit-session?node=<id>`, which mints a rank 1 (or 2 if
the link allows download) read-only session. The token is tied to the link's
creator, so revoking the creator's access revokes the link's editor session too.

The rank is signed into the token, so the write refusal does not depend on
OnlyOffice honouring `UserCanWrite`. The response carries `can_write`, and the
editor page's subtitle says "read-only" rather than "saved by OnlyOffice" when
it is false.

A **machine token** is the exception to the rank check on `GetFile`:
`wopi.SystemSubject` is the preview worker's conversion fetch, which acts for
nobody, so there is no capability to resolve. It is minted by this deployment,
scoped to one node, read-only and five minutes long, and the signing key is
its authorization. It is refused at `CheckFileInfo`, which only a person's
session has any business calling.

**The rank in the token is a ceiling, not an authority.** It was resolved when
the editor opened, and the token lives ten hours; trusting it alone meant a
revoked grant, a departure from the space or a suspended account did not reach
an open editor until the token expired, while `/api/v1` refused the same
person on the next request. `wopiClaims` re-resolves on every WOPI call —
`share.EffectiveCapsForNode` collapsed onto the same scale by `rankFromCaps`,
with the lower of the two winning — so the table above describes the caller's
access _now_, not when they clicked Open. An edit grant withdrawn mid-session
downgrades to the second row rather than ending the session, because
`CheckFileInfo` reports the live value and OnlyOffice switches itself to
read-only. A node in the trash refuses `PutFile` outright: a version committed
into a tombstone reappears on restore as content nobody wrote there.

## Co-Editing

- Same file → same WOPI `FileId` → OnlyOffice merges concurrent edits in realtime.
- Save produces one `PutFile` with merged content; a `Version` mismatch → HTTP 409 → OnlyOffice reloads/re-merges.

## Saving and restarts

The Document Server keeps a document's live state in process memory (its
`editorDataStorage` is `editorDataMemory`; the 10.0.0.1 community image runs no
Postgres, Redis or RabbitMQ of its own). It writes to this server only when the
last editor leaves. Until then pp-hub holds the version the file was opened
with, and nothing in the version history shows that anyone has typed.

That window is how data was lost on 2026-10-22: a redeploy recreated the
`server` and `onlyoffice` containers together. The Document Server assembled
each open file into its cache on the way down, tried `PutFile` and `UNLOCK`
against a server that had already stopped (`ECONNREFUSED`), and the new
container started with no memory of those sessions. The assembled files stay
in `cache/files/data/<lock id>/output.<ext>` and are deleted after
`expire.files` (24 h); they are never retried. They can be fetched by hand from
the container, and the `changesHistory.json` beside each lists who edited when.

Two things now narrow it:

- **Periodic forcesave.** Every `PP_OFFICE_AUTOSAVE_INTERVAL` (default 5 m, at
  least 1 m, `off` disables) `office.Forcesaver` asks the Document Server's
  command service (`POST /command`, `{"c":"forcesave","key":<lock id>}`, signed
  like the conversion request) to write each open document back. The lock id
  that OnlyOffice sends with `LOCK` (`wopi_…`) is also the key of its editing
  session, so the list of keys is `file_locks` rows with that prefix
  (`ListOfficeEditorLockTokens`); collab rooms and WebDAV hold other tokens.
  The Document Server answers with an ordinary `PutFile` (`X-LOOL-WOPI-IsAutosave:
  true`), so a forcesave is a normal version, subject to the version retention
  policy. Error 1 (no such session) and 4 (no changes since the last save) are
  the usual answers and are not logged; anything else is. `autoAssembly` in the
  Document Server's own configuration looks like the same thing and is not: with
  it enabled, 10.0.0.1 sent no `PutFile` for a document that stayed open.
- **Save now.** `POST /nodes/{id}/save` (`CapEdit`) reads the file's lock and
  asks the editor behind it to write back immediately: a `wopi_…` lock is a
  forcesave command through `office.Forcesaver.Save`; a `collab:…` lock is
  `collab.Service.Flush`. The web app binds Cmd/Ctrl+S to it on an open
  markdown or office file the caller can edit. OnlyOffice's own iframe keeps
  the key while it has focus: a cross-origin page cannot see it, and the
  Document Server's own Ctrl+S only syncs its session and writes no version
  (checked against 10.0.0.1), nor does its WOPI frame accept a save message
  from the host. An office file's header therefore also carries a **Save now**
  button, the reliable way to ask for a version while typing in the frame.
  Administrators have the same action for every open file in
  `GET/POST /admin/open-files` (see [deployment.md](../deployment.md#saving-and-redeploying-while-people-are-editing)).
- **Stop order.** `server` depends on `onlyoffice` in `compose.prod.yml`, so
  `docker compose up -d` stops and recreates the Document Server first and waits
  for it (`stop_grace_period: 60s`; it takes about 30 s) while the server is
  still answering. Its shutdown save arrives (`X-LOOL-WOPI-IsExitSave: true`)
  followed by `UNLOCK`. `down` and `stop` reverse dependencies and stop the
  server first, so stop editing before using them. Dokploy runs `up -d`.

A server crash or an OOM kill of the Document Server still loses up to one
interval.

**Restoring a version is refused while an office editor holds the file** (409, the
file stays open). Dropping the session would discard edits that exist only in the
Document Server's memory, and its pending save would then fail against the cleared
lock, leaving a stale cache copy to reopen. Close the editor first, then restore.

## Conversion API

`cmd/worker` uses `POST {PP_ONLYOFFICE_INTERNAL_URL}/converter` to turn office
documents into PDF, then rasterizes the first page into a thumbnail. Request:
`{async:false, url, filetype, outputtype:"pdf", key, title}` with
`Accept: application/json` — without that header the service answers in XML.

The service **fetches the document by URL** rather than accepting an upload, so
the worker signs a 5-minute view-only WOPI token and hands over
`{PP_WOPI_SERVER_URL}/wopi/files/{id}/contents?access_token=…`. That means
`PP_SESSION_KEY` must be the same in the worker and the API server: it is the
master secret both processes derive the WOPI signing subkey from
(`config.DeriveKey(wopi.KeyPurpose)`), so the worker signs and the server
verifies with the same key without either holding the master for that purpose.
The worker refuses to register the office renderer when the key was generated
rather than supplied.

Failures come back as HTTP 200 with a negative `error` code in the body, so the
status alone is not enough to tell success from failure. `preview.convertError`
translates the codes — `-4` is the source URL being unreachable from the
OnlyOffice container, `-8` is a signature the Document Server would not accept.

## JWT

The Document Server has **no access control of its own**. It is not a service
that authenticates callers and authorizes actions; it does what it is asked.
With `JWT_ENABLED=false`, anything that can open a TCP connection to it can
ask it to convert — and since the conversion API takes a URL, that is a
request to fetch an arbitrary address from inside the network, which is
exactly what `ALLOW_PRIVATE_IP_ADDRESS=true` then permits.

So both compose stacks set `JWT_ENABLED=true` with a shared
`PP_ONLYOFFICE_JWT_SECRET`, and everything that calls the Document Server signs
its request — the worker's conversions, and the server's forcesave commands:
`office.SignJWT` puts an HS256 token over the request body in its
`token` field and the same request, wrapped in `payload`, in an
`Authorization: Bearer` header — the documentation is inconsistent about which
endpoints honour which, and sending both costs nothing. Unsigned or
wrongly-signed requests come back `-8` without the fetch being attempted.

The signing helper is hand-rolled rather than a dependency, and that is only
defensible because it **signs and never verifies**: algorithm confusion and
`alg: none` are verification bugs. Anything here that ever needs to _check_ a
JWT should take the dependency instead.

**JWT does not apply to WOPI.** The editor launch, `CheckFileInfo`, `GetFile`,
`PutFile` and the lock operations are authorized by the WOPI access token
described above, not by a JWT, and turning `JWT_ENABLED` on leaves all of them
working — verified against 10.0.0.1. The historical claim that enabling JWT
"breaks the WOPI integration" was only ever true of the unsigned conversion
call.

What is deliberately **not** built is WOPI proof-key verification, the
WOPI-native way for a host to confirm a request really came from its Document
Server. The access token already binds one node, one subject and one rank, and
that rank is re-resolved against live access on every call, so a replayed
token — the browser holds one too, in the launch form — yields nothing its
holder cannot already get through `/api/v1`.

See [preview-pipeline.md](preview-pipeline.md).

## Resource Note

OnlyOffice Document Server needs roughly 2–4 GB RAM. It is the heaviest service in the compose stack; acceptable for the self-host target, documented for operators.

## Structured MCP editing

MCP does not automate the browser editor or send arbitrary replacement
binaries. `read_office_file` reads a DOCX/XLSX/PPTX tree; `get_office_schema`
describes the allowlisted operations; `edit_office_file` applies typed
`set`/`add`/`remove` operations to a private copy and commits one new version
only after the whole request and OOXML validation succeed. Common text,
paragraph/run formatting, tables, spreadsheet values/formulas and slide/shape
edits are supported within that schema, not every Office feature.

The API checks view/edit capabilities and editor locks. It does not attempt to
merge an agent edit with an unsaved OnlyOffice session: active locks refuse
both structured reads and writes. A write holds its own unique lock and
re-checks permissions, live ancestry and the supplied ETag at commit.
Failures leave the stored version untouched.

Processing belongs to `cmd/office-agent`, not the API or preview worker.
The API reaches it only through a private Unix socket. The production
container has no network, database credentials or content-store mount and
uses a read-only root plus bounded scratch space. OfficeCLI is pinned to
1.0.159 with checked binary hashes. Limits are 8 MiB per file, 100 operations,
1 MiB operation JSON, read depth 8, 10,000 cells per spreadsheet read and
45 seconds per processing request. Returned JSON and scratch output are bounded.

Legacy `.doc/.xls/.ppt`, macro-enabled, encrypted, embedded-active and unsafe
external-resource packages are refused. Invalid OOXML that OfficeCLI cannot
validate is not silently repaired. Ordinary hyperlinks are retained; arbitrary
XML, local paths, imported media, plugins and external fetches are not exposed.
Literal spreadsheet replacement is stored as string content rather than
interpreted as a formula. Explicit formula edits use the restricted schema.

Embedded blank templates retain their upstream attribution. The English and
Vietnamese Word templates have corrected schema element ordering, and the
English workbook omits an invalid zero DPI attribute, so newly created files
can pass the same edit validation as uploaded documents.

See [agent access](agent-access.md#structured-office-editing) for tool contracts
and [deployment](../deployment.md#agent-access-mcp) for socket configuration.
