package api

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/arman-arif/control-portal/protocol"
)

func postTo(t *testing.T, url string, headers map[string]string, body []byte) (int, string) {
	t.Helper()
	req, _ := http.NewRequest("POST", url, bytes.NewReader(body))
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var buf bytes.Buffer
	buf.ReadFrom(resp.Body)
	return resp.StatusCode, buf.String()
}

func TestGitLabAndBitbucket(t *testing.T) {
	srv := newTestServer(t)
	c := newClient(t, srv.URL)
	c.do("POST", "/api/auth/signup", credentials{"owner@example.com", "password123"}, nil)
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
	// nextJob answers the agent's next job with reply and returns it.
	nextJob := func(reply protocol.JobResult) protocol.Job {
		t.Helper()
		id, job := agent.readJob(t)
		agent.send(t, protocol.TypeJobResult, id, reply)
		return job
	}

	// gitlab.com: keys are built in, the webhook is GitLab's.
	var v siteView
	if code := c.do("PUT", site+"/repository", map[string]any{"repo_url": "git@gitlab.com:acme/team/shop"}, &v); code != 200 {
		t.Fatalf("gitlab repository = %d", code)
	}
	if v.RepoURL != "git@gitlab.com:acme/team/shop.git" || v.RepoProvider != "gitlab" || v.RepoHost != "gitlab.com" || len(v.RepoHostKeys) != 0 ||
		!strings.HasSuffix(v.WebhookURL, fmt.Sprintf("/api/hooks/gitlab/%d", v.ID)) {
		t.Fatalf("site = %+v", v)
	}
	key := "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIExampleExampleExampleExampleExampleExample keel-example.com"
	keyResult, _ := json.Marshal(protocol.DeployKeyResult{PublicKey: key})
	if job := nextJob(protocol.JobResult{OK: true, Result: keyResult}); job.Action != protocol.ActionSiteDeployKey {
		t.Fatalf("job %+v", job)
	}
	eventually(t, func() bool { c.do("GET", site, nil, &v); return v.DeployKey == key })
	if code := c.do("PUT", site+"/repository", map[string]any{"repo_url": "https://gitlab.com/acme/shop", "installation_id": 5}, nil); code != 400 {
		t.Fatalf("GitHub App with a GitLab repository = %d", code)
	}
	if code := c.do("POST", site+"/repository/host-keys", map[string]any{"repo_url": "git@gitlab.com:acme/shop"}, nil); code != 400 {
		t.Fatalf("scanning a pinned host = %d", code)
	}
	var secret struct{ Secret string }
	c.do("GET", site+"/webhook-secret", nil, &secret)

	gitlabHook := fmt.Sprintf("%s/api/hooks/gitlab/%d", srv.URL, res.Site.ID)
	sha := strings.Repeat("b", 40)
	push := []byte(`{"ref":"refs/heads/main","after":"` + sha + `","checkout_sha":"` + sha + `","commits":[{"id":"old","message":"Earlier"},{"id":"` + sha + `","message":"Fix cart\n\nDetails"}]}`)
	if code, _ := postTo(t, gitlabHook, map[string]string{"X-Gitlab-Event": "Push Hook", "X-Gitlab-Token": strings.Repeat("x", 12)}, push); code != 401 {
		t.Fatalf("wrong token = %d", code)
	}
	if code, _ := postTo(t, gitlabHook, map[string]string{"X-Gitlab-Event": "Push Hook"}, push); code != 401 {
		t.Fatalf("no token = %d", code)
	}
	ok := map[string]string{"X-Gitlab-Event": "Push Hook", "X-Gitlab-Token": secret.Secret}
	for name, ignored := range map[string]struct {
		headers map[string]string
		body    string
	}{
		"tag event":      {map[string]string{"X-Gitlab-Event": "Tag Push Hook", "X-Gitlab-Token": secret.Secret}, string(push)},
		"other branch":   {ok, `{"ref":"refs/heads/dev","after":"` + sha + `"}`},
		"tag ref":        {ok, `{"ref":"refs/tags/main","after":"` + sha + `"}`},
		"branch deleted": {ok, `{"ref":"refs/heads/main","after":"` + strings.Repeat("0", 40) + `"}`},
	} {
		if code, body := postTo(t, gitlabHook, ignored.headers, []byte(ignored.body)); code != 202 || !strings.Contains(body, "ignored") {
			t.Fatalf("%s = %d %s", name, code, body)
		}
	}
	if code, body := postTo(t, gitlabHook, ok, push); code != 202 || !strings.Contains(body, "deploying") {
		t.Fatalf("gitlab push = %d %s", code, body)
	}
	var d protocol.Deploy
	job := nextJob(protocol.JobResult{OK: true})
	json.Unmarshal(job.Params, &d)
	if job.Action != protocol.ActionSiteDeploy || d.RepoURL != "git@gitlab.com:acme/team/shop.git" || d.KnownHosts != "" || d.Validate() != nil {
		t.Fatalf("deploy %+v", d)
	}
	var list []struct {
		Trigger       string `json:"trigger"`
		CommitSHA     string `json:"commit_sha"`
		CommitMessage string `json:"commit_message"`
	}
	c.do("GET", site+"/deployments", nil, &list)
	if len(list) != 1 || list[0].Trigger != "push" || list[0].CommitSHA != sha || list[0].CommitMessage != "Fix cart" {
		t.Fatalf("deployments %+v", list)
	}
	// The secret that opens the GitLab hook is not a signature for the others.
	if code, _ := postTo(t, fmt.Sprintf("%s/api/hooks/bitbucket/%d", srv.URL, res.Site.ID), map[string]string{"X-Event-Key": "repo:push", "X-Hub-Signature": secret.Secret}, push); code != 401 {
		t.Fatalf("token as a Bitbucket signature = %d", code)
	}

	// Bitbucket: signed bodies, several branches in one push.
	if code := c.do("PUT", site+"/repository", map[string]any{"repo_url": "git@bitbucket.org:acme/shop", "branch": "release"}, &v); code != 200 ||
		v.RepoProvider != "bitbucket" || !strings.HasSuffix(v.WebhookURL, fmt.Sprintf("/api/hooks/bitbucket/%d", v.ID)) {
		t.Fatalf("bitbucket repository = %d, %+v", code, v)
	}
	bbHook := fmt.Sprintf("%s/api/hooks/bitbucket/%d", srv.URL, res.Site.ID)
	change := func(branch, hash string) string {
		return `{"new":{"type":"branch","name":"` + branch + `","target":{"hash":"` + hash + `","message":"Ship it\n"}}}`
	}
	bbPush := []byte(`{"push":{"changes":[` + change("main", "aaa") + `,` + change("release", strings.Repeat("c", 40)) + `]}}`)
	if code, _ := postTo(t, bbHook, map[string]string{"X-Event-Key": "repo:push"}, bbPush); code != 401 {
		t.Fatalf("unsigned = %d", code)
	}
	if code, _ := postTo(t, bbHook, map[string]string{"X-Event-Key": "repo:push", "X-Hub-Signature": sign(strings.Repeat("x", 12), bbPush)}, bbPush); code != 401 {
		t.Fatalf("wrong signature = %d", code)
	}
	other := []byte(`{"push":{"changes":[` + change("main", "aaa") + `,{"new":{"type":"tag","name":"release","target":{"hash":"x"}}}]}}`)
	if code, body := postTo(t, bbHook, map[string]string{"X-Event-Key": "repo:push", "X-Hub-Signature": sign(secret.Secret, other)}, other); code != 202 || !strings.Contains(body, "ignored") {
		t.Fatalf("other branches = %d %s", code, body)
	}
	gone := []byte(`{"push":{"changes":[{"new":null,"old":{"type":"branch","name":"release","target":{"hash":"x"}}}]}}`)
	if code, body := postTo(t, bbHook, map[string]string{"X-Event-Key": "repo:push", "X-Hub-Signature": sign(secret.Secret, gone)}, gone); code != 202 || !strings.Contains(body, "deleted") {
		t.Fatalf("deleted branch = %d %s", code, body)
	}
	if code, body := postTo(t, bbHook, map[string]string{"X-Event-Key": "repo:updated", "X-Hub-Signature": sign(secret.Secret, bbPush)}, bbPush); code != 202 || !strings.Contains(body, "ignored") {
		t.Fatalf("other event = %d %s", code, body)
	}
	if code, body := postTo(t, bbHook, map[string]string{"X-Event-Key": "repo:push", "X-Hub-Signature": sign(secret.Secret, bbPush)}, bbPush); code != 202 || !strings.Contains(body, "deploying") {
		t.Fatalf("bitbucket push = %d %s", code, body)
	}
	json.Unmarshal(nextJob(protocol.JobResult{OK: true}).Params, &d)
	if d.RepoURL != "git@bitbucket.org:acme/shop.git" || d.Branch != "release" {
		t.Fatalf("deploy %+v", d)
	}
	c.do("GET", site+"/deployments", nil, &list)
	if len(list) != 2 || list[0].CommitSHA != strings.Repeat("c", 40) || list[0].CommitMessage != "Ship it" {
		t.Fatalf("deployments %+v", list)
	}

	// A self-hosted GitLab: its host keys must be confirmed first.
	own := map[string]any{"repo_url": "git@git.example.com:ops/infra/app", "branch": "main"}
	var refused struct{ Code, Host string }
	if code := c.do("PUT", site+"/repository", own, &refused); code != 409 || refused.Code != "host_keys_needed" || refused.Host != "git.example.com" {
		t.Fatalf("unconfirmed host = %d %+v", code, refused)
	}
	if c.do("GET", site, nil, &v); v.RepoHost != "bitbucket.org" {
		t.Fatalf("a refused change was saved: %+v", v)
	}
	line := "git.example.com ssh-ed25519 " + base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{9}, 51))
	scanResult, _ := protocol.ParseHostKeys("git.example.com", line)
	raw, _ := json.Marshal(scanResult)
	scanned := make(chan protocol.Job, 1)
	go func() { scanned <- nextJob(protocol.JobResult{OK: true, Result: raw}) }()
	var scan struct {
		Host string
		Keys []protocol.HostKey
	}
	if code := c.do("POST", site+"/repository/host-keys", own, &scan); code != 200 || scan.Host != "git.example.com" || len(scan.Keys) != 1 ||
		scan.Keys[0].Line != line || !strings.HasPrefix(scan.Keys[0].Fingerprint, "SHA256:") {
		t.Fatalf("scan = %d %+v", code, scan)
	}
	var asked protocol.HostKeyScan
	if job := <-scanned; job.Action != protocol.ActionHostKeyScan || json.Unmarshal(job.Params, &asked) != nil || asked.Host != "git.example.com" {
		t.Fatalf("scan job %+v", job)
	}
	for name, keys := range map[string][]string{
		"another host's keys": {strings.Replace(line, "git.example.com", "evil.example.com", 1)},
		"not a key":           {"git.example.com ssh-ed25519 hello"},
		"an option":           {"@cert-authority " + line},
	} {
		if code := c.do("PUT", site+"/repository", map[string]any{"repo_url": own["repo_url"], "host_keys": keys}, nil); code != 400 {
			t.Fatalf("%s = %d", name, code)
		}
	}
	if code := c.do("PUT", site+"/repository", map[string]any{"repo_url": own["repo_url"], "host_keys": []string{line}}, &v); code != 200 {
		t.Fatalf("confirmed host = %d", code)
	}
	if v.RepoProvider != "gitlab" || v.RepoHost != "git.example.com" || len(v.RepoHostKeys) != 1 || v.RepoHostKeys[0].Fingerprint != scan.Keys[0].Fingerprint ||
		!strings.HasSuffix(v.WebhookURL, fmt.Sprintf("/api/hooks/gitlab/%d", v.ID)) {
		t.Fatalf("site = %+v", v)
	}
	// Changing only the branch keeps the confirmed keys.
	if code := c.do("PUT", site+"/repository", map[string]any{"repo_url": own["repo_url"], "branch": "live"}, &v); code != 200 || len(v.RepoHostKeys) != 1 {
		t.Fatalf("branch change = %d %+v", code, v)
	}
	if code := c.do("POST", site+"/deploy", nil, nil); code != 202 {
		t.Fatalf("deploy = %d", code)
	}
	json.Unmarshal(nextJob(protocol.JobResult{OK: true}).Params, &d)
	if d.KnownHosts != line+"\n" || d.Branch != "live" || d.Validate() != nil {
		t.Fatalf("deploy %+v: %v", d, d.Validate())
	}
	// Another host needs its own confirmation; keys never carry over.
	if code := c.do("PUT", site+"/repository", map[string]any{"repo_url": "git@code.example.org:ops/app"}, nil); code != 409 {
		t.Fatalf("a second unknown host = %d", code)
	}
	// An https repository on any host needs none.
	if code := c.do("PUT", site+"/repository", map[string]any{"repo_url": "https://git.example.com/ops/app"}, &v); code != 200 || len(v.RepoHostKeys) != 0 {
		t.Fatalf("https = %d %+v", code, v)
	}
}
