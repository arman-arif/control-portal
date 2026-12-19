package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/arman-arif/control-portal/protocol"
)

// fakeUFW keeps rules the way ufw lists them, answering the commands the
// agent runs.
type fakeUFW struct {
	active   bool
	incoming string
	rules    []string
	ran      []string
}

func (f *fakeUFW) run(ctx context.Context, args ...string) (string, error) {
	f.ran = append(f.ran, strings.Join(args, " "))
	quote := func(args []string) string {
		for i, a := range args {
			if i > 0 && args[i-1] == "comment" {
				args[i] = "'" + a + "'"
			}
		}
		return strings.Join(args, " ")
	}
	switch {
	case slices.Equal(args, []string{"status", "verbose"}):
		if !f.active {
			return "Status: inactive\n", nil
		}
		return fmt.Sprintf("Status: active\nLogging: on (low)\nDefault: %s (incoming), allow (outgoing), deny (routed)\n", f.incoming), nil
	case slices.Equal(args, []string{"show", "added"}):
		out := "Added user rules (see 'ufw status' for running firewall):\n"
		if len(f.rules) == 0 {
			return out + "(None)\n", nil
		}
		for _, r := range f.rules {
			out += "ufw " + r + "\n"
		}
		return out, nil
	case slices.Equal(args, []string{"--force", "enable"}):
		f.active = true
	case slices.Equal(args, []string{"disable"}):
		f.active = false
	case len(args) == 3 && args[0] == "default":
		f.incoming = args[1]
	case len(args) > 2 && args[0] == "--force" && args[1] == "delete":
		raw := quote(slices.Clone(args[2:]))
		i := slices.Index(f.rules, raw)
		if i < 0 {
			return "", fmt.Errorf("no rule %q", raw)
		}
		f.rules = slices.Delete(f.rules, i, i+1)
	default:
		// An added rule; ufw lists Keel's "from any ... port" form back
		// in its own order, which the fake doesn't need to copy.
		f.rules = append(f.rules, quote(slices.Clone(args)))
	}
	return "", nil
}

func useFakeUFW(t *testing.T, f *fakeUFW, ports []int) {
	t.Helper()
	oldRun, oldInstalled, oldPorts, oldFile := runUFW, ufwInstalled, sshPorts, ufwDefaultsFile
	t.Cleanup(func() { runUFW, ufwInstalled, sshPorts, ufwDefaultsFile = oldRun, oldInstalled, oldPorts, oldFile })
	runUFW = f.run
	ufwInstalled = func() bool { return true }
	sshPorts = func(context.Context) []int { return ports }
	ufwDefaultsFile = filepath.Join(t.TempDir(), "ufw")
	os.WriteFile(ufwDefaultsFile, []byte("IPV6=yes\nDEFAULT_INPUT_POLICY=\"DROP\"\nDEFAULT_OUTPUT_POLICY=\"ACCEPT\"\n"), 0o644)
}

func firewallChange(t *testing.T, c protocol.FirewallChange) protocol.JobResult {
	t.Helper()
	raw, _ := json.Marshal(c)
	return runFirewallJob(t.Context(), protocol.Job{Action: protocol.ActionFirewallChange, Params: raw})
}

func TestFirewallStatus(t *testing.T) {
	f := &fakeUFW{rules: []string{"allow 22/tcp", "allow from 10.0.3.0/24 to any port 3306 proto tcp comment 'db lan'"}}
	useFakeUFW(t, f, []int{22})
	res := runFirewallJob(t.Context(), protocol.Job{Action: protocol.ActionFirewallStatus})
	if !res.OK {
		t.Fatal(res.Error)
	}
	var st protocol.FirewallStatus
	json.Unmarshal(res.Result, &st)
	if !st.Installed || st.Active || st.Incoming != "deny" || st.Outgoing != "allow" || len(st.Rules) != 2 || st.Rules[1].Comment != "db lan" {
		t.Fatalf("inactive status %+v", st)
	}
	f.active, f.incoming = true, "reject"
	json.Unmarshal(runFirewallJob(t.Context(), protocol.Job{Action: protocol.ActionFirewallStatus}).Result, &st)
	if !st.Active || st.Incoming != "reject" {
		t.Fatalf("active status %+v", st)
	}

	ufwInstalled = func() bool { return false }
	json.Unmarshal(runFirewallJob(t.Context(), protocol.Job{Action: protocol.ActionFirewallStatus}).Result, &st)
	if st.Installed || len(st.Rules) != 0 {
		t.Fatalf("not installed %+v", st)
	}
	if res := firewallChange(t, protocol.FirewallChange{Op: protocol.FirewallEnable}); res.OK {
		t.Fatal("enabled a missing UFW")
	}
}

