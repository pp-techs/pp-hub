package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/nhatbui/pp-hub/apps/server/internal/activity"
	"github.com/nhatbui/pp-hub/apps/server/internal/audit"
	"github.com/nhatbui/pp-hub/apps/server/internal/comments"
	"github.com/nhatbui/pp-hub/apps/server/internal/fs"
	"github.com/nhatbui/pp-hub/apps/server/internal/notifications"
	"github.com/nhatbui/pp-hub/apps/server/internal/ppoffice"
	"github.com/nhatbui/pp-hub/apps/server/internal/share"
	"github.com/nhatbui/pp-hub/apps/server/internal/store"
)

// The bytes of a PP Office node. Whatever reads files without knowing about PP
// Office (a folder zip, WebDAV, a share link) gets this.
const ppOfficePlaceholder = "This is a PP Office document. Its content is stored in PP Office; open or download it in pp-hub.\n"

func (s *Server) handlePPOfficeConfig(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]bool{"enabled": s.ppOffice != nil})
}

func (s *Server) handleCreatePPOfficeDocument(w http.ResponseWriter, r *http.Request) {
	if s.ppOffice == nil {
		writeProblem(w, http.StatusNotFound, "Not Found", "PP Office is not configured")
		return
	}
	u := caller(r)
	spaceID, err := uuidParam(r, "spaceID")
	if err != nil {
		writeProblem(w, http.StatusBadRequest, "Bad Request", "invalid space id")
		return
	}
	var body struct {
		Kind     ppoffice.Kind `json:"kind"`
		Name     string        `json:"name"`
		ParentID string        `json:"parent_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeProblem(w, http.StatusBadRequest, "Bad Request", "invalid body")
		return
	}
	var ext string
	switch body.Kind {
	case ppoffice.KindText:
		ext = fs.PPOfficeTextExt
	case ppoffice.KindSheet:
		ext = fs.PPOfficeSheetExt
	default:
		writeProblem(w, http.StatusBadRequest, "Bad Request", "kind must be text|sheet")
		return
	}
	name := strings.TrimSpace(body.Name)
	if strings.EqualFold(path.Ext(name), ext) {
		name = strings.TrimSpace(name[:len(name)-len(ext)])
	}
	if name == "" || strings.ContainsAny(name, `/\`) {
		writeProblem(w, http.StatusBadRequest, "Bad Request", `a name without / or \ is required`)
		return
	}
	var parentID pgtype.UUID
	if body.ParentID != "" {
		if err := parentID.Scan(body.ParentID); err != nil {
			writeProblem(w, http.StatusBadRequest, "Bad Request", "invalid parent_id")
			return
		}
	}
	// Before anything is created on either side.
	if !s.requireParentWrite(w, r, spaceID, parentID, u, fs.NewChild(store.NodeKindFile, name+ext)) {
		return
	}

	docID, err := s.ppOffice.Create(r.Context(), body.Kind, name, displayName(*u))
	if err != nil {
		slog.ErrorContext(r.Context(), "pp office create failed", "err", err)
		writeProblem(w, http.StatusBadGateway, "Bad Gateway", "PP Office did not create the document")
		return
	}
	node, ver, ok := s.linkPPOfficeNode(w, r, spaceID, parentID, name+ext, docID, body.Kind)
	if !ok {
		return
	}
	s.activity.Node(r.Context(), u.ID, node, activity.KindCreated, map[string]any{"template": "ppoffice_" + string(body.Kind)})
	writeJSON(w, http.StatusCreated, nodeToDTO(node, &ver).withCaps(share.CapsOwner))
}

// linkPPOfficeNode makes the node that names the document docID, which
// already exists in PP Office; a failure deletes it again and answers.
func (s *Server) linkPPOfficeNode(w http.ResponseWriter, r *http.Request, spaceID, parentID pgtype.UUID,
	name, docID string, kind ppoffice.Kind) (store.Node, store.NodeVersion, bool) {
	u := caller(r)
	// A request that goes away must not leave a document no node names.
	cleanup := context.WithoutCancel(r.Context())
	discard := func() {
		if err := s.ppOffice.Delete(cleanup, docID); err != nil {
			slog.WarnContext(cleanup, "pp office document left behind", "doc", docID, "err", err)
		}
	}
	node, ver, err := s.fs.PutFile(r.Context(), spaceID, parentID, pgtype.UUID{}, name,
		strings.NewReader(ppOfficePlaceholder), u.ID)
	if err != nil {
		discard()
		s.nodeError(w, r, err)
		return node, ver, false
	}
	if err := s.store.CreateOfficeDoc(r.Context(), store.CreateOfficeDocParams{
		NodeID: node.ID, DocID: docID, Kind: string(kind),
	}); err != nil {
		discard()
		if derr := s.fs.Delete(cleanup, node.ID, u.ID); derr == nil {
			if _, derr = s.fs.Purge(cleanup, node.ID); derr != nil {
				slog.WarnContext(cleanup, "unlinked pp office node left in trash", "node", node.ID, "err", derr)
			}
		}
		Error(w, r, err)
		return node, ver, false
	}
	return node, ver, true
}

// handlePPOfficeMentions: POST /nodes/{nodeID}/ppoffice-mentions. PP Office
// holds the comments, so the page framing the editor reports who one named.
// It takes what commenting takes (download); only people who can open the
// document are told, and never the author.
func (s *Server) handlePPOfficeMentions(w http.ResponseWriter, r *http.Request) {
	u, node, _ := s.requireNodeCaps(w, r, share.CapDownload)
	if u == nil {
		return
	}
	if _, err := s.store.GetOfficeDoc(r.Context(), node.ID); errors.Is(err, pgx.ErrNoRows) || s.ppOffice == nil {
		writeProblem(w, http.StatusNotFound, "Not Found", "not a PP Office document")
		return
	} else if err != nil {
		Error(w, r, err)
		return
	}
	if !limitBody(w, r, maxCommentRequestBytes) {
		return
	}
	var body struct {
		Mentions []string `json:"mentions"`
		Excerpt  string   `json:"excerpt"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Mentions) > comments.MaxMentions {
		writeProblem(w, http.StatusBadRequest, "Bad Request", "invalid body")
		return
	}
	var named []pgtype.UUID
	for _, raw := range body.Mentions {
		var id pgtype.UUID
		if err := id.Scan(raw); err != nil {
			writeProblem(w, http.StatusBadRequest, "Bad Request", "invalid user id")
			return
		}
		if id != u.ID {
			named = append(named, id)
		}
	}
	readers, err := s.notifications.Readers(r.Context(), node, named)
	if err != nil {
		Error(w, r, err)
		return
	}
	notes := make([]notifications.New, len(readers))
	for i, id := range readers {
		notes[i] = notifications.New{UserID: id, Kind: notifications.KindMention, Excerpt: notifications.Excerpt(body.Excerpt)}
	}
	var ids []pgtype.UUID
	if err := s.store.InTx(r.Context(), func(q *store.Queries) error {
		ids, err = s.notifications.Write(r.Context(), q, u.ID, node.ID, notes)
		return err
	}); err != nil {
		Error(w, r, err)
		return
	}
	s.notifications.Deliver(r.Context(), ids)
	w.WriteHeader(http.StatusNoContent)
}

