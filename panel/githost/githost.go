// Package githost talks to gitlab.com and Bitbucket Cloud for an account that
// connected them by OAuth: it lists repositories, and adds a site's deploy
// key and webhook to one.
package githost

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
)

// Providers.
const (
	GitLab    = "gitlab"
	Bitbucket = "bitbucket"
)

// Client holds where each provider lives; tests point these at fakes.
type Client struct {
	GitLabURL    string // web and API: https://gitlab.com
	BitbucketWeb string // OAuth pages: https://bitbucket.org
	BitbucketAPI string // https://api.bitbucket.org
	HTTP         *http.Client
}

func New() *Client {
	return &Client{GitLabURL: "https://gitlab.com", BitbucketWeb: "https://bitbucket.org", BitbucketAPI: "https://api.bitbucket.org",
		HTTP: &http.Client{Timeout: 20 * time.Second}}
}

// Valid reports whether provider is one Keel connects to.
func Valid(provider string) bool { return provider == GitLab || provider == Bitbucket }

// Host is the git host of a provider's repositories.
func Host(provider string) string {
	if provider == Bitbucket {
		return "bitbucket.org"
	}
	return "gitlab.com"
}

// App is the OAuth application the account registered with the provider.
type App struct {
	ClientID, ClientSecret, RedirectURI string
}

// Token is what the provider hands out for an account.
type Token struct {
	Access    string
	Refresh   string
	ExpiresAt time.Time
}

// Repo is one repository the connected account can administer.
type Repo struct {
	FullName      string `json:"full_name"` // group/project or workspace/repo
	SSHURL        string `json:"ssh_url"`
	DefaultBranch string `json:"default_branch"`
	Private       bool   `json:"private"`
}

// AuthorizeURL is where the browser goes to approve the connection.
func (c *Client) AuthorizeURL(provider string, app App, state string) string {
	q := url.Values{"client_id": {app.ClientID}, "response_type": {"code"}, "state": {state}}
	if provider == Bitbucket {
		return c.BitbucketWeb + "/site/oauth2/authorize?" + q.Encode()
	}
	q.Set("redirect_uri", app.RedirectURI)
	q.Set("scope", "api")
	return c.GitLabURL + "/oauth/authorize?" + q.Encode()
}

// Exchange turns the code from the callback into tokens.
func (c *Client) Exchange(ctx context.Context, provider string, app App, code string) (Token, error) {
	return c.token(ctx, provider, app, url.Values{"grant_type": {"authorization_code"}, "code": {code}})
}

// Refresh gets a new access token; the old refresh token stops working.
func (c *Client) Refresh(ctx context.Context, provider string, app App, refresh string) (Token, error) {
	return c.token(ctx, provider, app, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}})
}

func (c *Client) token(ctx context.Context, provider string, app App, form url.Values) (Token, error) {
	endpoint := c.GitLabURL + "/oauth/token"
	if provider == Bitbucket {
		endpoint = c.BitbucketWeb + "/site/oauth2/access_token"
	} else {
		// GitLab takes the client in the body, with the redirect address.
		form.Set("client_id", app.ClientID)
		form.Set("client_secret", app.ClientSecret)
		form.Set("redirect_uri", app.RedirectURI)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return Token{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if provider == Bitbucket {
		req.SetBasicAuth(app.ClientID, app.ClientSecret) // Bitbucket takes it as HTTP Basic
	}
	var out struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int    `json:"expires_in"`
	}
	if err := c.do(req, &out); err != nil {
		return Token{}, err
	}
	if out.AccessToken == "" {
		return Token{}, errors.New("the answer had no access token")
	}
	if out.ExpiresIn <= 0 {
		out.ExpiresIn = 7200
	}
	return Token{Access: out.AccessToken, Refresh: out.RefreshToken, ExpiresAt: time.Now().Add(time.Duration(out.ExpiresIn) * time.Second)}, nil
}

// APIError is an answer from the provider that was not a success.
type APIError struct {
	Status int
	Body   string
}

func (e *APIError) Error() string {
	msg := strings.TrimSpace(e.Body)
	if len(msg) > 200 {
		msg = msg[:200]
	}
	return fmt.Sprintf("HTTP %d: %s", e.Status, msg)
}

func (c *Client) do(req *http.Request, out any) error {
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return &APIError{Status: resp.StatusCode, Body: string(body)}
	}
	if out == nil || len(body) == 0 {
		return nil
	}
	return json.Unmarshal(body, out)
}

func (c *Client) api(ctx context.Context, provider, token, method, path string, body, out any) error {
	base := c.GitLabURL + "/api/v4"
	if provider == Bitbucket {
		base = c.BitbucketAPI + "/2.0"
	}
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return c.do(req, out)
}

// Username is who the token belongs to.
func (c *Client) Username(ctx context.Context, provider, token string) (string, error) {
	var u struct {
		Username string `json:"username"`
	}
	err := c.api(ctx, provider, token, http.MethodGet, "/user", nil, &u)
	return u.Username, err
}

