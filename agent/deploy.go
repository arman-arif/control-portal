package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/arman-arif/control-portal/protocol"
)

// githubKnownHosts pins GitHub's SSH host keys, as published at
// https://api.github.com/meta, so a deploy never trusts a key it is shown.
const githubKnownHosts = `github.com ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl
github.com ecdsa-sha2-nistp256 AAAAE2VjZHNhLXNoYTItbmlzdHAyNTYAAAAIbmlzdHAyNTYAAABBBEmKSENjQEezOmxkZMy7opKgwFB9nkt5YRrYMjNuG5N87uRgg6CLrbo5wAdT/y6v0mKV0U2w0WZ2YB/++Tpockg=
github.com ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAABgQCj7ndNxQowgcQnjshcLrqPEiiphnt+VTTvDP6mHBL9j1aNUkY4Ue1gvwnGLVlOhGeYrnZaMgRK6+PKCUXaDbC7qtbW8gIkhL7aGCsOr/C56SJMy/BCZfxd1nWzAOxSDPgVsmerOBYfNqltV9/hWCqBywINIR+5dIg6JTJ72pcEpEjcYgXkE2YEFXV1JHnsKgbLWNlhScqb2UmyRkQyytRLtL+38TGxkxCflmO+5Z8CSSNY7GidjMIZ7Q4zMjA2n1nGrlTDkzwDCsw+wqFPGQA179cnfGWOWRVruj16z6XyvxvjJwbz0wQZ75XK5tKSb7FNyeIEs4TT4jk+S4dhPeAUC5y+bDYirYgM4GC7uEnztnZyaVWQ7B381AK4Qdrwt51ZqExKbQpTUNn+EjqoTwvqNj4kqx5QUCI0ThS/YkOxJCXmPUWZbhjpCg56i+2aB6CmK2JGhn57K5mj0MNdBXA4/WnwH6XoPWJzK5Nyu2zB3nAZp+S5hpQs+p1vN1/wsjk=
`

// gitlabKnownHosts and bitbucketKnownHosts pin the SSH host keys of
// gitlab.com and bitbucket.org. They were scanned and checked against the
// fingerprints each publishes (docs.gitlab.com/user/gitlab_com and
// support.atlassian.com, "Configure SSH").
const gitlabKnownHosts = `gitlab.com ecdsa-sha2-nistp256 AAAAE2VjZHNhLXNoYTItbmlzdHAyNTYAAAAIbmlzdHAyNTYAAABBBFSMqzJeV9rUzU4kWitGjeR4PWSa29SPqJ1fVkhtj3Hw9xjLVXVYrU9QlYWrOLXBpQ6KWjbjTDTdDkoohFzgbEY=
gitlab.com ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIAfuCHKVTjquxvt6CM6tdG4SLp1Btn/nOeHHE5UOzRdf
gitlab.com ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAABAQCsj2bNKTBSpIYDEGk9KxsGh3mySTRgMtXL583qmBpzeQ+jqCMRgBqB98u3z++J1sKlXHWfM9dyhSevkMwSbhoR8XIq/U0tCNyokEi/ueaBMCvbcTHhO7FcwzY92WK4Yt0aGROY5qX2UKSeOvuP4D6TPqKF1onrSzH9bx9XUf2lEdWT/ia1NEKjunUqu1xOB/StKDHMoX4/OKyIzuS0q/T1zOATthvasJFoPrAjkohTyaDUz2LN5JoH839hViyEG82yB+MjcFV5MU3N1l1QL3cVUCh93xSaua1N85qivl+siMkPGbO5xR/En4iEY6K2XPASUEMaieWVNTRCtJ4S8H+9
`

