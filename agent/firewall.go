package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/arman-arif/control-portal/protocol"
)

// The firewall is UFW, driven through its command line. These are
// variables so tests can stand in for the real commands.
var (
	ufwInstalled = func() bool {
		_, err := exec.LookPath("ufw")
		return err == nil
	}
	runUFW = func(ctx context.Context, args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, "ufw", args...)
		cmd.Env = []string{rootPath, "LANG=C", "LC_ALL=C"}
		out, err := cmd.CombinedOutput()
		if err != nil {
			return string(out), fmt.Errorf("ufw %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
		}
		return string(out), nil
	}
	// sshPorts are the ports sshd listens on: none without sshd, and 22 if
	// sshd is there but can't report its settings.
	sshPorts = func(ctx context.Context) []int {
		if _, err := os.Stat("/usr/sbin/sshd"); err != nil {
			return nil
		}
		out, err := exec.CommandContext(ctx, "/usr/sbin/sshd", "-T").Output()
		if err != nil {
			return []int{22}
		}
		ports := parseSSHDPorts(string(out))
		if len(ports) == 0 {
			return []int{22}
		}
		return ports
	}
	ufwDefaultsFile = "/etc/default/ufw"
)

func parseSSHDPorts(out string) []int {
	var ports []int
	for _, line := range strings.Split(out, "\n") {
		if v, ok := strings.CutPrefix(line, "port "); ok {
			if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && !slices.Contains(ports, n) {
				ports = append(ports, n)
			}
		}
	}
	return ports
}

// readFirewall reports UFW's state and every rule it holds.
func readFirewall(ctx context.Context) (protocol.FirewallStatus, error) {
	st := protocol.FirewallStatus{Rules: []protocol.FirewallRule{}, SSHPorts: sshPorts(ctx)}
	if !ufwInstalled() {
		return st, nil
	}
	st.Installed = true
	out, err := runUFW(ctx, "status", "verbose")
	if err != nil {
		return st, err
	}
	st.Active = strings.Contains(out, "Status: active")
	st.Incoming, st.Outgoing = parseUFWDefaults(out)
	if st.Incoming == "" {
		// An inactive UFW doesn't print its defaults; they are in its
		// settings file.
		st.Incoming, st.Outgoing = readUFWDefaultsFile()
	}
	added, err := runUFW(ctx, "show", "added")
	if err != nil {
		return st, err
	}
	for _, line := range strings.Split(added, "\n") {
		if raw, ok := strings.CutPrefix(strings.TrimSpace(line), "ufw "); ok {
			st.Rules = append(st.Rules, protocol.ParseUFWRule(raw))
		}
	}
	return st, nil
}

// parseUFWDefaults reads "Default: deny (incoming), allow (outgoing), ...".
func parseUFWDefaults(status string) (incoming, outgoing string) {
	for _, line := range strings.Split(status, "\n") {
		rest, ok := strings.CutPrefix(line, "Default: ")
		if !ok {
			continue
		}
		for _, part := range strings.Split(rest, ",") {
			policy, which, _ := strings.Cut(strings.TrimSpace(part), " ")
			switch which {
			case "(incoming)":
				incoming = policy
			case "(outgoing)":
				outgoing = policy
			}
		}
	}
	return incoming, outgoing
}

func readUFWDefaultsFile() (incoming, outgoing string) {
	incoming, outgoing = "deny", "allow"
	f, err := os.Open(ufwDefaultsFile)
	if err != nil {
		return incoming, outgoing
	}
	defer f.Close()
	policy := map[string]string{"DROP": "deny", "ACCEPT": "allow", "REJECT": "reject"}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		k, v, ok := strings.Cut(strings.TrimSpace(sc.Text()), "=")
		if !ok {
			continue
		}
		p, known := policy[strings.Trim(v, `"`)]
		switch {
		case !known:
		case k == "DEFAULT_INPUT_POLICY":
			incoming = p
		case k == "DEFAULT_OUTPUT_POLICY":
			outgoing = p
		}
	}
	return incoming, outgoing
}