// maxPPOfficeImport bounds a conversion's source, which is held in memory;
// PP Office itself takes up to 64 MiB.
const maxPPOfficeImport = 50 << 20

// handleConvertToPPOffice: POST /nodes/{nodeID}/ppoffice-copy. A new PP Office
// document beside a .docx or .xlsx, made from its current version; the file
// itself is left as it is, and the two do not stay in step. It takes download
// on the source, since the copy hands its content over, and write where the
// copy lands.
func (s *Server) handleConvertToPPOffice(w http.ResponseWriter, r *http.Request) {
	u, node, _ := s.requireNodeCaps(w, r, share.CapDownload)
	if u == nil {
		return
	}
	if s.ppOffice == nil {
		writeProblem(w, http.StatusNotFound, "Not Found", "PP Office is not configured")
		return
	}
	ext := strings.ToLower(path.Ext(node.Name))
	if node.Kind != store.NodeKindFile || (ext != ".docx" && ext != ".xlsx") {
		writeProblem(w, http.StatusBadRequest, "Bad Request", "only a .docx or .xlsx file can be converted")
		return
	}
	stem := node.Name[:len(node.Name)-len(ext)]
	if stem == "" {
		stem = "Untitled"
	}
	newExt := fs.PPOfficeTextExt
	if ext == ".xlsx" {
		newExt = fs.PPOfficeSheetExt
	}
	if !s.requireParentWrite(w, r, node.SpaceID, node.ParentID, u, fs.NewChild(store.NodeKindFile, stem+newExt)) {
		return
	}
	_, ver, rc, err := s.fs.OpenFile(r.Context(), node.ID)
	if err != nil {
		s.nodeError(w, r, err)
		return
	}
	defer rc.Close()
	if fs.IsPPOffice(ver.Mime) {
		writeProblem(w, http.StatusBadRequest, "Bad Request", "this is already a PP Office document")
		return
	}
	data, err := io.ReadAll(io.LimitReader(rc, maxPPOfficeImport+1))
	if err != nil {
		Error(w, r, err)
		return
	}
	if len(data) > maxPPOfficeImport {
		writeProblem(w, http.StatusRequestEntityTooLarge, "Too Large", "files over 50 MB cannot be converted")
		return
	}
	s.audit.RecordRead(r, audit.Read{Kind: audit.KindFileDownloaded, User: u, Node: node})
	doc, err := s.ppOffice.Import(r.Context(), stem+ext, displayName(*u), data)
	if errors.Is(err, ppoffice.ErrUnreadable) {
		writeProblem(w, http.StatusUnprocessableEntity, "Unprocessable Entity", err.Error())
		return
	}
	if err != nil {
		slog.ErrorContext(r.Context(), "pp office import failed", "err", err)
		writeProblem(w, http.StatusBadGateway, "Bad Gateway", "PP Office did not convert the file")
		return
	}
	// The kind is PP Office's answer; the node's name follows it.
	newExt = fs.PPOfficeTextExt
	if doc.Kind == ppoffice.KindSheet {
		newExt = fs.PPOfficeSheetExt
	}
	made, madeVer, ok := s.linkPPOfficeNode(w, r, node.SpaceID, node.ParentID, stem+newExt, doc.ID, doc.Kind)
	if !ok {
		return
	}
	s.activity.Node(r.Context(), u.ID, made, activity.KindCreated, map[string]any{"copied_from": node.Name})
	// Owner of what they made, as with any new file.
	writeJSON(w, http.StatusCreated, map[string]any{
		"node": nodeToDTO(made, &madeVer).withCaps(share.CapsOwner), "report": doc.Report,
	})
}

