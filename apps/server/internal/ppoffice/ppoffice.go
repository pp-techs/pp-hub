// Package ppoffice talks to a PP Office server: it creates, deletes and
// exports documents with the API key, and signs the short-lived token a
// browser opens one with. Neither the key nor the secret leaves this process.
package ppoffice

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"

	"github.com/nhatbui/pp-hub/apps/server/internal/office"
)

// ErrUnreadable is a file PP Office cannot read as what its name says.
var ErrUnreadable = errors.New("PP Office cannot read this file")

// SessionTTL is how long an editor token lives. The web app asks for a new one
// before it runs out, which re-checks permissions; there is no revocation, so
// this is also how long lost access can linger in an open editor.
const SessionTTL = 5 * time.Minute

// Kind is PP Office's own name for a document type.
type Kind string

const (
	KindText  Kind = "text"
	KindSheet Kind = "sheet"
)

// ExportExt is the extension of the file a document of this kind exports to.
func (k Kind) ExportExt() string {
	if k == KindSheet {
		return ".xlsx"
	}
	return ".docx"
}

// Mode is what a token lets its holder do.
type Mode string

const (
	ModeRead    Mode = "read"
	ModeComment Mode = "comment"
	ModeWrite   Mode = "write"
)

// Client is one PP Office server.
type Client struct {
	url    string
	secret []byte
	apiKey string
	http   *http.Client
}