// runFirewallJob reads UFW or makes one change to it, and answers with the
// state afterwards. A change that would close SSH while the firewall is on
// is refused here, where the real SSH port is known.
func runFirewallJob(ctx context.Context, job protocol.Job) protocol.JobResult {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	if job.Action == protocol.ActionFirewallChange {
		var c protocol.FirewallChange
		if err := json.Unmarshal(job.Params, &c); err != nil {
			return protocol.JobResult{Error: "malformed params"}
		}
		if err := c.Validate(); err != nil {
			return protocol.JobResult{Error: err.Error()}
		}
		if err := changeFirewall(ctx, c); err != nil {
			return protocol.JobResult{Error: err.Error()}
		}
	}
	st, err := readFirewall(ctx)
	if err != nil {
		return protocol.JobResult{Error: err.Error()}
	}
	result, _ := json.Marshal(st)
	return protocol.JobResult{OK: true, Result: result}
}

func changeFirewall(ctx context.Context, c protocol.FirewallChange) error {
	st, err := readFirewall(ctx)
	if err != nil {
		return err
	}
	if !st.Installed {
		return fmt.Errorf("UFW is not installed")
	}
	// worse reports a change that would close SSH where it is open now.
	worse := func(rules []protocol.FirewallRule, incoming string) error {
		if !st.Active || protocol.SSHGuard(st.Rules, st.Incoming, st.SSHPorts) != "" {
			return nil
		}
		if why := protocol.SSHGuard(rules, incoming, st.SSHPorts); why != "" {
			return fmt.Errorf("%s", why)
		}
		return nil
	}
	switch c.Op {
	case protocol.FirewallAdd:
		args := c.Rule.Args()
		rule := protocol.ParseUFWRule(strings.Join(args, " "))
		for _, p := range st.SSHPorts {
			if rule.BlocksPort(p) {
				return fmt.Errorf("this would close SSH (port %d); deny or reject it only from a given address", p)
			}
		}
		_, err := runUFW(ctx, args...)
		return err
	case protocol.FirewallDelete:
		i := slices.IndexFunc(st.Rules, func(r protocol.FirewallRule) bool { return r.Raw == c.Raw })
		if i < 0 {
			return fmt.Errorf("the rule %q is no longer there; reload the list", c.Raw)
		}
		if err := worse(slices.Delete(slices.Clone(st.Rules), i, i+1), st.Incoming); err != nil {
			return err
		}
		args, err := protocol.SplitUFWRule(c.Raw)
		if err != nil {
			return err
		}
		_, err = runUFW(ctx, append([]string{"--force", "delete"}, args...)...)
		return err
	case protocol.FirewallDefault:
		if err := worse(st.Rules, c.Policy); err != nil {
			return err
		}
		_, err := runUFW(ctx, "default", c.Policy, "incoming")
		return err
	case protocol.FirewallEnable:
		for _, p := range st.SSHPorts {
			for _, r := range st.Rules {
				if r.BlocksPort(p) {
					return fmt.Errorf("rule %q denies SSH (port %d) from anywhere; delete it before turning the firewall on", r.Raw, p)
				}
			}
			if protocol.SSHGuard(st.Rules, st.Incoming, []int{p}) != "" {
				if _, err := runUFW(ctx, "allow", "in", "proto", "tcp", "from", "any", "to", "any", "port", strconv.Itoa(p), "comment", "SSH (added by Keel)"); err != nil {
					return err
				}
			}
		}
		_, err := runUFW(ctx, "--force", "enable")
		return err
	case protocol.FirewallDisable:
		_, err := runUFW(ctx, "disable")
		return err
	}
	return fmt.Errorf("unknown firewall change %q", c.Op)
}

func firewallInstallSteps() []step {
	update := cmdStep("apt-get", "update")
	update.args = append(append([]string{"apt-get"}, aptOptions[:2]...), "update")
	return []step{phpRepoStep(false), update, aptInstall("ufw")}
}