// ppOfficeMode is the token mode the caller's capabilities amount to.
// Commenting takes download here as it does on pp-hub's own comments.
func ppOfficeMode(c share.Caps) ppoffice.Mode {
	switch {
	case c.Edit:
		return ppoffice.ModeWrite
	case c.Download:
		return ppoffice.ModeComment
	}
	return ppoffice.ModeRead
}

// handlePPOfficeSession: POST /nodes/{nodeID}/ppoffice-session. The request
// carries nothing: document, mode and download all come from the server. An
// open editor calls it again to renew its token, so losing access ends the
// session within one token lifetime.
func (s *Server) handlePPOfficeSession(w http.ResponseWriter, r *http.Request) {
	u, node, caps := s.requireNodeCaps(w, r, share.CapView)
	if u == nil {
		return
	}
	if s.ppOffice == nil {
		writeProblem(w, http.StatusNotFound, "Not Found", "PP Office is not configured")
		return
	}
	doc, err := s.store.GetOfficeDoc(r.Context(), node.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		writeProblem(w, http.StatusNotFound, "Not Found", "not a PP Office document")
		return
	}
	if err != nil {
		Error(w, r, err)
		return
	}
	grant := ppoffice.Grant{Mode: ppOfficeMode(caps), Download: caps.Download}
	session, err := s.ppOffice.Session(doc.DocID, uuidString(u.ID), displayName(*u), grant, time.Now())
	if err != nil {
		Error(w, r, err)
		return
	}
	s.ppSessions.record(ppSessionKey{user: u.ID, node: node.ID, grant: grant},
		ppIssued{doc: doc.DocID, expires: session.Expires})
	s.audit.RecordRead(r, audit.Read{Kind: audit.KindFileViewed, User: u, Node: node})
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"url": session.URL, "token": session.Token, "mode": grant.Mode,
		"expires_at": session.Expires.UTC().Format(time.RFC3339),
	})
}

// servePPOfficeExport answers a download of a PP Office node with the export,
// and reports whether node is one. The caller has checked download.
func (s *Server) servePPOfficeExport(w http.ResponseWriter, r *http.Request, u *store.User, node store.Node) bool {
	doc, err := s.store.GetOfficeDoc(r.Context(), node.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false
	}
	if err != nil {
		Error(w, r, err)
		return true
	}
	if s.ppOffice == nil {
		writeProblem(w, http.StatusServiceUnavailable, "Service Unavailable", "PP Office is not configured")
		return true
	}
	kind := ppoffice.Kind(doc.Kind)
	body, contentType, err := s.ppOffice.Export(r.Context(), doc.DocID, kind)
	if err != nil {
		slog.ErrorContext(r.Context(), "pp office export failed", "err", err)
		writeProblem(w, http.StatusBadGateway, "Bad Gateway", "PP Office did not export the document")
		return true
	}
	defer body.Close()
	s.audit.RecordRead(r, audit.Read{Kind: audit.KindFileDownloaded, User: u, Node: node})

	name := node.Name
	if ext := path.Ext(name); strings.EqualFold(ext, fs.PPOfficeTextExt) || strings.EqualFold(ext, fs.PPOfficeSheetExt) {
		name = strings.TrimSuffix(name, ext)
	}
	if !strings.EqualFold(path.Ext(name), kind.ExportExt()) {
		name += kind.ExportExt()
	}
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = io.Copy(w, body)
	return true
}