const bitbucketKnownHosts = `bitbucket.org ecdsa-sha2-nistp256 AAAAE2VjZHNhLXNoYTItbmlzdHAyNTYAAAAIbmlzdHAyNTYAAABBBPIQmuzMBuKdWeF4+a2sjSSpBK0iqitSQ+5BM9KhpexuGt20JpTVM7u5BDZngncgrqDMbWdxMWWOGtZ9UgbqgZE=
bitbucket.org ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIIazEu89wgQZ4bqs3d63QSMzYVa0MuJ2e2gKTKqu+UUO
bitbucket.org ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAABgQDQeJzhupRu0u0cdegZIa8e86EG2qOCsIsD1Xw0xSeiPDlCr7kq97NLmMbpKTX6Esc30NuoqEEHCuc7yWtwp8dI76EEEB1VqY9QJq6vk+aySyboD5QF61I/1WeTwu+deCbgKMGbUijeXhtfbxSxm6JwGrXrhBdofTsbKRUsrN1WoNgUa8uqN1Vx6WAJw1JHPhglEGGHea6QICwJOAr/6mrui/oB7pkaWKHj3z7d1IC4KWLtY47elvjbaTlkN04Kc/5LFEirorGYVbt15kAUlqGM65pk6ZBxtaO3+30LVlORZkxOh+LKL/BvbZ/iRNhItLqNyieoQj/uh/7Iv4uyH/cV/0b4WDSd3DptigWq84lJubb9t/DnZlrJazxyDCulTmKdOR7vs9gMTo+uoIrPSb8ScTtvw65+odKAlBj59dhnVp9zd7QUojOpXlL62Aw56U4oO+FALuevvMjiWeavKhJqlR7i5n9srYcrNV7ttmDw7kf/97P5zauIhxcjX+xHv4M=
`

// knownHostsFor is what ssh may trust for a deploy: the pinned keys of the
// big hosts, or for any other host the keys the site's owner confirmed in the
// panel.
func knownHostsFor(d protocol.Deploy) (string, error) {
	switch host := protocol.RepoHost(d.RepoURL); host {
	case "github.com":
		return githubKnownHosts, nil
	case "gitlab.com":
		return gitlabKnownHosts, nil
	case "bitbucket.org":
		return bitbucketKnownHosts, nil
	default:
		if d.KnownHosts == "" {
			return "", fmt.Errorf("the host keys of %s were not confirmed; save the repository settings again", host)
		}
		return d.KnownHosts, nil
	}
}

// runAsUser runs a command as the site user, with only the environment
// given. The deploy script and git never run as root.
var runAsUser = func(ctx context.Context, out io.Writer, s protocol.Site, dir string, env []string, name string, args ...string) (string, error) {
	cmd, err := siteUserCommand(ctx, s, name, args...)
	if err != nil {
		return "", err
	}
	cmd.Dir = dir
	cmd.Env = env
	var stdout bytes.Buffer
	cmd.Stdout, cmd.Stderr = io.MultiWriter(out, &stdout), out
	cmd.WaitDelay = 10 * time.Second
	err = cmd.Run()
	return stdout.String(), err
}

// siteUserCommand prepares a command that runs as the site user in a process
// group of its own. When ctx ends (a job timeout) the whole group is killed,
// so nothing the command started, such as a build inside a deploy script,
// keeps running after the job is reported as stopped.
func siteUserCommand(ctx context.Context, s protocol.Site, name string, args ...string) (*exec.Cmd, error) {
	uid, gid, err := siteOwner(s)
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Credential: &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid)},
		Setpgid:    true,
	}
	cmd.Cancel = func() error { return killProcessGroup(cmd) }
	return cmd, nil
}

// killProcessGroup kills a command started with Setpgid and everything in
// its process group.
func killProcessGroup(cmd *exec.Cmd) error {
	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil && err != syscall.ESRCH {
		return err
	}
	return nil
}

func sshDir(s protocol.Site) string        { return s.HomeDir() + "/.ssh" }
func deployKeyPath(s protocol.Site) string { return sshDir(s) + "/id_ed25519" }
func knownHostsPath(s protocol.Site) string {
	return sshDir(s) + "/keel_known_hosts"
}

