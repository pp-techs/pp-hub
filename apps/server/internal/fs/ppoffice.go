package fs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"mime"
	"path/filepath"
	"strings"

	"github.com/nhatbui/pp-hub/apps/server/internal/store"
)

// A PP Office document is a file node whose bytes are only a placeholder; the
// content lives in PP Office (node_office_docs). The version's type is what
// tells it apart, so renaming it changes nothing about how it opens.
const (
	PPOfficeTextMIME  = "application/vnd.pp-office.text"
	PPOfficeSheetMIME = "application/vnd.pp-office.sheet"
	PPOfficeTextExt   = ".ppdoc"
	PPOfficeSheetExt  = ".ppsheet"
)

// Two nodes must never name one document, and nothing but PP Office writes
// its content.
var (
	ErrPPOfficeCopy    = errors.New("a PP Office document can only be copied while PP Office is on")
	ErrPPOfficeReplace = errors.New("a PP Office document cannot be replaced by an upload")
)

// PPOfficeCopier makes and discards documents in PP Office, so that a copied
// node names its own. Without one, such a node cannot be copied.
type PPOfficeCopier interface {
	Copy(ctx context.Context, docID, name, user string) (string, error)
	Delete(ctx context.Context, docID string) error
}

// SetPPOfficeCopier registers PP Office.
func (s *Service) SetPPOfficeCopier(c PPOfficeCopier) {
	s.ppOffice = c
}

// copyPPOffice gives created, a copy of a PP Office node, its own document and
// a version holding the same placeholder.
func (s *Service) copyPPOffice(ctx context.Context, op *copyOp, src, created store.Node, doc store.NodeOfficeDoc) error {
	current, err := s.q.GetVersion(ctx, src.CurrentVersionID)
	if err != nil {
		return err
	}
	author, err := s.q.GetUser(ctx, op.creator)
	if err != nil {
		return err
	}
	name := created.Name
	if ext := filepath.Ext(name); strings.EqualFold(ext, PPOfficeTextExt) || strings.EqualFold(ext, PPOfficeSheetExt) {
		name = strings.TrimSuffix(name, ext)
	}
	user := author.Name
	if user == "" {
		user = author.Email
	}
	id, err := s.ppOffice.Copy(ctx, doc.DocID, name, user)
	if err != nil {
		return fmt.Errorf("copy PP Office document: %w", err)
	}
	// Recorded before anything else can fail, so a rollback deletes it.
	op.officeDocs = append(op.officeDocs, id)
	if err := s.q.CreateOfficeDoc(ctx, store.CreateOfficeDocParams{NodeID: created.ID, DocID: id, Kind: doc.Kind}); err != nil {
		return err
	}
	return s.addCopyVersion(ctx, op, created, current.BlobHash, current.Size, current.Mime)
}

// discardPPOffice deletes the documents a failed copy made: their link rows
// rolled back with it, so nothing else would.
func (s *Service) discardPPOffice(ctx context.Context, ids []string) {
	ctx = context.WithoutCancel(ctx)
	for _, id := range ids {
		if err := s.ppOffice.Delete(ctx, id); err != nil {
			slog.WarnContext(ctx, "pp office delete failed, queued", "doc", id, "err", err)
			// The sweeper retries it.
			if err := s.q.QueueOfficeDocDeletion(ctx, id); err != nil {
				slog.WarnContext(ctx, "pp office document left behind", "doc", id, "err", err)
			}
		}
	}
}

func init() {
	_ = mime.AddExtensionType(PPOfficeTextExt, PPOfficeTextMIME) // fails only for an extension without a dot
	_ = mime.AddExtensionType(PPOfficeSheetExt, PPOfficeSheetMIME)
}

// IsPPOffice reports whether a stored version's type is a PP Office document's.
func IsPPOffice(mimeType string) bool {
	base, _, _ := strings.Cut(mimeType, ";")
	base = strings.TrimSpace(base)
	return strings.EqualFold(base, PPOfficeTextMIME) || strings.EqualFold(base, PPOfficeSheetMIME)
}