// New returns a client, or nil when PP Office is not configured.
func New(baseURL, secret, apiKey string) *Client {
	if baseURL == "" || secret == "" || apiKey == "" {
		return nil
	}
	return &Client{
		url:    strings.TrimRight(baseURL, "/"),
		secret: []byte(secret),
		apiKey: apiKey,
		http: &http.Client{
			Timeout: 60 * time.Second,
			// A redirect would carry the API key somewhere unconfigured.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

// do sends one call; a non-nil body is JSON unless contentType says otherwise.
func (c *Client) do(ctx context.Context, method, path, user string, body []byte, contentType ...string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.url+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	if body != nil {
		ct := "application/json"
		if len(contentType) > 0 {
			ct = contentType[0]
		}
		req.Header.Set("Content-Type", ct)
	}
	// Raw UTF-8 is fine; a control character would make the request unsendable.
	user = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, user)
	if user != "" {
		req.Header.Set("X-User", user)
	}
	return c.http.Do(req)
}

func statusError(what string, res *http.Response) error {
	return fmt.Errorf("pp office %s: status %d", what, res.StatusCode)
}

// Create makes an empty document and returns its id.
func (c *Client) Create(ctx context.Context, kind Kind, name, user string) (string, error) {
	body, err := json.Marshal(map[string]string{"kind": string(kind), "name": name})
	if err != nil {
		return "", err
	}
	res, err := c.do(ctx, http.MethodPost, "/api/docs", user, body)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode/100 != 2 {
		return "", statusError("create", res)
	}
	return newDocID("create", res.Body)
}

// Imported is a document made from an Office file, with what the conversion
// left out (text documents only), by description and count.
type Imported struct {
	ID     string         `json:"id"`
	Kind   Kind           `json:"kind"`
	Report map[string]int `json:"report"`
}

// Import makes a document from the bytes of a .docx or .xlsx file; filename's
// extension tells which, and the rest of it names the document.
func (c *Client) Import(ctx context.Context, filename, user string, data []byte) (Imported, error) {
	var doc Imported
	res, err := c.do(ctx, http.MethodPost, "/api/docs/import?name="+url.QueryEscape(filename), user, data,
		"application/octet-stream")
	if err != nil {
		return doc, err
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusBadRequest {
		return doc, ErrUnreadable
	}
	if res.StatusCode/100 != 2 {
		return doc, statusError("import", res)
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&doc); err != nil {
		return doc, fmt.Errorf("pp office import: %w", err)
	}
	if doc.ID == "" || doc.ID == "*" || (doc.Kind != KindText && doc.Kind != KindSheet) {
		return doc, fmt.Errorf("pp office import: unusable answer")
	}
	return doc, nil
}

// Copy makes a new document with the content and images of id, without its
// history, and returns the new id.
func (c *Client) Copy(ctx context.Context, id, name, user string) (string, error) {
	body, err := json.Marshal(map[string]string{"name": name})
	if err != nil {
		return "", err
	}
	res, err := c.do(ctx, http.MethodPost, "/api/docs/"+url.PathEscape(id)+"/copy", user, body)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode/100 != 2 {
		return "", statusError("copy", res)
	}
	return newDocID("copy", res.Body)
}

// newDocID reads the id out of an answer that names a new document.
func newDocID(what string, body io.Reader) (string, error) {
	var doc struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(io.LimitReader(body, 1<<20)).Decode(&doc); err != nil {
		return "", fmt.Errorf("pp office %s: %w", what, err)
	}
	// An empty id or "*" would sign a token for every document.
	if doc.ID == "" || doc.ID == "*" {
		return "", fmt.Errorf("pp office %s: unusable document id %q", what, doc.ID)
	}
	return doc.ID, nil
}

// Revoke refuses the tokens issued to sub for docID up to now and closes the
// sockets opened with them. A token signed afterwards works.
func (c *Client) Revoke(ctx context.Context, sub, docID string) error {
	// An empty doc would revoke the person everywhere.
	if sub == "" || docID == "" {
		return fmt.Errorf("pp office revoke: sub and doc are required")
	}
	body, err := json.Marshal(map[string]string{"sub": sub, "doc": docID})
	if err != nil {
		return err
	}
	res, err := c.do(ctx, http.MethodPost, "/api/revoke", "", body)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode/100 != 2 {
		return statusError("revoke", res)
	}
	return nil
}

// Delete removes a document. One already gone is not an error.
func (c *Client) Delete(ctx context.Context, id string) error {
	res, err := c.do(ctx, http.MethodDelete, "/api/docs/"+url.PathEscape(id), "", nil)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode/100 != 2 && res.StatusCode != http.StatusNotFound {
		return statusError("delete", res)
	}
	return nil
}

// Export opens the document as .docx or .xlsx. The caller closes the reader.
func (c *Client) Export(ctx context.Context, id string, kind Kind) (io.ReadCloser, string, error) {
	res, err := c.do(ctx, http.MethodGet, "/api/docs/"+url.PathEscape(id)+"/export"+kind.ExportExt(), "", nil)
	if err != nil {
		return nil, "", err
	}
	if res.StatusCode != http.StatusOK {
		res.Body.Close()
		return nil, "", statusError("export", res)
	}
	return res.Body, res.Header.Get("Content-Type"), nil
}

// Grant is what one person's token lets them do.
type Grant struct {
	Mode Mode
	// Download false makes PP Office refuse every export.
	Download bool
}

// Session is what a browser needs to open a document: the editor's address,
// which carries no credential, and the token to hand it. Never log the token.
type Session struct {
	URL     string
	Token   string
	Expires time.Time
}

// Session signs a token for one person on one document.
func (c *Client) Session(docID, userID, userName string, g Grant, now time.Time) (Session, error) {
	if docID == "" || docID == "*" {
		return Session{}, fmt.Errorf("pp office session: unusable document id %q", docID)
	}
	exp := now.Add(SessionTTL)
	token, err := office.SignJWT(c.secret, map[string]any{
		"sub":      userID,
		"name":     userName,
		"doc":      docID,
		"mode":     g.Mode,
		"download": g.Download,
		// What PP Office's revocation goes by.
		"iat": now.Unix(),
		"exp": exp.Unix(),
	})
	if err != nil {
		return Session{}, err
	}
	return Session{URL: c.url + "/d/" + url.PathEscape(docID), Token: token, Expires: exp}, nil
}
