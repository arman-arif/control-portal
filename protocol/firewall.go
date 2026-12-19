package protocol

import (
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
)

// Firewall actions. Keel owns all of UFW: it lists every rule, including
// ones made by hand, and may delete any of them, but never lets the server
// be closed to SSH.
const (
	ActionFirewallStatus  = "firewall.status"  // direct; result: FirewallStatus
	ActionFirewallChange  = "firewall.change"  // direct; params: FirewallChange; result: FirewallStatus
	ActionFirewallInstall = "firewall.install" // queued: apt-get install ufw
)

// IsFirewallAction reports whether action is answered directly by the
// firewall code.
func IsFirewallAction(action string) bool {
	return action == ActionFirewallStatus || action == ActionFirewallChange
}

type FirewallStatus struct {
	Installed bool           `json:"installed"`
	Active    bool           `json:"active"`
	Incoming  string         `json:"incoming"` // default policy: allow, deny or reject
	Outgoing  string         `json:"outgoing"`
	Rules     []FirewallRule `json:"rules"`
	// SSHPorts are the ports sshd listens on; none when there is no sshd.
	SSHPorts []int `json:"ssh_ports"`
}

// FirewallRule is a rule as `ufw show added` lists it. Raw is the rule
// without the leading "ufw", and is what deletes it. The other fields are
// filled in when Keel can read the rule; Parsed is false otherwise.
type FirewallRule struct {
	Raw       string `json:"raw"`
	Parsed    bool   `json:"parsed"`
	Route     bool   `json:"route,omitempty"`
	Action    string `json:"action"`
	Direction string `json:"direction"`
	Interface string `json:"interface,omitempty"`
	From      string `json:"from"`
	FromPort  string `json:"from_port,omitempty"`
	To        string `json:"to"`
	Port      string `json:"port"`
	Proto     string `json:"proto"`
	App       string `json:"app,omitempty"`
	Comment   string `json:"comment,omitempty"`
}

// Firewall change operations.
const (
	FirewallAdd     = "add"
	FirewallDelete  = "delete"
	FirewallEnable  = "enable"
	FirewallDisable = "disable"
	FirewallDefault = "default" // incoming policy
)

type FirewallChange struct {
	Op     string        `json:"op"`
	Rule   *FirewallSpec `json:"rule,omitempty"`   // add
	Raw    string        `json:"raw,omitempty"`    // delete: the rule exactly as listed
	Policy string        `json:"policy,omitempty"` // default: allow, deny or reject
}

// FirewallSpec is a rule Keel adds: an action on a port, optionally only
// from one address or network.
type FirewallSpec struct {
	Action    string `json:"action"`    // allow, deny, reject, limit
	Direction string `json:"direction"` // in, out
	Port      string `json:"port"`      // 22, 8000:8100 or 80,443
	Proto     string `json:"proto"`     // tcp, udp or any
	From      string `json:"from"`      // "" for anywhere, an address or a CIDR network
	Comment   string `json:"comment"`
}

var firewallComment = regexp.MustCompile(`^[A-Za-z0-9 ._,:/@()+-]{0,100}$`)

func (c FirewallChange) Validate() error {
	switch c.Op {
	case FirewallAdd:
		if c.Rule == nil {
			return errors.New("no rule to add")
		}
		return c.Rule.Validate()
	case FirewallDelete:
		if c.Raw == "" || len(c.Raw) > 1000 || strings.ContainsAny(c.Raw, "\r\n\x00") {
			return errors.New("name the rule to delete as it is listed")
		}
	case FirewallEnable, FirewallDisable:
	case FirewallDefault:
		if c.Policy != "allow" && c.Policy != "deny" && c.Policy != "reject" {
			return errors.New("the incoming policy must be allow, deny or reject")
		}
	default:
		return fmt.Errorf("unknown firewall change %q", c.Op)
	}
	return nil
}