// phpShimDir holds a "php" that runs the given version, put first on the
// deploy script's PATH.
func phpShimDir(version string) string { return "/usr/local/lib/keel/php" + version }

// sitePath is the PATH for commands run as the site user: a PHP site's own
// PHP version, or a Python site's environment, comes first.
func sitePath(s protocol.Site) string {
	const path = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
	switch {
	case s.Kind() == protocol.SitePython:
		return s.VenvDir() + "/bin:" + path
	case s.PHPVersion != "":
		return phpShimDir(s.PHPVersion) + ":" + path
	}
	return path
}

// siteVars tells a site's commands about the site: its PHP, or the port its
// app must listen on.
func siteVars(s protocol.Site) []string {
	vars := []string{"KEEL_DOMAIN=" + s.Domain, "KEEL_SITE_DIR=" + s.Dir()}
	if s.PHPVersion != "" {
		vars = append(vars, "KEEL_PHP=/usr/bin/php"+s.PHPVersion)
	}
	if s.Port != 0 {
		vars = append(vars, "KEEL_PORT="+strconv.Itoa(s.Port))
	}
	if s.Kind() == protocol.SitePython {
		// Unbuffered, so output reaches the logs as it is written.
		vars = append(vars, "KEEL_VENV="+s.VenvDir(), "VIRTUAL_ENV="+s.VenvDir(), "PYTHONUNBUFFERED=1")
	}
	return vars
}

// userEnv is the whole environment for commands run as the site user.
func userEnv(s protocol.Site, extra ...string) []string {
	env := []string{
		"HOME=" + s.HomeDir(),
		"USER=" + s.SystemUser,
		"LOGNAME=" + s.SystemUser,
		"PATH=" + sitePath(s),
		"LANG=C.UTF-8",
		"NO_COLOR=1", // logs are read in a browser, not a terminal
		"GIT_TERMINAL_PROMPT=0",
		"GIT_SSH_COMMAND=ssh -i " + deployKeyPath(s) + " -o IdentitiesOnly=yes -o StrictHostKeyChecking=yes -o UserKnownHostsFile=" + knownHostsPath(s),
	}
	return append(append(env, siteVars(s)...), extra...)
}

// ensureOwnedDir makes a directory in the site user's home, owned by them.
func ensureOwnedDir(s protocol.Site, dir string, mode os.FileMode) error {
	uid, gid, err := siteOwner(s)
	if err != nil {
		return err
	}
	if err := os.Mkdir(rooted(dir), mode); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	if err := os.Lchown(rooted(dir), uid, gid); err != nil {
		return err
	}
	return os.Chmod(rooted(dir), mode)
}

func writeOwnedFile(s protocol.Site, path string, content []byte, mode os.FileMode) error {
	uid, gid, err := siteOwner(s)
	if err != nil {
		return err
	}
	if err := writeFileAtomic(rooted(path), content); err != nil {
		return err
	}
	if err := os.Lchown(rooted(path), uid, gid); err != nil {
		return err
	}
	return os.Chmod(rooted(path), mode)
}

// runDeployKey makes sure the site user has an SSH key and returns its public
// half.
func runDeployKey(ctx context.Context, send sendFunc, id string, s protocol.Site) protocol.JobResult {
	var pub string
	res := runSteps(ctx, send, id, []step{{title: "set up the deploy key of " + s.SystemUser, fn: func(ctx context.Context, out io.Writer) error {
		if _, err := lookupUser(s.SystemUser); err != nil {
			return fmt.Errorf("user %s does not exist; is the site set up?", s.SystemUser)
		}
		if err := ensureOwnedDir(s, sshDir(s), 0o700); err != nil {
			return err
		}
		if _, err := os.Stat(rooted(deployKeyPath(s))); errors.Is(err, fs.ErrNotExist) {
			if _, err := runAsUser(ctx, out, s, s.HomeDir(), userEnv(s), "ssh-keygen", "-q", "-t", "ed25519", "-N", "",
				"-C", protocol.DeployKeyComment+"-"+s.Domain, "-f", deployKeyPath(s)); err != nil {
				return fmt.Errorf("ssh-keygen: %w", err)
			}
			fmt.Fprintln(out, "created a new key")
		} else {
			fmt.Fprintln(out, "the key already exists")
		}
		b, err := os.ReadFile(rooted(deployKeyPath(s) + ".pub"))
		if err != nil {
			return err
		}
		pub = strings.TrimSpace(string(b))
		return nil
	}}})
	if res.OK {
		res.Result, _ = json.Marshal(protocol.DeployKeyResult{PublicKey: pub})
	}
	return res
}

