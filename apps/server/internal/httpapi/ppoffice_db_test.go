package httpapi

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/nhatbui/pp-hub/apps/server/internal/blob"
	"github.com/nhatbui/pp-hub/apps/server/internal/comments"
	"github.com/nhatbui/pp-hub/apps/server/internal/fs"
	"github.com/nhatbui/pp-hub/apps/server/internal/notifications"
	"github.com/nhatbui/pp-hub/apps/server/internal/ppoffice"
	"github.com/nhatbui/pp-hub/apps/server/internal/store"
)

const ppTestSecret, ppTestKey = "test-secret", "test-key"

// fakePPOffice records the calls the server makes.
type fakePPOffice struct {
	mu    sync.Mutex
	calls []string
	next  int
	// copiesLeft, when set, is how many more copies succeed.
	copiesLeft *int
}

func (f *fakePPOffice) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer "+ppTestKey {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	f.calls = append(f.calls, r.Method+" "+r.URL.Path)
	switch {
	case r.URL.Path == "/api/docs/import":
		f.next++
		kind := "text"
		if strings.HasSuffix(r.URL.Query().Get("name"), ".xlsx") {
			kind = "sheet"
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"id": fmt.Sprintf("imp-%d-%d", time.Now().UnixNano(), f.next), "kind": kind,
			"report": map[string]int{"text box": 2},
		})
	case strings.HasSuffix(r.URL.Path, "/copy"):
		if f.copiesLeft != nil {
			if *f.copiesLeft == 0 {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			*f.copiesLeft--
		}
		f.next++
		writeJSON(w, http.StatusOK, map[string]string{"id": fmt.Sprintf("copy-%d-%d", time.Now().UnixNano(), f.next)})
	case r.Method == http.MethodPost:
		f.next++
		writeJSON(w, http.StatusOK, map[string]string{"id": fmt.Sprintf("doc-%d-%d", time.Now().UnixNano(), f.next)})
	case r.Method == http.MethodGet:
		w.Header().Set("Content-Type", "application/x-export")
		_, _ = w.Write([]byte("exported"))
	default:
		writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
	}
}

func (f *fakePPOffice) called(call string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		if c == call {
			return true
		}
	}
	return false
}

func ppOfficeEnv(t *testing.T) (*Server, *store.Queries, *fakePPOffice) {
	t.Helper()
	srv, q := feedEnv(t)
	blobs, err := blob.NewLocalStore(t.TempDir(), q.BlobClaims())
	if err != nil {
		t.Fatalf("blob store: %v", err)
	}
	srv.blobs = blobs
	srv.fs = fs.NewService(q, blobs)
	fake := &fakePPOffice{}
	ts := httptest.NewServer(fake)
	t.Cleanup(ts.Close)
	srv.ppOffice = ppoffice.New(ts.URL, ppTestSecret, ppTestKey)
	return srv, q, fake
}

func createPPOffice(t *testing.T, srv *Server, sp store.Space, u *store.User, body string) *httptest.ResponseRecorder {
	t.Helper()
	return call(t, srv.handleCreatePPOfficeDocument, http.MethodPost, "/spaces/{spaceID}/ppoffice-documents",
		map[string]string{"spaceID": uuidString(sp.ID)}, u, body)
}

func ppSession(t *testing.T, srv *Server, nodeID string, u *store.User) *httptest.ResponseRecorder {
	t.Helper()
	// The body asks for more than the caller has; the server must not read it.
	return call(t, srv.handlePPOfficeSession, http.MethodPost, "/nodes/{nodeID}/ppoffice-session",
		map[string]string{"nodeID": nodeID}, u, `{"mode":"write","doc":"*"}`)
}

// claimsOf verifies the signature and returns the claims of a session answer.
func claimsOf(t *testing.T, rec *httptest.ResponseRecorder) (map[string]any, *url.URL) {
	t.Helper()
	var body struct{ URL, Token, Mode string }
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("body %s: %v", rec.Body, err)
	}
	for _, secret := range []string{ppTestSecret, ppTestKey} {
		if strings.Contains(rec.Body.String(), secret) {
			t.Fatalf("the answer carries %q", secret)
		}
	}
	u, err := url.Parse(body.URL)
	if err != nil {
		t.Fatalf("url: %v", err)
	}
	parts := strings.Split(body.Token, ".")
	if len(parts) != 3 {
		t.Fatalf("token has %d parts", len(parts))
	}
	if u.RawQuery != "" || strings.Contains(body.URL, body.Token) {
		t.Fatal("the editor address carries the token")
	}
	mac := hmac.New(sha256.New, []byte(ppTestSecret))
	mac.Write([]byte(parts[0] + "." + parts[1]))
	if base64.RawURLEncoding.EncodeToString(mac.Sum(nil)) != parts[2] {
		t.Fatal("bad signature")
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatal(err)
	}
	claims := map[string]any{}
	if err := json.Unmarshal(raw, &claims); err != nil {
		t.Fatal(err)
	}
	if claims["mode"] != body.Mode {
		t.Fatalf("answer says mode %q, token %q", body.Mode, claims["mode"])
	}
	return claims, u
}

