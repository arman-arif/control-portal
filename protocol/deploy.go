package protocol

import (
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// Deploy actions.
const (
	// ActionSiteDeployKey makes sure the site user has an SSH key and returns
	// its public half as a DeployKeyResult. Params: Site.
	ActionSiteDeployKey = "site.deploykey"
	// ActionSiteDeploy checks out the branch in the site folder and runs the
	// deploy script, returning a DeployResult. Params: Deploy.
	ActionSiteDeploy = "site.deploy"
)

const (
	MaxDeployScript       = 64 << 10
	DefaultDeployTimeout  = 60 // minutes
	MaxDeployTimeout      = 180
	DeployKeyComment      = "keel"
	GitHubSSHPrefix       = "git@github.com:"
	GitHubHTTPSPrefix     = "https://github.com/"
	maxRepoPartLen        = 100
	DefaultDeployBranch   = "main"
	DefaultDeployScriptV1 = `# Runs as the site user in the site folder, after the new code is checked out.
# Any failing command stops the deploy. "php" is this site's PHP version.

if [ -f composer.json ]; then
    php /usr/bin/composer install --no-dev --no-interaction --prefer-dist --optimize-autoloader
fi

if [ -f artisan ]; then
    php artisan migrate --force
    php artisan optimize
fi
`
)

// DefaultDeployScript is what a site of the given type runs after a checkout
// until its owner writes their own.
func DefaultDeployScript(siteType string) string {
	if siteType == "" || siteType == SitePHP {
		return DefaultDeployScriptV1
	}
	switch siteType {
	case SiteNode:
		return DefaultNodeDeployScript
	case SitePython:
		return DefaultPythonDeployScript
	}
	return `# Runs as the site user in the site folder, after the new code is checked out.
# Any failing command stops the deploy. Add your install and build commands here.
`
}

// DefaultPythonDeployScript installs requirements.txt into the site's
// environment, making the environment first if it is missing.
const DefaultPythonDeployScript = `# Runs as the site user in the site folder, after the new code is checked out.
# Any failing command stops the deploy. Keel restarts the app afterwards.
# "python" and "pip" are the site's own environment, $KEEL_VENV.

if [ ! -x "$KEEL_VENV/bin/python" ]; then
    /usr/bin/python3 -m venv "$KEEL_VENV"
fi

if [ -f requirements.txt ]; then
    pip install --no-input -r requirements.txt
fi

# For Django, uncomment:
# python manage.py migrate --noinput
# python manage.py collectstatic --noinput
`

// DefaultNodeDeployScript installs what package.json asks for and runs its
// build script, if it has one.
const DefaultNodeDeployScript = `# Runs as the site user in the site folder, after the new code is checked out.
# Any failing command stops the deploy. Keel restarts the app afterwards.

if [ -f package-lock.json ]; then
    npm ci
elif [ -f package.json ]; then
    npm install
fi

if [ -f package.json ]; then
    npm run build --if-present
fi
`

// Deploy is the params of a site.deploy job.
type Deploy struct {
	Site           Site   `json:"site"`
	RepoURL        string `json:"repo_url"`
	Branch         string `json:"branch"`
	Script         string `json:"script"`
	TimeoutMinutes int    `json:"timeout_minutes"`
	// Token, for an https repository, is a short-lived GitHub App token that
	// can read it. The panel adds it when the job is sent and never stores it.
	Token string `json:"token,omitempty"`
	// KnownHosts, for an SSH repository on a host whose keys the agent
	// doesn't carry, are the host keys the site's owner confirmed.
	KnownHosts string `json:"known_hosts,omitempty"`
	// RestartWorker is the site's app process, restarted after the script
	// so the new code runs. Zero when there is none.
	RestartWorker int64 `json:"restart_worker,omitempty"`
}

type DeployResult struct {
	Commit  string `json:"commit"`
	Message string `json:"message"`
}

type DeployKeyResult struct {
	PublicKey string `json:"public_key"`
}

var repoPart = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)