// keelPlaceholder starts the index.php Keel puts in a new site.
const keelPlaceholder = "<?php\n// Placeholder from Keel."

func runDeploy(ctx context.Context, send sendFunc, id string, d protocol.Deploy) protocol.JobResult {
	ctx, cancel := context.WithTimeout(ctx, time.Duration(d.TimeoutMinutes)*time.Minute)
	defer cancel()
	s := d.Site
	var result protocol.DeployResult
	gitEnv := userEnv(s)
	if d.Token != "" {
		// In the environment rather than the URL or arguments, so it shows up
		// in neither the log nor the process list. Only git gets it.
		auth := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + d.Token))
		gitEnv = append(gitEnv, "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.https://github.com/.extraheader",
			"GIT_CONFIG_VALUE_0=AUTHORIZATION: basic "+auth)
	}
	git := func(ctx context.Context, out io.Writer, args ...string) (string, error) {
		stdout, err := runAsUser(ctx, out, s, s.Dir(), gitEnv, "git", args...)
		if err != nil {
			return stdout, fmt.Errorf("git %s: %w", args[0], err)
		}
		return stdout, nil
	}
	steps := []step{
		{title: "check the site", fn: func(ctx context.Context, out io.Writer) error {
			if _, err := lookupUser(s.SystemUser); err != nil {
				return fmt.Errorf("user %s does not exist; is the site set up?", s.SystemUser)
			}
			if info, err := os.Stat(rooted(s.Dir())); err != nil || !info.IsDir() {
				return fmt.Errorf("%s does not exist; is the site set up?", s.Dir())
			}
			if _, err := exec.LookPath("git"); err != nil {
				fmt.Fprintln(out, "installing git")
				install := aptInstall("git")
				return runCommand(ctx, out, install.args[0], install.args[1:]...)
			}
			return nil
		}},
	}
	if protocol.RepoUsesSSH(d.RepoURL) {
		steps = append(steps, step{title: "prepare SSH for " + protocol.RepoHost(d.RepoURL), fn: func(ctx context.Context, out io.Writer) error {
			if _, err := os.Stat(rooted(deployKeyPath(s))); err != nil {
				return errors.New("the site has no deploy key yet; save the repository settings to create one")
			}
			hosts, err := knownHostsFor(d)
			if err != nil {
				return err
			}
			return writeOwnedFile(s, knownHostsPath(s), []byte(hosts), 0o644)
		}})
	}
	steps = append(steps,
		step{title: "get " + d.Branch + " from " + d.RepoURL, fn: func(ctx context.Context, out io.Writer) error {
			if _, err := os.Stat(rooted(s.Dir() + "/.git")); errors.Is(err, fs.ErrNotExist) {
				if _, err := git(ctx, out, "init", "--quiet"); err != nil {
					return err
				}
				if _, err := git(ctx, out, "remote", "add", "origin", d.RepoURL); err != nil {
					return err
				}
			} else if _, err := git(ctx, out, "remote", "set-url", "origin", d.RepoURL); err != nil {
				return err
			}
			if _, err := git(ctx, out, "fetch", "--prune", "origin", "+refs/heads/"+d.Branch+":refs/remotes/origin/"+d.Branch); err != nil {
				return err
			}
			// The placeholder would otherwise shadow a repository without index.php.
			index := s.Root() + "/index.php"
			if b, err := os.ReadFile(rooted(index)); err == nil && bytes.HasPrefix(b, []byte(keelPlaceholder)) {
				if err := os.Remove(rooted(index)); err != nil {
					return err
				}
				fmt.Fprintln(out, "removed Keel's placeholder index.php")
			}
			if _, err := git(ctx, out, "checkout", "--quiet", "--force", "-B", d.Branch, "refs/remotes/origin/"+d.Branch); err != nil {
				return err
			}
			head, err := git(ctx, io.Discard, "log", "-1", "--format=%H%n%s")
			if err != nil {
				return err
			}
			commit, message, _ := strings.Cut(strings.TrimSpace(head), "\n")
			result = protocol.DeployResult{Commit: commit, Message: message}
			fmt.Fprintf(out, "checked out %s: %s\n", shortSHA(commit), message)
			return nil
		}},
		step{title: "run the deploy script", fn: func(ctx context.Context, out io.Writer) error {
			if strings.TrimSpace(d.Script) == "" {
				fmt.Fprintln(out, "the deploy script is empty")
				return nil
			}
			if s.PHPVersion != "" {
				if err := ensurePHPShim(s.PHPVersion); err != nil {
					return err
				}
			}
			if err := ensureOwnedDir(s, s.HomeDir()+"/.keel", 0o700); err != nil {
				return err
			}
			script := s.HomeDir() + "/.keel/deploy.sh"
			if err := writeOwnedFile(s, script, []byte(d.Script), 0o700); err != nil {
				return err
			}
			env := userEnv(s, "KEEL_BRANCH="+d.Branch, "KEEL_COMMIT="+result.Commit)
			if _, err := runAsUser(ctx, out, s, s.Dir(), env, "bash", "-e", script); err != nil {
				var exit *exec.ExitError
				if errors.As(err, &exit) {
					return fmt.Errorf("the deploy script failed with status %d", exit.ExitCode())
				}
				return err
			}
			return nil
		}},
	)
	if d.RestartWorker > 0 {
		steps = append(steps, step{title: "restart the app", fn: func(ctx context.Context, out io.Writer) error {
			return restartAfterDeploy(ctx, out, s, d.RestartWorker)
		}})
	}
	res := runSteps(ctx, send, id, steps)
	if result.Commit != "" {
		res.Result, _ = json.Marshal(result)
	}
	return res
}

