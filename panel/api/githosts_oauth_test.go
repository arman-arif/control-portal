package api

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/arman-arif/control-portal/panel/githost"
	"github.com/arman-arif/control-portal/protocol"
)

// fakeGitHosts plays gitlab.com and Bitbucket: OAuth, repository lists,
// deploy keys and webhooks. Tokens it hands out are numbered, and it
// accepts only the newest.
type fakeGitHosts struct {
	mu        sync.Mutex
	issued    int
	tokenCall []url.Values // forms posted to the token endpoints
	basicAuth []string
	keys      map[string][]map[string]any // by "provider path"
	hooks     map[string][]map[string]any
	expiresIn int
}

func (f *fakeGitHosts) current() string { return fmt.Sprintf("access-%d", f.issued) }

func (f *fakeGitHosts) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	path := r.URL.EscapedPath()
	reply := func(v any) { json.NewEncoder(w).Encode(v) }
	if path == "/oauth/token" || path == "/site/oauth2/access_token" {
		r.ParseForm()
		f.tokenCall = append(f.tokenCall, r.PostForm)
		user, _, _ := r.BasicAuth()
		f.basicAuth = append(f.basicAuth, user)
		switch r.PostForm.Get("grant_type") {
		case "authorization_code":
			if r.PostForm.Get("code") != "good-code" {
				http.Error(w, `{"error":"invalid_grant"}`, 400)
				return
			}
		case "refresh_token":
			if r.PostForm.Get("refresh_token") != fmt.Sprintf("refresh-%d", f.issued) {
				http.Error(w, `{"error":"invalid_grant"}`, 400)
				return
			}
		}
		f.issued++
		reply(map[string]any{"access_token": f.current(), "refresh_token": fmt.Sprintf("refresh-%d", f.issued), "expires_in": f.expiresIn})
		return
	}
	if r.Header.Get("Authorization") != "Bearer "+f.current() {
		http.Error(w, `{"message":"401 Unauthorized"}`, 401)
		return
	}
	var body map[string]any
	if r.Method == "POST" {
		b, _ := io.ReadAll(r.Body)
		json.Unmarshal(b, &body)
	}
	gitlab := strings.HasPrefix(path, "/api/v4/")
	list := func(store map[string][]map[string]any) {
		if r.Method == "POST" {
			store[path] = append(store[path], body)
			w.WriteHeader(201)
			reply(body)
		} else if gitlab {
			reply(store[path])
		} else {
			reply(map[string]any{"values": store[path]})
		}
	}
	switch {
	case path == "/api/v4/user":
		reply(map[string]string{"username": "ariful"})
	case path == "/2.0/user":
		reply(map[string]string{"username": "ariful-bb"})
	case path == "/api/v4/projects":
		if r.URL.Query().Get("min_access_level") != "40" || r.URL.Query().Get("membership") != "true" {
			http.Error(w, "bad query", 400)
			return
		}
		reply([]map[string]any{{"path_with_namespace": "acme/team/shop", "default_branch": "main", "visibility": "private"},
			{"path_with_namespace": "acme/docs", "default_branch": "trunk", "visibility": "public"}})
	case path == "/2.0/repositories":
		if r.URL.Query().Get("role") != "admin" {
			http.Error(w, "bad query", 400)
			return
		}
		reply(map[string]any{"values": []map[string]any{{"full_name": "acme/shop", "is_private": true, "mainbranch": map[string]string{"name": "master"}}}})
	case strings.HasSuffix(path, "/deploy_keys") || strings.HasSuffix(path, "/deploy-keys"):
		list(f.keys)
	case strings.HasSuffix(path, "/hooks"):
		list(f.hooks)
	default:
		http.Error(w, "not found: "+path, 404)
	}
}