func (s *FirewallSpec) Validate() error {
	switch s.Action {
	case "allow", "deny", "reject", "limit":
	default:
		return errors.New("the action must be allow, deny, reject or limit")
	}
	if s.Direction != "in" && s.Direction != "out" {
		return errors.New("the direction must be in or out")
	}
	if s.Action == "limit" && s.Direction != "in" {
		return errors.New("limit only applies to incoming connections")
	}
	if s.Proto != "tcp" && s.Proto != "udp" && s.Proto != "any" {
		return errors.New("the protocol must be tcp, udp or any")
	}
	ports, err := ParsePorts(s.Port)
	if err != nil {
		return err
	}
	if (len(ports) > 1 || ports[0].Lo != ports[0].Hi) && s.Proto == "any" {
		return errors.New("a port range or list needs tcp or udp")
	}
	if s.From != "" {
		if p, err := netip.ParsePrefix(s.From); err == nil {
			s.From = p.Masked().String()
		} else if a, err := netip.ParseAddr(s.From); err == nil && a.Zone() == "" {
			s.From = a.String()
		} else {
			return fmt.Errorf("%q is not an IP address or network", s.From)
		}
	}
	if !firewallComment.MatchString(s.Comment) {
		return errors.New("the comment may only hold letters, digits, spaces and . _ , : / @ ( ) + - (at most 100)")
	}
	return nil
}

// Args are the ufw arguments that add the rule, as `ufw show added` lists
// them back.
func (s FirewallSpec) Args() []string {
	args := []string{s.Action, s.Direction}
	if s.Proto != "any" {
		args = append(args, "proto", s.Proto)
	}
	from := s.From
	if from == "" {
		from = "any"
	}
	args = append(args, "from", from, "to", "any", "port", s.Port)
	if s.Comment != "" {
		args = append(args, "comment", s.Comment)
	}
	return args
}

type PortRange struct{ Lo, Hi int }

// ParsePorts reads a port, a range (8000:8100) or a list of up to 15 of
// either (80,443), as ufw accepts them.
func ParsePorts(s string) ([]PortRange, error) {
	items := strings.Split(s, ",")
	if s == "" || len(items) > 15 {
		return nil, errors.New("give a port (22), a range (8000:8100) or a list (80,443) of at most 15")
	}
	out := make([]PortRange, 0, len(items))
	for _, item := range items {
		lo, hi, isRange := strings.Cut(item, ":")
		a, err := parsePort(lo)
		if err != nil {
			return nil, err
		}
		b := a
		if isRange {
			if b, err = parsePort(hi); err != nil {
				return nil, err
			}
			if a >= b {
				return nil, fmt.Errorf("port range %q must run from low to high", item)
			}
		}
		out = append(out, PortRange{a, b})
	}
	return out, nil
}

func parsePort(s string) (int, error) {
	n, err := strconv.Atoi(s)
	if err != nil || strconv.Itoa(n) != s || n < 1 || n > 65535 {
		return 0, fmt.Errorf("%q is not a port (1-65535)", s)
	}
	return n, nil
}

// SplitUFWRule splits a rule as ufw lists it into arguments; ufw quotes
// comments with single quotes.
func SplitUFWRule(raw string) ([]string, error) {
	var args []string
	var cur strings.Builder
	inQuote, have := false, false
	for _, r := range raw {
		switch {
		case r == '\'':
			inQuote = !inQuote
			have = true
		case r == ' ' && !inQuote:
			if have {
				args = append(args, cur.String())
				cur.Reset()
				have = false
			}
		default:
			cur.WriteRune(r)
			have = true
		}
	}
	if inQuote {
		return nil, errors.New("unbalanced quote in rule")
	}
	if have {
		args = append(args, cur.String())
	}
	return args, nil
}

