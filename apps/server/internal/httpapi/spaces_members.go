package httpapi

import (
	"net/http"

	"github.com/nhatbui/pp-hub/apps/server/internal/store"
)

type spaceMemberDTO struct {
	UserID      string `json:"user_id"`
	Email       string `json:"email"`
	Name        string `json:"name"`
	DisplayName string `json:"display_name"`
	AvatarURL   string `json:"avatar_url"`
	IsAdmin     bool   `json:"is_admin"`
	CreatedAt   string `json:"created_at"`
	FilesOwned  int64  `json:"files_owned"`
	LastSeen    string `json:"last_seen,omitempty"`
}

func memberToDTO(r store.ListSpaceMembersDetailedRow) spaceMemberDTO {
	dto := spaceMemberDTO{
		UserID:      uuidString(r.UserID),
		Email:       r.Email,
		Name:        r.UserName,
		DisplayName: r.DisplayName,
		AvatarURL:   r.AvatarUrl,
		IsAdmin:     r.IsAdmin,
		CreatedAt:   r.CreatedAt.Time.Format(timeLayout),
		FilesOwned:  r.FilesOwned,
	}
	if r.LastSeen.Valid {
		dto.LastSeen = r.LastSeen.Time.Format(timeLayout)
	}
	return dto
}

// handleListMembers lists a space's members. For a space mirroring an
// organization, that is only the people who have actually signed in here:
// pp-hub does not pre-provision the console's whole roster, so somebody
// invited there but who has never opened pp-hub does not appear until they
// do (see docs/architecture/organization-provisioning.md).
//
// Adding, removing and promoting a member of an organization-mirroring
// space is the console's job now, not an action this server offers — the
// same way Gmail has no "add a coworker" button; that is done in the
// Workspace admin console. A space that mirrors no organization has no
// member list to manage either way: it is personal.
func (s *Server) handleListMembers(w http.ResponseWriter, r *http.Request) {
	u := caller(r)
	spaceID, err := uuidParam(r, "spaceID")
	if err != nil {
		writeProblem(w, http.StatusBadRequest, "Error", "invalid space id")
		return
	}
	if err := s.spaces.RequireMember(r.Context(), spaceID, u.ID); err != nil {
		s.spaceError(w, r, err)
		return
	}
	members, err := s.spaces.Members(r.Context(), spaceID)
	if err != nil {
		writeProblem(w, http.StatusInternalServerError, "Error", "list failed")
		return
	}
	out := make([]spaceMemberDTO, 0, len(members))
	for _, m := range members {
		out = append(out, memberToDTO(m))
	}
	writeJSON(w, http.StatusOK, out)
}
