package orgsync

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/nhatbui/pp-hub/apps/server/internal/config"
)

// ErrUnreachable is a transport failure talking to the console, as opposed to
// the console answering with a refusal. The two deserve different status
// codes: one is an outage, the other is a rejected request.
var ErrUnreachable = errors.New("orgsync: identity provider unreachable")

// APIError is a non-2xx from the console API, carrying the status so a
// caller can map 404 onto something it can act on rather than a flat 502.
type APIError struct {
	Status int
	Method string
	Path   string
	Body   string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("console %s %s: %d %s", e.Method, e.Path, e.Status, e.Body)
}

// Status returns the upstream status of err, or 0 when it is not an APIError.
func Status(err error) int {
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		return apiErr.Status
	}
	return 0
}

// Client is the Directory for pp-cloud-console and any identity provider
// exposing the same read-only API (/api/v1/users/{id},
// /api/v1/organizations/{id}), called with a machine-to-machine token. It
// never writes: the identity provider owns organizations, membership and
// suspension end to end, and pp-hub only looks things up (see
// docs/architecture/organization-provisioning.md).
//
// The token is cached and refreshed ahead of expiry. It is not refreshed
// reactively on a 401: a 401 here means the M2M application lost its
// permission, and retrying with a fresh token of the same audience would
// produce the same answer while hiding the cause.
type Client struct {
	cfg  config.IdentitySettings
	http *http.Client

	mu          sync.Mutex
	token       string
	tokenExpiry time.Time
}

func NewClient(cfg config.IdentitySettings) *Client {
	return &Client{
		cfg: cfg,
		// Every call sits inside a request a person is waiting on. Nothing
		// here wants an unbounded hang.
		http: &http.Client{Timeout: 15 * time.Second},
	}
}

// accessToken returns a live M2M token, fetching one when the cached copy is
// within a minute of expiry.
func (c *Client) accessToken(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token != "" && time.Until(c.tokenExpiry) > time.Minute {
		return c.token, nil
	}
	form := url.Values{
		"grant_type": {"client_credentials"},
		"resource":   {c.cfg.APIResource},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		c.cfg.Endpoint+"/oauth/token", strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.SetBasicAuth(c.cfg.ClientID, c.cfg.ClientSecret)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("%w: oauth/token: %w", ErrUnreachable, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return "", &APIError{Status: resp.StatusCode, Method: http.MethodPost, Path: "/oauth/token", Body: string(raw)}
	}
	var out struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", err
	}
	c.token = out.AccessToken
	c.tokenExpiry = time.Now().Add(time.Duration(out.ExpiresIn) * time.Second)
	return c.token, nil
}

// do performs one console API GET. out may be nil for 204 responses.
func (c *Client) do(ctx context.Context, path string, out any) error {
	token, err := c.accessToken(ctx)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.cfg.Endpoint+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("%w: GET %s: %w", ErrUnreachable, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return &APIError{Status: resp.StatusCode, Method: http.MethodGet, Path: path, Body: string(raw)}
	}
	if out == nil || len(raw) == 0 {
		return nil
	}
	return json.Unmarshal(raw, out)
}

// Account is what the console knows about a person: identity and whether
// they may sign in.
type Account struct {
	ID     string
	Email  string
	Name   string
	Status string // "active" or "suspended"
	Staff  bool
}

func (a Account) Suspended() bool { return a.Status == "suspended" }

type consoleUser struct {
	ID            string `json:"id"`
	Email         string `json:"email"`
	Name          string `json:"name"`
	Status        string `json:"status"`
	Organizations []struct {
		ID   string `json:"id"`
		Role string `json:"role"`
	} `json:"organizations"`
}

func (u consoleUser) account() Account {
	return Account{ID: u.ID, Email: u.Email, Name: u.Name, Status: u.Status}
}

// User reads one account. A 404 means the console no longer has it, which
// the caller tells apart through Status.
func (c *Client) User(ctx context.Context, userID string) (Account, error) {
	var u consoleUser
	if err := c.do(ctx, "/api/v1/users/"+url.PathEscape(userID), &u); err != nil {
		return Account{}, err
	}
	return u.account(), nil
}

// Claims are the organization claims of an ID token, in the shape
// urn:logto:scope:organizations and urn:logto:scope:organization_roles
// produce (the names are configurable, see config.OrgClaimSettings).
// UserOrganizations reads the same thing outside the token, for
// RefreshUser.
type Claims struct {
	// Organizations is the set of organization ids the account belongs to.
	Organizations []string
	// OrganizationRoles is "<organizationId>:<roleName>", one entry per
	// role per organization.
	OrganizationRoles []string
	// OrganizationNames maps an organization id to its display name, when
	// the token says. Optional: a new space is named after the organization
	// id otherwise.
	OrganizationNames map[string]string
}

// UserOrganizations reads the organizations an account belongs to, with its
// role in each. Organizations is never nil: an empty list is the console
// saying "none".
func (c *Client) UserOrganizations(ctx context.Context, userID string) (Claims, error) {
	var u consoleUser
	if err := c.do(ctx, "/api/v1/users/"+url.PathEscape(userID), &u); err != nil {
		return Claims{}, err
	}
	claims := Claims{Organizations: make([]string, 0, len(u.Organizations))}
	for _, o := range u.Organizations {
		claims.Organizations = append(claims.Organizations, o.ID)
		claims.OrganizationRoles = append(claims.OrganizationRoles, o.ID+":"+o.Role)
	}
	return claims, nil
}

// Organization is the console's own record of a customer organization.
type Organization struct {
	ID   string
	Name string
}

// Organization reads one organization's name. A 404 means it no longer
// exists (deleted or never existed), told apart through Status.
func (c *Client) Organization(ctx context.Context, orgID string) (Organization, error) {
	var out struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	if err := c.do(ctx, "/api/v1/organizations/"+url.PathEscape(orgID), &out); err != nil {
		return Organization{}, err
	}
	return Organization{ID: out.ID, Name: out.Name}, nil
}