// restartAfterDeploy restarts the site's app process so it runs the new
// code. An app Supervisor doesn't know (stopped or deleted since the deploy
// was queued) is left alone.
func restartAfterDeploy(ctx context.Context, out io.Writer, s protocol.Site, worker int64) error {
	if !haveSupervisor() {
		fmt.Fprintln(out, "Supervisor is not installed, so there is no app to restart")
		return nil
	}
	name := protocol.WorkerProgram(s.SystemUser, worker)
	res, err := supervisorctl(ctx, "restart", name+":*")
	io.WriteString(out, res)
	if strings.Contains(res, "no such") {
		fmt.Fprintln(out, "the app is not running under Supervisor, so nothing was restarted")
		return nil
	}
	if err != nil || strings.Contains(res, "ERROR") {
		return errors.New("the new code is in place, but the app did not restart: " + firstLineOf(res))
	}
	return nil
}

// ensurePHPShim makes /usr/local/lib/keel/phpX.Y/php run that PHP version.
func ensurePHPShim(version string) error {
	dir := rooted(phpShimDir(version))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	link := dir + "/php"
	if dest, err := os.Readlink(link); err == nil && dest == "/usr/bin/php"+version {
		return nil
	}
	removeIfExists(link)
	return os.Symlink("/usr/bin/php"+version, link)
}

func shortSHA(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}