func TestFirewallSSHGuard(t *testing.T) {
	f := &fakeUFW{incoming: "deny"}
	useFakeUFW(t, f, []int{2222})

	// Turning the firewall on first opens the SSH port.
	if res := firewallChange(t, protocol.FirewallChange{Op: protocol.FirewallEnable}); !res.OK {
		t.Fatal(res.Error)
	}
	if !f.active || len(f.rules) != 1 || !strings.Contains(f.rules[0], "port 2222") || !strings.Contains(f.rules[0], "'SSH (added by Keel)'") {
		t.Fatalf("after enable: active=%v rules=%q", f.active, f.rules)
	}
	sshRule := f.rules[0]

	// Denying SSH from anywhere is refused; from one address it's fine.
	add := func(spec protocol.FirewallSpec) protocol.JobResult {
		return firewallChange(t, protocol.FirewallChange{Op: protocol.FirewallAdd, Rule: &spec})
	}
	if res := add(protocol.FirewallSpec{Action: "deny", Direction: "in", Port: "2222", Proto: "tcp"}); res.OK || !strings.Contains(res.Error, "close SSH") {
		t.Fatalf("deny SSH = %+v", res)
	}
	if res := add(protocol.FirewallSpec{Action: "reject", Direction: "in", Port: "2000:3000", Proto: "any"}); res.OK {
		t.Fatal("reject of a range holding SSH passed")
	}
	if res := add(protocol.FirewallSpec{Action: "deny", Direction: "in", Port: "2222", Proto: "tcp", From: "198.51.100.7"}); !res.OK {
		t.Fatal(res.Error)
	}
	if res := add(protocol.FirewallSpec{Action: "allow", Direction: "in", Port: "80,443", Proto: "tcp", Comment: "web"}); !res.OK {
		t.Fatal(res.Error)
	}

	// The last rule allowing SSH can't go while the firewall is on.
	del := func(raw string) protocol.JobResult {
		return firewallChange(t, protocol.FirewallChange{Op: protocol.FirewallDelete, Raw: raw})
	}
	if res := del(sshRule); res.OK || !strings.Contains(res.Error, "keep a rule") {
		t.Fatalf("delete SSH rule = %+v", res)
	}
	if res := del("allow 9999/tcp"); res.OK || !strings.Contains(res.Error, "no longer there") {
		t.Fatalf("delete unknown = %+v", res)
	}
	// Other rules go; the answer is the new state.
	res := del("allow in proto tcp from any to any port 80,443 comment 'web'")
	if !res.OK {
		t.Fatal(res.Error)
	}
	var st protocol.FirewallStatus
	json.Unmarshal(res.Result, &st)
	if len(st.Rules) != 2 || !st.Active {
		t.Fatalf("after delete %+v", st)
	}

	// With incoming allowed by default, SSH needs no rule; tightening the
	// policy again then needs one.
	if res := firewallChange(t, protocol.FirewallChange{Op: protocol.FirewallDefault, Policy: "allow"}); !res.OK {
		t.Fatal(res.Error)
	}
	if res := del(sshRule); !res.OK {
		t.Fatalf("delete SSH rule with incoming allowed: %s", res.Error)
	}
	if res := firewallChange(t, protocol.FirewallChange{Op: protocol.FirewallDefault, Policy: "deny"}); res.OK {
		t.Fatal("deny by default without an SSH rule passed")
	}

	// With the firewall off, rules change freely; turning it on puts SSH
	// back.
	if res := firewallChange(t, protocol.FirewallChange{Op: protocol.FirewallDisable}); !res.OK || f.active {
		t.Fatalf("disable = %+v", res)
	}
	f.incoming = "deny"
	if res := firewallChange(t, protocol.FirewallChange{Op: protocol.FirewallEnable}); !res.OK {
		t.Fatal(res.Error)
	}
	if !slices.ContainsFunc(f.rules, func(r string) bool { return strings.Contains(r, "port 2222") && strings.HasPrefix(r, "allow") }) {
		t.Fatalf("SSH not reopened: %q", f.rules)
	}

	// A hand-made rule denying SSH keeps the firewall off until it goes.
	f.active = false
	f.rules = append(f.rules, "deny 2222")
	if res := firewallChange(t, protocol.FirewallChange{Op: protocol.FirewallEnable}); res.OK || f.active {
		t.Fatalf("enable with SSH denied = %+v", res)
	}
}

func TestParseSSHDPorts(t *testing.T) {
	got := parseSSHDPorts("port 22\naddressfamily any\nlistenaddress [::]:22\nport 2222\nport 22\n")
	if !slices.Equal(got, []int{22, 2222}) {
		t.Fatalf("%v", got)
	}
}
