# PP Office (proof of concept)

PP Office is a separate, self-hosted Docs and Sheets editor. pp-hub can create
its documents in a drive and frame its editor. OnlyOffice is unchanged. This is
experimental: a trial beside OnlyOffice, not a replacement for it.

## Configuration

`PP_PPOFFICE_URL`, `PP_PPOFFICE_SECRET`, `PP_PPOFFICE_API_KEY`: all three, or
none (feature off). A partial set stops the server at startup. The URL is a bare
origin that both the browser and the server reach. It is added to CSP
`frame-src`. Do not proxy PP Office under a path of pp-hub: it uses absolute
`/api` and `/d/` paths. A proxy in front of it must keep the `Host` header, or
it answers 403.

`compose.prod.yml` passes the three variables to `server`. PP Office itself is
not part of that stack: deploy it separately (its own `deploy/compose.yml`)
behind TLS on its own domain, with `PP_OFFICE_SECRET` and `PP_OFFICE_API_KEY`
equal to pp-hub's, `PP_OFFICE_EMBED_ORIGINS` set to `PP_EXTERNAL_URL`, and its
data backed up on its own — pp-hub's backup holds only the placeholders.

## Model

A document is an ordinary file node (`.ppdoc`, `.ppsheet`; MIME
`application/vnd.pp-office.text|sheet`) whose bytes are one line of placeholder
text. `node_office_docs` links the node to PP Office's document id. The web app
recognizes it by MIME, never by name.

| Route                                         | Does                                                              |
| --------------------------------------------- | ----------------------------------------------------------------- |
| `GET /api/v1/ppoffice`                        | `{enabled}`                                                       |
| `POST /api/v1/spaces/{id}/ppoffice-documents` | `{kind: text\|sheet, name, parent_id}`; needs write on the parent |
| `POST /api/v1/nodes/{id}/ppoffice-session`    | `{url, token, mode, expires_at}`; needs view                      |
| `GET /api/v1/nodes/{id}/download`             | the export (`.docx` / `.xlsx`); needs download                    |

None of these is mounted for agents, and guests may call only download.

The session token (HS256, 5 minutes) names exactly one document and never
carries `admin`. `mode` comes from the caller's capabilities: edit → `write`,
download → `comment`, view → `read`; `download` is the caller's download
capability. The secret and API key stay on the server.

## Embedding and renewal

A PP Office document opens in a browser tab of its own at `/office/{nodeId}`,
outside the drive shell, since the editor brings its own title, menus, people
and comments. Sharing and renaming stay in the drive's menus. The drive's file
routes redirect there.

The frame's address is `{url}?embed=<pp-hub origin>&lang=<en|vi>&theme=<light|dark>`,
with no token. A change of language loads the frame again; a change of theme is
posted as `pp-office:theme`. The editor
posts `pp-office:ready` (again after each reload); pp-hub checks its origin and
source window and answers `pp-office:token`. Every minute, and on focus or
reconnect when stale, the web app asks for a new session, which re-checks
permissions, and posts the new token. A 401, 403 or 404 closes the frame; a
changed `mode` reloads it. Set `PP_OFFICE_EMBED_ORIGINS` on PP Office to
pp-hub's origin in production.

## Deletion and copying

Trash and restore do not touch PP Office. Any permanent delete of the link row
(purge, empty trash, retention, a deleted space) queues the id in
`office_doc_deletions` by trigger; the server deletes it in PP Office within a
minute and retries failures. While the feature is off the queue only grows.

Copying the node, or a folder containing one, asks PP Office for a new document
(content and images, no history), so two nodes never name one document. A copy
that fails deletes the documents it made. With the feature off, copying is
refused (409). Replacing the bytes (upload, WebDAV, agent) is refused.

## Sharing and mentions

Once the editor is ready, pp-hub posts `pp-office:host` with `share` (whether
the caller may share) and `people` (id and name, from `GET /nodes/{id}/people`).
`pp-office:share` opens the share dialog. `pp-office:mention` is sent on to
`POST /nodes/{id}/ppoffice-mentions`, which takes download access, tells only
people who can open the document, never the author, and at most 50 at once.
Mentions are in comments only. This needs PP Office 0.2.1 or later.

## Limits

- Without `admin`, the editor hides its new, import, copy and list menus.
- A reader without download cannot export, but can still copy text or print.
- The server remembers the tokens it signed that still work, rechecks them
  every 10 seconds and calls `POST /api/revoke` when access changed (share,
  membership, group, move, suspension). That memory is per process: after a
  restart, or if PP Office cannot be reached, the 5-minute lifetime is the
  limit. A downgraded editor reloads at its next renewal, within a minute.
- The editor takes pp-hub's colours, radius, font and light or dark; the sheet
  grid and the paper stay white.
- The editor's own API and socket requests still carry `?token=`; filter the
  logs of any proxy in front of PP Office.
- A rename in the editor (`pp-office:renamed`) renames the file while it is
  open in pp-hub, for someone who may edit it; one made while nobody has it open
  is missed. Renaming in pp-hub does not rename the document in PP Office.
- Share links, folder zips, WebDAV, publishing and agent file reads see only the
  placeholder. There is no preview or content search, and the drive's version
  list holds one placeholder version.
- The node's size and the quota count only the placeholder.