func TestGitHostConnections(t *testing.T) {
	fake := &fakeGitHosts{keys: map[string][]map[string]any{}, hooks: map[string][]map[string]any{}, expiresIn: 7200}
	hosts := httptest.NewServer(fake)
	defer hosts.Close()
	srv, _ := newTestAPI(t, func(cfg *Config) {
		cfg.GitHosts = &githost.Client{GitLabURL: hosts.URL, BitbucketWeb: hosts.URL, BitbucketAPI: hosts.URL, HTTP: http.DefaultClient}
	})
	c := newClient(t, srv.URL)
	c.do("POST", "/api/auth/signup", credentials{"owner@example.com", "password123"}, nil)
	c.http.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	// follow GETs a path with the session and returns where it redirects.
	follow := func(path string) string {
		t.Helper()
		req, _ := http.NewRequest("GET", srv.URL+path, nil)
		resp, err := c.http.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.Header.Get("Location")
	}
	appSecret := strings.Repeat("s3Kr", 8)

	var views []gitHostView
	c.do("GET", "/api/git-hosts", nil, &views)
	if len(views) != 2 || views[0].Provider != "gitlab" || views[0].Configured || !strings.HasSuffix(views[0].CallbackURL, "/api/git-hosts/gitlab/callback") {
		t.Fatalf("views %+v", views)
	}
	if code := c.do("POST", "/api/git-hosts/gitlab/connect", nil, nil); code != 409 {
		t.Fatalf("connect before the application = %d", code)
	}
	if code := c.do("PUT", "/api/git-hosts/gitea", map[string]string{"client_id": "abcdefgh", "client_secret": appSecret}, nil); code != 404 {
		t.Fatalf("unknown provider = %d", code)
	}
	if code := c.do("PUT", "/api/git-hosts/gitlab", map[string]string{"client_id": "x y", "client_secret": appSecret}, nil); code != 400 {
		t.Fatalf("bad client id = %d", code)
	}
	if code := c.do("GET", "/api/git-hosts/gitlab/repositories", nil, nil); code != 409 {
		t.Fatalf("repositories before connecting = %d", code)
	}

	for _, p := range []struct{ provider, user, clientID string }{{"gitlab", "ariful", "gitlab-app-id"}, {"bitbucket", "ariful-bb", "bitbucket-key"}} {
		base := "/api/git-hosts/" + p.provider
		if code := c.do("PUT", base, map[string]string{"client_id": p.clientID, "client_secret": appSecret}, nil); code != 204 {
			t.Fatalf("%s: save application = %d", p.provider, code)
		}
		var start struct{ URL string }
		if code := c.do("POST", base+"/connect", nil, &start); code != 200 {
			t.Fatalf("%s: connect = %d", p.provider, code)
		}
		u, _ := url.Parse(start.URL)
		state := u.Query().Get("state")
		if !strings.HasPrefix(start.URL, hosts.URL) || u.Query().Get("client_id") != p.clientID || u.Query().Get("response_type") != "code" || len(state) < 30 {
			t.Fatalf("%s: authorize URL %s", p.provider, start.URL)
		}
		if p.provider == "gitlab" && (u.Path != "/oauth/authorize" || u.Query().Get("scope") != "api" || !strings.HasSuffix(u.Query().Get("redirect_uri"), base+"/callback")) {
			t.Fatalf("gitlab authorize URL %s", start.URL)
		}
		if p.provider == "bitbucket" && u.Path != "/site/oauth2/authorize" {
			t.Fatalf("bitbucket authorize URL %s", start.URL)
		}
		// A callback with another state, or a state used twice, connects nothing.
		calls := len(fake.tokenCall)
		if loc := follow(base + "/callback?code=good-code&state=" + strings.Repeat("a", 43)); !strings.Contains(loc, "git_error=") {
			t.Fatalf("%s: forged state went to %s", p.provider, loc)
		}
		if len(fake.tokenCall) != calls {
			t.Fatalf("%s: a forged callback reached the token endpoint", p.provider)
		}
		// The forged attempt didn't use up the real state.
		if loc := follow(base + "/callback?code=good-code&state=" + state); loc != "/settings?git="+p.provider {
			t.Fatalf("%s: callback went to %s", p.provider, loc)
		}
		if loc := follow(base + "/callback?code=good-code&state=" + state); !strings.Contains(loc, "git_error=") {
			t.Fatalf("%s: a replayed callback went to %s", p.provider, loc)
		}
		form := fake.tokenCall[len(fake.tokenCall)-1]
		if p.provider == "gitlab" && (form.Get("client_id") != p.clientID || form.Get("client_secret") != appSecret || form.Get("redirect_uri") == "") {
			t.Fatalf("gitlab token request %v", form)
		}
		if p.provider == "bitbucket" && (fake.basicAuth[len(fake.basicAuth)-1] != p.clientID || form.Get("client_secret") != "") {
			t.Fatalf("bitbucket token request %v, basic %q", form, fake.basicAuth)
		}
		c.do("GET", "/api/git-hosts", nil, &views)
		for _, v := range views {
			if v.Provider == p.provider && (!v.Connected || v.Username != p.user || v.ClientID != p.clientID) {
				t.Fatalf("%s: view %+v", p.provider, v)
			}
		}
		// Bitbucket's fake only knows the newest token, so reconnect GitLab's later.
		var repos []githost.Repo
		if code := c.do("GET", base+"/repositories", nil, &repos); code != 200 || len(repos) == 0 {
			t.Fatalf("%s: repositories = %d %+v", p.provider, code, repos)
		}
		if p.provider == "gitlab" && (repos[0] != githost.Repo{FullName: "acme/team/shop", SSHURL: "git@gitlab.com:acme/team/shop.git", DefaultBranch: "main", Private: true} || repos[1].Private) {
			t.Fatalf("gitlab repositories %+v", repos)
		}
		if p.provider == "bitbucket" && (repos[0] != githost.Repo{FullName: "acme/shop", SSHURL: "git@bitbucket.org:acme/shop.git", DefaultBranch: "master", Private: true}) {
			t.Fatalf("bitbucket repositories %+v", repos)
		}
	}

	// A site connects its repository: key and webhook are added once.
	var created struct {
		Server  serverView  `json:"server"`
		Install installInfo `json:"install"`
	}
	c.do("POST", "/api/servers", map[string]string{"name": "Web 1"}, &created)
	token := created.Install.Command[strings.LastIndex(created.Install.Command, " ")+1:]
	_, agentSecret := registerAgent(t, srv.URL, token)
	agent := connectAgent(t, srv.URL, agentSecret)
	var res siteResponse
	c.do("POST", fmt.Sprintf("/api/servers/%d/sites", created.Server.ID), map[string]any{"domain": "example.com", "php_version": "8.3"}, &res)
	id, _ := agent.readJob(t)
	agent.send(t, protocol.TypeJobResult, id, protocol.JobResult{OK: true})
	site := fmt.Sprintf("/api/sites/%d", res.Site.ID)
	if code := c.do("POST", site+"/repository/connect", nil, nil); code != 409 {
		t.Fatalf("connect without a repository = %d", code)
	}
	c.do("PUT", site+"/repository", map[string]any{"repo_url": "git@bitbucket.org:acme/shop"}, nil)
	if code := c.do("POST", site+"/repository/connect", nil, nil); code != 409 {
		t.Fatalf("connect before the deploy key = %d", code)
	}
	key := "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIExampleExampleExampleExampleExampleExample keel-example.com"
	keyResult, _ := json.Marshal(protocol.DeployKeyResult{PublicKey: key})
	id, _ = agent.readJob(t)
	agent.send(t, protocol.TypeJobResult, id, protocol.JobResult{OK: true, Result: keyResult})
	var v siteView
	eventually(t, func() bool { c.do("GET", site, nil, &v); return v.DeployKey == key })
	var secret struct{ Secret string }
	c.do("GET", site+"/webhook-secret", nil, &secret)

	var done struct {
		KeyAdded     bool `json:"key_added"`
		WebhookAdded bool `json:"webhook_added"`
	}
	if code := c.do("POST", site+"/repository/connect", nil, &done); code != 200 || !done.KeyAdded || !done.WebhookAdded {
		t.Fatalf("connect = %d %+v", code, done)
	}
	keys, hooks := fake.keys["/2.0/repositories/acme/shop/deploy-keys"], fake.hooks["/2.0/repositories/acme/shop/hooks"]
	if len(keys) != 1 || keys[0]["key"] != key || keys[0]["label"] != "Keel: example.com" {
		t.Fatalf("bitbucket keys %+v", keys)
	}
	if len(hooks) != 1 || hooks[0]["url"] != v.WebhookURL || hooks[0]["secret"] != secret.Secret || fmt.Sprint(hooks[0]["events"]) != "[repo:push]" || hooks[0]["active"] != true {
		t.Fatalf("bitbucket hooks %+v", hooks)
	}
	if code := c.do("POST", site+"/repository/connect", nil, &done); code != 200 || done.KeyAdded || done.WebhookAdded || len(fake.keys["/2.0/repositories/acme/shop/deploy-keys"]) != 1 {
		t.Fatalf("second connect = %d %+v", code, done)
	}
	// What history keeps has neither the key nor the secret.
	var detail struct {
		Jobs []struct {
			Action string          `json:"action"`
			Params json.RawMessage `json:"params"`
		} `json:"jobs"`
	}
	c.do("GET", site, nil, &detail)
	found := false
	for _, j := range detail.Jobs {
		if j.Action == "site.repo.connect" {
			found = true
			if strings.Contains(string(j.Params), secret.Secret) || strings.Contains(string(j.Params), "AAAAC3") || !strings.Contains(string(j.Params), "acme/shop") {
				t.Fatalf("history params %s", j.Params)
			}
		}
	}
	if !found {
		t.Fatalf("no history entry: %+v", detail.Jobs)
	}

	// GitLab, with a nested group, after its token ran out: Keel refreshes it.
	c.do("PUT", "/api/git-hosts/gitlab", map[string]string{"client_id": "gitlab-app-id", "client_secret": appSecret}, nil)
	fake.mu.Lock()
	fake.expiresIn = 30 // already inside the refresh margin
	fake.mu.Unlock()
	var start struct{ URL string }
	c.do("POST", "/api/git-hosts/gitlab/connect", nil, &start)
	u, _ := url.Parse(start.URL)
	follow("/api/git-hosts/gitlab/callback?code=good-code&state=" + u.Query().Get("state"))
	c.do("PUT", site+"/repository", map[string]any{"repo_url": "git@gitlab.com:acme/team/shop"}, &v)
	refreshes := len(fake.tokenCall)
	if code := c.do("POST", site+"/repository/connect", nil, &done); code != 200 || !done.KeyAdded || !done.WebhookAdded {
		t.Fatalf("gitlab connect = %d %+v", code, done)
	}
	if len(fake.tokenCall) != refreshes+1 || fake.tokenCall[refreshes].Get("grant_type") != "refresh_token" {
		t.Fatalf("token calls %v", fake.tokenCall[refreshes:])
	}
	keys, hooks = fake.keys["/api/v4/projects/acme%2Fteam%2Fshop/deploy_keys"], fake.hooks["/api/v4/projects/acme%2Fteam%2Fshop/hooks"]
	if len(keys) != 1 || keys[0]["key"] != key || keys[0]["can_push"] != false {
		t.Fatalf("gitlab keys %+v (have %v)", keys, fake.keys)
	}
	if len(hooks) != 1 || hooks[0]["url"] != v.WebhookURL || hooks[0]["token"] != secret.Secret || hooks[0]["push_events"] != true {
		t.Fatalf("gitlab hooks %+v", hooks)
	}

	// Other hosts and https addresses are not for this.
	c.do("PUT", site+"/repository", map[string]any{"repo_url": "https://gitlab.com/acme/docs"}, nil)
	if code := c.do("POST", site+"/repository/connect", nil, nil); code != 400 {
		t.Fatalf("https repository = %d", code)
	}
	c.do("PUT", site+"/repository", map[string]any{"repo_url": "acme/shop"}, nil)
	if code := c.do("POST", site+"/repository/connect", nil, nil); code != 400 {
		t.Fatalf("GitHub repository = %d", code)
	}
	// A withdrawn approval shows as not connected, not as an error forever.
	fake.mu.Lock()
	fake.issued += 5 // every token Keel holds is now stale
	fake.mu.Unlock()
	if code := c.do("GET", "/api/git-hosts/gitlab/repositories", nil, nil); code != 409 {
		t.Fatalf("after the approval was withdrawn = %d", code)
	}
	c.do("GET", "/api/git-hosts", nil, &views)
	if views[0].Connected || !views[0].Configured {
		t.Fatalf("gitlab view %+v", views[0])
	}
	if code := c.do("DELETE", "/api/git-hosts/bitbucket", nil, nil); code != 204 {
		t.Fatalf("delete = %d", code)
	}
	c.do("GET", "/api/git-hosts", nil, &views)
	if views[1].Configured {
		t.Fatalf("bitbucket view %+v", views[1])
	}
}
