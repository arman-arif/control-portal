package protocol

import (
	"reflect"
	"strings"
	"testing"
)

func TestParseUFWRule(t *testing.T) {
	for raw, want := range map[string]FirewallRule{
		"allow 22/tcp": {Action: "allow", Direction: "in", From: "any", To: "any", Port: "22", Proto: "tcp"},
		"allow from 10.0.3.0/24 to any port 3306 proto tcp comment 'db lan'": {
			Action: "allow", Direction: "in", From: "10.0.3.0/24", To: "any", Port: "3306", Proto: "tcp", Comment: "db lan"},
		"limit 2222/tcp":     {Action: "limit", Direction: "in", From: "any", To: "any", Port: "2222", Proto: "tcp"},
		"deny 8000:8100/udp": {Action: "deny", Direction: "in", From: "any", To: "any", Port: "8000:8100", Proto: "udp"},
		"allow OpenSSH":      {Action: "allow", Direction: "in", From: "any", To: "any", Proto: "any", App: "OpenSSH"},
		"reject out 25":      {Action: "reject", Direction: "out", From: "any", To: "any", Port: "25", Proto: "any"},
		"allow in on eth0 to any port 9000": {
			Action: "allow", Direction: "in", Interface: "eth0", From: "any", To: "any", Port: "9000", Proto: "any"},
		"allow 'Nginx Full'":                 {Action: "allow", Direction: "in", From: "any", To: "any", Proto: "any", App: "Nginx Full"},
		"allow 80 comment 'web'":             {Action: "allow", Direction: "in", From: "any", To: "any", Port: "80", Proto: "any", Comment: "web"},
		"deny from 1.2.3.4 port 53 to any":   {Action: "deny", Direction: "in", From: "1.2.3.4", FromPort: "53", To: "any", Proto: "any"},
		"route allow in on eth1 out on eth2": {},
		"something odd":                      {},
	} {
		got := ParseUFWRule(raw)
		want.Raw = raw
		want.Parsed = want.Action != ""
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s:\n got %+v\nwant %+v", raw, got, want)
		}
	}
}

func TestFirewallSpec(t *testing.T) {
	s := FirewallSpec{Action: "allow", Direction: "in", Port: "3306", Proto: "tcp", From: "10.0.3.7/24", Comment: "db lan"}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	if s.From != "10.0.3.0/24" {
		t.Errorf("from not normalised: %s", s.From)
	}
	args := strings.Join(s.Args(), " ")
	if args != "allow in proto tcp from 10.0.3.0/24 to any port 3306 comment db lan" {
		t.Errorf("args %q", args)
	}
	// What ufw lists back for it reads as the same rule.
	r := ParseUFWRule("allow from 10.0.3.0/24 to any port 3306 proto tcp comment 'db lan'")
	if r.Port != s.Port || r.From != s.From || r.Proto != s.Proto || r.Comment != s.Comment {
		t.Errorf("round trip %+v", r)
	}
	for _, bad := range []FirewallSpec{
		{Action: "drop", Direction: "in", Port: "22", Proto: "tcp"},
		{Action: "allow", Direction: "sideways", Port: "22", Proto: "tcp"},
		{Action: "limit", Direction: "out", Port: "22", Proto: "tcp"},
		{Action: "allow", Direction: "in", Port: "0", Proto: "tcp"},
		{Action: "allow", Direction: "in", Port: "65536", Proto: "tcp"},
		{Action: "allow", Direction: "in", Port: "100:90", Proto: "tcp"},
		{Action: "allow", Direction: "in", Port: "80,443", Proto: "any"},
		{Action: "allow", Direction: "in", Port: "22; rm", Proto: "tcp"},
		{Action: "allow", Direction: "in", Port: "22", Proto: "icmp"},
		{Action: "allow", Direction: "in", Port: "22", Proto: "tcp", From: "example.com"},
		{Action: "allow", Direction: "in", Port: "22", Proto: "tcp", Comment: "it's"},
		{Action: "allow", Direction: "in", Port: "1,2,3,4,5,6,7,8,9,10,11,12,13,14,15,16", Proto: "tcp"},
	} {
		if bad.Validate() == nil {
			t.Errorf("%+v passed", bad)
		}
	}
}

func TestSSHGuard(t *testing.T) {
	rules := func(raws ...string) []FirewallRule {
		var out []FirewallRule
		for _, r := range raws {
			out = append(out, ParseUFWRule(r))
		}
		return out
	}
	for _, c := range []struct {
		rules    []FirewallRule
		incoming string
		ports    []int
		ok       bool
	}{
		{rules("allow 22/tcp"), "deny", []int{22}, true},
		{rules("limit 22/tcp"), "deny", []int{22}, true},
		{rules("allow OpenSSH"), "deny", []int{22}, true},
		{rules("allow from 203.0.113.9 to any port 22 proto tcp"), "deny", []int{22}, true},
		{rules("allow 20:30/tcp"), "deny", []int{22}, true},
		{rules("allow 80,443/tcp"), "deny", []int{22}, false},
		{rules("allow 22/udp"), "deny", []int{22}, false},
		{rules("allow out 22/tcp"), "deny", []int{22}, false},
		{rules(), "allow", []int{22}, true},
		{rules(), "deny", []int{22}, false},
		{rules(), "deny", nil, true},
		{rules("allow 22/tcp", "deny 22/tcp"), "deny", []int{22}, false},
		{rules("allow 22/tcp", "deny from 198.51.100.0/24 to any port 22"), "deny", []int{22}, true},
		{rules("deny 22"), "allow", []int{22}, false},
		{rules("allow 22/tcp"), "deny", []int{22, 2222}, false},
		{rules("allow 2222/tcp"), "deny", []int{2222}, true},
	} {
		got := SSHGuard(c.rules, c.incoming, c.ports)
		if (got == "") != c.ok {
			var raws []string
			for _, r := range c.rules {
				raws = append(raws, r.Raw)
			}
			t.Errorf("%q %s %v: %q", raws, c.incoming, c.ports, got)
		}
	}
}

func TestFirewallChangeValidate(t *testing.T) {
	for _, ok := range []FirewallChange{
		{Op: FirewallEnable}, {Op: FirewallDisable}, {Op: FirewallDefault, Policy: "deny"},
		{Op: FirewallDelete, Raw: "allow 22/tcp"},
		{Op: FirewallAdd, Rule: &FirewallSpec{Action: "allow", Direction: "in", Port: "80", Proto: "tcp"}},
	} {
		if err := ok.Validate(); err != nil {
			t.Errorf("%+v: %v", ok, err)
		}
	}
	for _, bad := range []FirewallChange{
		{Op: "reset"}, {Op: FirewallDefault, Policy: "drop"}, {Op: FirewallDelete}, {Op: FirewallDelete, Raw: "a\nb"}, {Op: FirewallAdd},
	} {
		if bad.Validate() == nil {
			t.Errorf("%+v passed", bad)
		}
	}
}