func TestPPOfficeSessionFollowsPermissions(t *testing.T) {
	srv, q, _ := ppOfficeEnv(t)
	ctx := context.Background()
	f := newSharingFixture(t, srv, q, "ppo-session")

	rec := createPPOffice(t, srv, f.space, &f.owner, `{"kind":"text","name":"Plan"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	var node nodeDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &node); err != nil {
		t.Fatal(err)
	}
	if node.Name != "Plan.ppdoc" || !fs.IsPPOffice(node.Mime) {
		t.Fatalf("node = %q %q", node.Name, node.Mime)
	}
	var nodeID = mustUUID(t, node.ID)
	doc, err := q.GetOfficeDoc(ctx, nodeID)
	if err != nil {
		t.Fatalf("link: %v", err)
	}

	grant := func(label string, level store.ShareLevel, download bool) store.User {
		u := feedUser(t, q, label)
		if err := srv.spaces.AddMember(ctx, f.space.ID, u.ID, false); err != nil {
			t.Fatal(err)
		}
		if _, err := q.CreateShare(ctx, store.CreateShareParams{
			NodeID: nodeID, Kind: store.ShareKindDirect, GranteeUserID: u.ID,
			Level: level, CanDownload: download, CreatedBy: f.owner.ID,
		}); err != nil {
			t.Fatal(err)
		}
		return u
	}
	editor := grant("ppo-editor", store.ShareLevelEdit, true)
	commenter := grant("ppo-commenter", store.ShareLevelView, true)
	reader := grant("ppo-reader", store.ShareLevelView, false)

	for _, tc := range []struct {
		who      store.User
		mode     string
		download bool
	}{{f.owner, "write", true}, {editor, "write", true}, {commenter, "comment", true}, {reader, "read", false}} {
		rec := ppSession(t, srv, node.ID, &tc.who)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", tc.who.Name, rec.Code, rec.Body)
		}
		if got := rec.Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("Cache-Control = %q", got)
		}
		claims, u := claimsOf(t, rec)
		if claims["mode"] != tc.mode || claims["doc"] != doc.DocID || claims["sub"] != uuidString(tc.who.ID) {
			t.Errorf("%s: claims %v, want mode %s doc %s", tc.who.Name, claims, tc.mode, doc.DocID)
		}
		if claims["download"] != tc.download {
			t.Errorf("%s: download = %v", tc.who.Name, claims["download"])
		}
		if _, ok := claims["admin"]; ok {
			t.Errorf("%s: token carries admin", tc.who.Name)
		}
		if u.Path != "/d/"+doc.DocID {
			t.Errorf("path = %q", u.Path)
		}
		left := time.Until(time.Unix(int64(claims["exp"].(float64)), 0))
		if left < ppoffice.SessionTTL-time.Minute || left > ppoffice.SessionTTL+time.Minute {
			t.Errorf("token lives %v", left)
		}
	}

	// Another member of the space with no grant, and a stranger to it.
	member := feedUser(t, q, "ppo-member")
	if err := srv.spaces.AddMember(ctx, f.space.ID, member.ID, false); err != nil {
		t.Fatal(err)
	}
	for _, u := range []store.User{member, feedUser(t, q, "ppo-outsider")} {
		rec := ppSession(t, srv, node.ID, &u)
		if rec.Code != http.StatusForbidden || strings.Contains(rec.Body.String(), "token") {
			t.Errorf("%s: %d %s", u.Name, rec.Code, rec.Body)
		}
	}
	revokeShares(t, q, nodeID)
	if rec := ppSession(t, srv, node.ID, &editor); rec.Code != http.StatusForbidden {
		t.Errorf("revoked editor: %d", rec.Code)
	}

	// Not a PP Office node, and the feature switched off.
	if rec := ppSession(t, srv, uuidString(f.file.ID), &f.owner); rec.Code != http.StatusNotFound {
		t.Errorf("plain file: %d", rec.Code)
	}
	srv.ppOffice = nil
	if rec := ppSession(t, srv, node.ID, &f.owner); rec.Code != http.StatusNotFound {
		t.Errorf("disabled: %d", rec.Code)
	}
	if rec := createPPOffice(t, srv, f.space, &f.owner, `{"kind":"text","name":"Off"}`); rec.Code != http.StatusNotFound {
		t.Errorf("disabled create: %d", rec.Code)
	}
}

func TestPPOfficeNodeLifecycle(t *testing.T) {
	srv, q, fake := ppOfficeEnv(t)
	ctx := context.Background()
	f := newSharingFixture(t, srv, q, "ppo-life")

	stranger := feedUser(t, q, "ppo-stranger")
	if rec := createPPOffice(t, srv, f.space, &stranger, `{"kind":"sheet","name":"No"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("stranger create: %d", rec.Code)
	}
	if fake.called("POST /api/docs") {
		t.Fatal("a refused create reached PP Office")
	}
	rec := createPPOffice(t, srv, f.space, &f.owner,
		`{"kind":"sheet","name":"Budget","parent_id":"`+uuidString(f.dir.ID)+`"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	var node nodeDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &node); err != nil {
		t.Fatal(err)
	}
	id := mustUUID(t, node.ID)
	doc, err := q.GetOfficeDoc(ctx, id)
	if err != nil {
		t.Fatal(err)
	}

	dl := call(t, srv.handleDownload, http.MethodGet, "/nodes/{nodeID}/download",
		map[string]string{"nodeID": node.ID}, &f.owner, "")
	if dl.Code != http.StatusOK || dl.Body.String() != "exported" ||
		!strings.Contains(dl.Header().Get("Content-Disposition"), "Budget.xlsx") ||
		!fake.called("GET /api/docs/"+doc.DocID+"/export.xlsx") {
		t.Errorf("download: %d %q %q", dl.Code, dl.Header().Get("Content-Disposition"), dl.Body)
	}

	// A copy gets a document of its own, alone or inside a folder.
	srv.fs.SetPPOfficeCopier(srv.ppOffice)
	for _, src := range []string{node.ID, uuidString(f.dir.ID)} {
		copied, err := srv.fs.Copy(ctx, mustUUID(t, src), f.space.ArchiveRootID, f.owner.ID)
		if err != nil {
			t.Fatalf("copy %s: %v", src, err)
		}
		if copied.Kind == store.NodeKindDir {
			children, err := q.ListChildren(ctx, store.ListChildrenParams{SpaceID: f.space.ID, ParentID: copied.ID})
			if err != nil {
				t.Fatal(err)
			}
			for _, c := range children {
				if c.Name == node.Name {
					copied = c
				}
			}
		}
		made, err := q.GetOfficeDoc(ctx, copied.ID)
		if err != nil || made.DocID == doc.DocID || !strings.HasPrefix(made.DocID, "copy-") || made.Kind != doc.Kind {
			t.Errorf("copy of %s links %+v %v", src, made, err)
		}
	}
	if !fake.called("POST /api/docs/" + doc.DocID + "/copy") {
		t.Error("PP Office was not asked to copy")
	}

	// Without PP Office, neither the node nor a folder holding it can be copied,
	// and nothing is left half copied.
	srv.fs.SetPPOfficeCopier(nil)
	for _, src := range []string{node.ID, uuidString(f.dir.ID)} {
		if _, err := srv.fs.Copy(ctx, mustUUID(t, src), f.space.ArchiveRootID, f.owner.ID); !errors.Is(err, fs.ErrPPOfficeCopy) {
			t.Errorf("copy %s: %v", src, err)
		}
	}
	if _, _, err := srv.fs.PutFile(ctx, f.space.ID, f.dir.ID, id, node.Name, strings.NewReader("x"), f.owner.ID); !errors.Is(err, fs.ErrPPOfficeReplace) {
		t.Errorf("replace: %v", err)
	}

	queued := func() bool {
		ids, err := q.ListDueOfficeDocDeletions(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range ids {
			if d == doc.DocID {
				return true
			}
		}
		return false
	}
	// Trashing keeps the document; purging the folder above it does not.
	if err := srv.fs.Delete(ctx, f.dir.ID, f.owner.ID); err != nil {
		t.Fatal(err)
	}
	if queued() {
		t.Fatal("trashing queued a deletion")
	}
	if _, err := srv.fs.Purge(ctx, f.dir.ID); err != nil {
		t.Fatal(err)
	}
	if !queued() {
		t.Fatal("purging queued nothing")
	}
	if err := srv.ppOffice.SweepDeletions(ctx, q); err != nil {
		t.Fatal(err)
	}
	if !fake.called("DELETE /api/docs/"+doc.DocID) || queued() {
		t.Error("the sweep did not delete the document")
	}
}

func TestPPOfficeConvert(t *testing.T) {
	srv, q, fake := ppOfficeEnv(t)
	ctx := context.Background()
	f := newSharingFixture(t, srv, q, "ppo-convert")
	src, _, err := srv.fs.PutFile(ctx, f.space.ID, f.dir.ID, pgtype.UUID{}, "Budget.xlsx", strings.NewReader("bytes"), f.owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	convert := func(id pgtype.UUID, u store.User) *httptest.ResponseRecorder {
		return call(t, srv.handleConvertToPPOffice, http.MethodPost, "/nodes/{nodeID}/ppoffice-copy",
			map[string]string{"nodeID": uuidString(id)}, &u, "")
	}
	// Downloading the source is not enough: the copy lands in its folder.
	downloader := feedUser(t, q, "ppo-downloader")
	if err := srv.spaces.AddMember(ctx, f.space.ID, downloader.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := q.CreateShare(ctx, store.CreateShareParams{
		NodeID: src.ID, Kind: store.ShareKindDirect, GranteeUserID: downloader.ID,
		Level: store.ShareLevelView, CanDownload: true, CreatedBy: f.owner.ID,
	}); err != nil {
		t.Fatal(err)
	}
	for _, u := range []store.User{downloader, feedUser(t, q, "ppo-nobody")} {
		if rec := convert(src.ID, u); rec.Code != http.StatusForbidden {
			t.Errorf("%s: %d %s", u.Name, rec.Code, rec.Body)
		}
	}
	if fake.called("POST /api/docs/import") {
		t.Fatal("a refused conversion sent the file to PP Office")
	}
	rec := convert(src.ID, f.owner)
	if rec.Code != http.StatusCreated {
		t.Fatalf("convert: %d %s", rec.Code, rec.Body)
	}
	var body struct {
		Node   nodeDTO
		Report map[string]int
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Node.Name != "Budget.ppsheet" || body.Node.ParentID != uuidString(f.dir.ID) || body.Report["text box"] != 2 {
		t.Errorf("answer = %s", rec.Body)
	}
	if doc, err := q.GetOfficeDoc(ctx, mustUUID(t, body.Node.ID)); err != nil || doc.Kind != "sheet" {
		t.Errorf("link = %+v %v", doc, err)
	}
	if rec := convert(mustUUID(t, body.Node.ID), f.owner); rec.Code != http.StatusBadRequest {
		t.Errorf("converting a PP Office node: %d", rec.Code)
	}
}

// A copy that fails part way deletes the documents it had already made.
func TestPPOfficeFailedCopyLeavesNothing(t *testing.T) {
	srv, q, fake := ppOfficeEnv(t)
	ctx := context.Background()
	f := newSharingFixture(t, srv, q, "ppo-failcopy")
	srv.fs.SetPPOfficeCopier(srv.ppOffice)
	for _, name := range []string{"One", "Two"} {
		rec := createPPOffice(t, srv, f.space, &f.owner,
			`{"kind":"text","name":"`+name+`","parent_id":"`+uuidString(f.dir.ID)+`"}`)
		if rec.Code != http.StatusCreated {
			t.Fatalf("create: %d %s", rec.Code, rec.Body)
		}
	}
	one := 1
	fake.copiesLeft = &one
	if _, err := srv.fs.Copy(ctx, f.dir.ID, f.space.ArchiveRootID, f.owner.ID); err == nil {
		t.Fatal("the copy did not fail")
	}
	deleted := 0
	fake.mu.Lock()
	defer fake.mu.Unlock()
	for _, c := range fake.calls {
		if strings.HasPrefix(c, "DELETE /api/docs/copy-") {
			deleted++
		}
	}
	if deleted != 1 {
		t.Errorf("deleted %d of the 1 document made: %v", deleted, fake.calls)
	}
}

// An open session is revoked once access changes, and only then.
func TestPPOfficeRevokesChangedAccess(t *testing.T) {
	srv, q, fake := ppOfficeEnv(t)
	ctx := context.Background()
	f := newSharingFixture(t, srv, q, "ppo-revoke")
	rec := createPPOffice(t, srv, f.space, &f.owner, `{"kind":"text","name":"Secret"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	var node nodeDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &node); err != nil {
		t.Fatal(err)
	}
	nodeID := mustUUID(t, node.ID)
	editor := feedUser(t, q, "ppo-revoked")
	if err := srv.spaces.AddMember(ctx, f.space.ID, editor.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := q.CreateShare(ctx, store.CreateShareParams{
		NodeID: nodeID, Kind: store.ShareKindDirect, GranteeUserID: editor.ID,
		Level: store.ShareLevelEdit, CanDownload: true, CreatedBy: f.owner.ID,
	}); err != nil {
		t.Fatal(err)
	}
	for _, u := range []store.User{f.owner, editor} {
		if rec := ppSession(t, srv, node.ID, &u); rec.Code != http.StatusOK {
			t.Fatalf("session: %d %s", rec.Code, rec.Body)
		}
	}
	revocations := func() int {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		n := 0
		for _, c := range fake.calls {
			if c == "POST /api/revoke" {
				n++
			}
		}
		return n
	}
	srv.sweepPPOfficeAccess(ctx)
	if n := revocations(); n != 0 {
		t.Fatalf("revoked %d with nothing changed", n)
	}
	revokeShares(t, q, nodeID)
	srv.sweepPPOfficeAccess(ctx)
	srv.sweepPPOfficeAccess(ctx)
	if n := revocations(); n != 1 {
		t.Errorf("revoked %d times, want only the editor, once", n)
	}
}

func TestPPOfficeMentions(t *testing.T) {
	srv, q, _ := ppOfficeEnv(t)
	srv.notifications = notifications.NewService(q, srv.blobs, srv.share)
	ctx := context.Background()
	f := newSharingFixture(t, srv, q, "ppo-mention")

	rec := createPPOffice(t, srv, f.space, &f.owner, `{"kind":"text","name":"Plan"}`)
	var node nodeDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &node); err != nil {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	nodeID := mustUUID(t, node.ID)
	grant := func(label string, download bool) store.User {
		u := feedUser(t, q, label)
		if err := srv.spaces.AddMember(ctx, f.space.ID, u.ID, false); err != nil {
			t.Fatal(err)
		}
		if _, err := q.CreateShare(ctx, store.CreateShareParams{
			NodeID: nodeID, Kind: store.ShareKindDirect, GranteeUserID: u.ID,
			Level: store.ShareLevelView, CanDownload: download, CreatedBy: f.owner.ID,
		}); err != nil {
			t.Fatal(err)
		}
		return u
	}
	commenter := grant("ppo-m-commenter", true)
	reader := grant("ppo-m-reader", false)
	outsider := feedUser(t, q, "ppo-m-outsider")

	mention := func(who *store.User, id string, people ...store.User) int {
		ids := []string{}
		for _, p := range people {
			ids = append(ids, uuidString(p.ID))
		}
		body, _ := json.Marshal(map[string]any{"mentions": ids, "excerpt": "please   look"})
		return call(t, srv.handlePPOfficeMentions, http.MethodPost, "/nodes/{nodeID}/ppoffice-mentions",
			map[string]string{"nodeID": id}, who, string(body)).Code
	}
	inbox := func(u store.User) []notifications.Item {
		items, _, err := srv.notifications.List(ctx, u.ID, "", 0)
		if err != nil {
			t.Fatal(err)
		}
		return items
	}

	// Itself, somebody without access and a repeat are left out.
	if code := mention(&commenter, node.ID, f.owner, reader, reader, commenter, outsider); code != http.StatusNoContent {
		t.Fatalf("commenter: %d", code)
	}
	for _, u := range []store.User{f.owner, reader} {
		got := inbox(u)
		if len(got) != 1 || got[0].Kind != notifications.KindMention || got[0].Excerpt != "please look" ||
			got[0].Actor.ID != commenter.ID || got[0].NodeID != nodeID {
			t.Errorf("%s inbox = %+v", u.Name, got)
		}
	}
	for _, u := range []store.User{commenter, outsider} {
		if got := inbox(u); len(got) != 0 {
			t.Errorf("%s was notified: %+v", u.Name, got)
		}
	}

	// Who cannot comment cannot notify; only PP Office documents take it.
	if code := mention(&reader, node.ID, f.owner); code != http.StatusForbidden {
		t.Errorf("reader: %d", code)
	}
	if code := mention(&f.owner, uuidString(f.file.ID), reader); code != http.StatusNotFound {
		t.Errorf("plain file: %d", code)
	}
	if code := mention(&f.owner, node.ID, make([]store.User, comments.MaxMentions+1)...); code != http.StatusBadRequest {
		t.Errorf("too many: %d", code)
	}
}