// ParseUFWRule reads a rule as `ufw show added` lists it, without the
// leading "ufw". Rules Keel can't read are kept with Parsed false.
func ParseUFWRule(raw string) FirewallRule {
	r := FirewallRule{Raw: raw, Direction: "in", From: "any", To: "any"}
	args, err := SplitUFWRule(raw)
	if err != nil || len(args) < 2 {
		return FirewallRule{Raw: raw}
	}
	i := 0
	if args[i] == "route" {
		r.Route = true
		i++
	}
	switch args[i] {
	case "allow", "deny", "reject", "limit":
		r.Action = args[i]
		i++
	default:
		return FirewallRule{Raw: raw}
	}
	if i < len(args) && (args[i] == "in" || args[i] == "out") {
		r.Direction = args[i]
		i++
	}
	if i < len(args) && (args[i] == "log" || args[i] == "log-all") {
		i++
	}
	if i+1 < len(args) && args[i] == "on" {
		r.Interface = args[i+1]
		i += 2
	}
	rest := args[i:]
	if len(rest) == 1 || len(rest) == 3 && rest[1] == "comment" {
		// Simple syntax: 22/tcp, 25, OpenSSH.
		if len(rest) == 3 {
			r.Comment = rest[2]
		}
		port, proto, _ := strings.Cut(rest[0], "/")
		if _, err := ParsePorts(port); err == nil {
			r.Port, r.Proto = port, proto
		} else {
			r.App = rest[0]
		}
		if r.Proto == "" {
			r.Proto = "any"
		}
		r.Parsed = true
		return r
	}
	r.Proto = "any"
	side := ""
	for j := 0; j < len(rest); j += 2 {
		if j+1 >= len(rest) {
			return FirewallRule{Raw: raw}
		}
		v := rest[j+1]
		switch rest[j] {
		case "proto":
			r.Proto = v
		case "from":
			r.From, side = v, "from"
		case "to":
			r.To, side = v, "to"
		case "port":
			if side == "from" {
				r.FromPort = v
			} else {
				r.Port = v
			}
		case "app":
			if side == "from" {
				r.FromPort = "app " + v
			} else {
				r.App = v
			}
		case "comment":
			r.Comment = v
		default:
			return FirewallRule{Raw: raw}
		}
	}
	r.Parsed = true
	return r
}

// AllowsPort reports whether a rule lets incoming TCP connections to port
// in from somewhere. It is how Keel makes sure SSH stays reachable. The
// OpenSSH application profile counts for port 22.
func (r FirewallRule) AllowsPort(port int) bool {
	if !r.Parsed || r.Route || r.Direction != "in" || r.Action != "allow" && r.Action != "limit" {
		return false
	}
	if r.Proto != "any" && r.Proto != "tcp" {
		return false
	}
	if r.App != "" {
		return port == 22 && strings.EqualFold(r.App, "OpenSSH")
	}
	return portIn(r.Port, port)
}

// BlocksPort reports whether a rule denies or rejects incoming TCP to port
// from anywhere, which would lock out SSH.
func (r FirewallRule) BlocksPort(port int) bool {
	if !r.Parsed || r.Route || r.Direction != "in" || r.Action != "deny" && r.Action != "reject" {
		return false
	}
	if r.Proto != "any" && r.Proto != "tcp" || r.From != "any" && r.From != "0.0.0.0/0" && r.From != "::/0" || r.Interface != "" {
		return false
	}
	if r.App != "" {
		return port == 22 && strings.EqualFold(r.App, "OpenSSH")
	}
	return portIn(r.Port, port)
}

func portIn(spec string, port int) bool {
	ranges, err := ParsePorts(spec)
	if err != nil {
		return false
	}
	for _, pr := range ranges {
		if port >= pr.Lo && port <= pr.Hi {
			return true
		}
	}
	return false
}

// SSHGuard returns why an active firewall with these rules and incoming
// policy would close the server to SSH on any of ports, or "" if every port
// stays reachable: no rule may deny it from anywhere, and unless incoming
// connections are allowed by default, a rule must allow it.
func SSHGuard(rules []FirewallRule, incoming string, ports []int) string {
	for _, p := range ports {
		allowed := incoming == "allow"
		for _, r := range rules {
			if r.BlocksPort(p) {
				return fmt.Sprintf("this would close SSH (port %d): rule %q denies it from anywhere", p, r.Raw)
			}
			allowed = allowed || r.AllowsPort(p)
		}
		if !allowed {
			return fmt.Sprintf("this would close SSH (port %d): keep a rule that allows it", p)
		}
	}
	return ""
}