// Repos lists up to 100 repositories the account can administer, most
// recently active first, optionally matching search.
func (c *Client) Repos(ctx context.Context, provider, token, search string) ([]Repo, error) {
	repos := []Repo{}
	if provider == Bitbucket {
		q := url.Values{"role": {"admin"}, "pagelen": {"100"}, "sort": {"-updated_on"}}
		if search != "" {
			q.Set("q", `name ~ "`+strings.ReplaceAll(search, `"`, "")+`"`)
		}
		var page struct {
			Values []struct {
				FullName   string `json:"full_name"`
				IsPrivate  bool   `json:"is_private"`
				MainBranch *struct {
					Name string `json:"name"`
				} `json:"mainbranch"`
			} `json:"values"`
		}
		if err := c.api(ctx, provider, token, http.MethodGet, "/repositories?"+q.Encode(), nil, &page); err != nil {
			return nil, err
		}
		for _, r := range page.Values {
			repo := Repo{FullName: r.FullName, SSHURL: "git@bitbucket.org:" + r.FullName + ".git", Private: r.IsPrivate}
			if r.MainBranch != nil {
				repo.DefaultBranch = r.MainBranch.Name
			}
			repos = append(repos, repo)
		}
		return repos, nil
	}
	// Maintainers (40) and up can add deploy keys and webhooks.
	q := url.Values{"membership": {"true"}, "min_access_level": {"40"}, "order_by": {"last_activity_at"}, "per_page": {"100"}, "simple": {"false"}}
	if search != "" {
		q.Set("search", search)
	}
	var list []struct {
		Path          string `json:"path_with_namespace"`
		DefaultBranch string `json:"default_branch"`
		Visibility    string `json:"visibility"`
	}
	if err := c.api(ctx, provider, token, http.MethodGet, "/projects?"+q.Encode(), nil, &list); err != nil {
		return nil, err
	}
	for _, p := range list {
		repos = append(repos, Repo{FullName: p.Path, SSHURL: "git@gitlab.com:" + p.Path + ".git", DefaultBranch: p.DefaultBranch, Private: p.Visibility != "public"})
	}
	return repos, nil
}

// repoPath is the API path of a repository, from its full name.
func repoPath(provider, fullName string) string {
	if provider == Bitbucket {
		return "/repositories/" + fullName // workspace/slug, both plain names
	}
	return "/projects/" + url.PathEscape(fullName)
}

// sameKey compares two public keys by type and key, ignoring the comment.
func sameKey(a, b string) bool {
	fa, fb := strings.Fields(a), strings.Fields(b)
	return len(fa) >= 2 && len(fb) >= 2 && fa[0] == fb[0] && fa[1] == fb[1]
}

// EnsureDeployKey adds a read-only deploy key to the repository unless it
// is already there. It reports whether it added it.
func (c *Client) EnsureDeployKey(ctx context.Context, provider, token, fullName, title, key string) (bool, error) {
	path := repoPath(provider, fullName)
	if provider == Bitbucket {
		var page struct {
			Values []struct {
				Key string `json:"key"`
			} `json:"values"`
		}
		if err := c.api(ctx, provider, token, http.MethodGet, path+"/deploy-keys?pagelen=100", nil, &page); err != nil {
			return false, err
		}
		for _, k := range page.Values {
			if sameKey(k.Key, key) {
				return false, nil
			}
		}
		return true, c.api(ctx, provider, token, http.MethodPost, path+"/deploy-keys", map[string]any{"key": key, "label": title}, nil)
	}
	var keys []struct {
		Key string `json:"key"`
	}
	if err := c.api(ctx, provider, token, http.MethodGet, path+"/deploy_keys?per_page=100", nil, &keys); err != nil {
		return false, err
	}
	for _, k := range keys {
		if sameKey(k.Key, key) {
			return false, nil
		}
	}
	return true, c.api(ctx, provider, token, http.MethodPost, path+"/deploy_keys", map[string]any{"title": title, "key": key, "can_push": false}, nil)
}

// EnsureWebhook makes the repository send pushes to hookURL with secret,
// unless a webhook for that address exists. It reports whether it added it.
func (c *Client) EnsureWebhook(ctx context.Context, provider, token, fullName, hookURL, secret string) (bool, error) {
	path := repoPath(provider, fullName)
	if provider == Bitbucket {
		var page struct {
			Values []struct {
				URL string `json:"url"`
			} `json:"values"`
		}
		if err := c.api(ctx, provider, token, http.MethodGet, path+"/hooks?pagelen=100", nil, &page); err != nil {
			return false, err
		}
		for _, h := range page.Values {
			if h.URL == hookURL {
				return false, nil
			}
		}
		return true, c.api(ctx, provider, token, http.MethodPost, path+"/hooks",
			map[string]any{"description": "Keel: deploy on push", "url": hookURL, "active": true, "secret": secret, "events": []string{"repo:push"}}, nil)
	}
	var hooks []struct {
		URL string `json:"url"`
	}
	if err := c.api(ctx, provider, token, http.MethodGet, path+"/hooks?per_page=100", nil, &hooks); err != nil {
		return false, err
	}
	for _, h := range hooks {
		if h.URL == hookURL {
			return false, nil
		}
	}
	return true, c.api(ctx, provider, token, http.MethodPost, path+"/hooks",
		map[string]any{"url": hookURL, "token": secret, "push_events": true, "enable_ssl_verification": strings.HasPrefix(hookURL, "https://")}, nil)
}