// Git hosts Keel knows: their SSH host keys are pinned in the agent, and each
// has its own webhook format.
const (
	HostGitHub    = "github.com"
	HostGitLab    = "gitlab.com"
	HostBitbucket = "bitbucket.org"
)

// PinnedHost reports whether the agent carries a host's SSH keys. For any
// other host, the site's owner confirms the keys in the panel.
func PinnedHost(host string) bool {
	return host == HostGitHub || host == HostGitLab || host == HostBitbucket
}

// maxRepoDepth allows GitLab's nested groups: group/subgroup/.../project.
const maxRepoDepth = 8

// NormalizeRepoURL accepts a repository as git@host:owner/repo or
// https://host/owner/repo, with or without .git, and owner/repo alone for
// GitHub. On GitLab, also self-hosted, the path may have more parts. SSH
// uses the site's deploy key; https works only for public repositories. It
// returns the URL to clone.
func NormalizeRepoURL(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	host, path, https := HostGitHub, s, false
	switch {
	case strings.HasPrefix(s, "git@"):
		var ok bool
		if host, path, ok = strings.Cut(strings.TrimPrefix(s, "git@"), ":"); !ok {
			return "", fmt.Errorf("%q is not a repository like git@host:owner/repo.git", raw)
		}
	case strings.HasPrefix(s, "https://"):
		https = true
		host, path, _ = strings.Cut(strings.TrimPrefix(s, "https://"), "/")
	case strings.Contains(s, ":") || strings.HasPrefix(s, "/"):
		return "", errors.New("give the repository as git@host:owner/repo.git or https://host/owner/repo")
	}
	if ValidateDomain(host) != nil {
		return "", fmt.Errorf("%q is not a git host name", host)
	}
	path = strings.TrimSuffix(strings.TrimSuffix(path, "/"), ".git")
	parts := strings.Split(path, "/")
	if len(parts) < 2 || len(parts) > maxRepoDepth || (len(parts) != 2 && (host == HostGitHub || host == HostBitbucket)) {
		return "", fmt.Errorf("%q is not a repository like owner/repo", raw)
	}
	for _, p := range parts {
		if !repoPart.MatchString(p) || len(p) > maxRepoPartLen || p == "." || p == ".." || strings.HasPrefix(p, "-") {
			return "", fmt.Errorf("%q is not a repository like owner/repo", raw)
		}
	}
	if https {
		return "https://" + host + "/" + path + ".git", nil
	}
	return "git@" + host + ":" + path + ".git", nil
}

// RepoUsesSSH reports whether a normalized repository URL needs the deploy key.
func RepoUsesSSH(url string) bool { return strings.HasPrefix(url, "git@") }

// RepoHost is the host of a normalized repository URL.
func RepoHost(url string) string {
	if rest, ok := strings.CutPrefix(url, "git@"); ok {
		host, _, _ := strings.Cut(rest, ":")
		return host
	}
	host, _, _ := strings.Cut(strings.TrimPrefix(url, "https://"), "/")
	return host
}

// Host keys: lines of a known_hosts file, "host type key".
const MaxHostKeys = 8

var (
	hostKeyTypes = []string{"ssh-ed25519", "ecdsa-sha2-nistp256", "ecdsa-sha2-nistp384", "ecdsa-sha2-nistp521", "ssh-rsa"}
	hostKeyData  = regexp.MustCompile(`^[A-Za-z0-9+/]{40,1000}={0,2}$`)
)

// HostKey is one SSH host key, with the fingerprint people compare.
type HostKey struct {
	Type        string `json:"type"`
	Fingerprint string `json:"fingerprint"` // as ssh-keygen -l prints it: SHA256:...
	Line        string `json:"line"`        // the known_hosts line
}

// ParseHostKeys reads known_hosts lines for host, as ssh-keyscan prints
// them, skipping comments. Anything else in the text is an error, so nothing
// unexpected reaches a known_hosts file.
func ParseHostKeys(host, text string) ([]HostKey, error) {
	keys := []HostKey{}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Fields(line)
		if len(f) != 3 || f[0] != host || !slices.Contains(hostKeyTypes, f[1]) || !hostKeyData.MatchString(f[2]) {
			return nil, fmt.Errorf("not a host key line for %s", host)
		}
		raw, err := base64.StdEncoding.DecodeString(f[2])
		if err != nil {
			return nil, fmt.Errorf("not a host key line for %s", host)
		}
		sum := sha256.Sum256(raw)
		k := HostKey{Type: f[1], Fingerprint: "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:]), Line: strings.Join(f, " ")}
		if !slices.ContainsFunc(keys, func(o HostKey) bool { return o.Line == k.Line }) {
			keys = append(keys, k)
		}
	}
	if len(keys) > MaxHostKeys {
		return nil, errors.New("too many host keys")
	}
	return keys, nil
}

// KnownHostsText is the known_hosts file for keys.
func KnownHostsText(keys []HostKey) string {
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(k.Line + "\n")
	}
	return b.String()
}

// ActionHostKeyScan asks a server for the SSH host keys a git host shows it.
// Direct; params: HostKeyScan; result: []HostKey.
const ActionHostKeyScan = "site.hostkeys"

type HostKeyScan struct {
	Host string `json:"host"`
}

func (p HostKeyScan) Validate() error { return ValidateDomain(p.Host) }

var branchPattern = regexp.MustCompile(`^[A-Za-z0-9._/-]{1,100}$`)

// ValidateBranch accepts the branch names git allows, minus a few odd ones.
func ValidateBranch(b string) error {
	if !branchPattern.MatchString(b) || strings.HasPrefix(b, "-") || strings.HasPrefix(b, "/") || strings.HasSuffix(b, "/") ||
		strings.HasSuffix(b, ".") || strings.HasSuffix(b, ".lock") || strings.Contains(b, "..") || strings.Contains(b, "//") ||
		strings.Contains(b, "/.") || strings.HasPrefix(b, ".") {
		return fmt.Errorf("%q is not a valid branch name", b)
	}
	return nil
}

func (d Deploy) Validate() error {
	if err := d.Site.Validate(); err != nil {
		return err
	}
	if url, err := NormalizeRepoURL(d.RepoURL); err != nil {
		return err
	} else if url != d.RepoURL {
		return fmt.Errorf("repository URL %q is not normalized", d.RepoURL)
	}
	if err := ValidateBranch(d.Branch); err != nil {
		return err
	}
	if len(d.Script) > MaxDeployScript {
		return fmt.Errorf("the deploy script is longer than %d KB", MaxDeployScript>>10)
	}
	if d.TimeoutMinutes < 1 || d.TimeoutMinutes > MaxDeployTimeout {
		return fmt.Errorf("the deploy timeout must be 1 to %d minutes", MaxDeployTimeout)
	}
	host := RepoHost(d.RepoURL)
	switch {
	case d.KnownHosts == "":
		if RepoUsesSSH(d.RepoURL) && !PinnedHost(host) {
			return fmt.Errorf("the host keys of %s were not confirmed", host)
		}
	case !RepoUsesSSH(d.RepoURL) || PinnedHost(host):
		return errors.New("host keys go only with an SSH repository on a host Keel has no keys for")
	default:
		if keys, err := ParseHostKeys(host, d.KnownHosts); err != nil {
			return err
		} else if len(keys) == 0 || KnownHostsText(keys) != d.KnownHosts {
			return errors.New("the host keys are not in the form Keel wrote them")
		}
	}
	if d.Token != "" && (RepoUsesSSH(d.RepoURL) || host != HostGitHub || !tokenPattern.MatchString(d.Token)) {
		return errors.New("a GitHub token goes only with an https repository, and must be letters, digits and underscores")
	}
	return nil
}

var tokenPattern = regexp.MustCompile(`^[A-Za-z0-9_]{1,255}$`)
