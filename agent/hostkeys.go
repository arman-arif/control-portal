package main

import (
	"context"
	"encoding/json"
	"os/exec"
	"time"

	"github.com/arman-arif/control-portal/protocol"
)

// sshKeyscan asks a host for its SSH host keys. A variable so tests can
// answer for it.
var sshKeyscan = func(ctx context.Context, host string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ssh-keyscan", "-T", "10", "-t", "ed25519,ecdsa,rsa", "--", host).Output()
	return string(out), err
}

// runHostKeyScan reports the host keys a git host shows this server, for the
// site's owner to compare and confirm. Nothing is trusted or stored here.
func runHostKeyScan(ctx context.Context, job protocol.Job) protocol.JobResult {
	var p protocol.HostKeyScan
	if err := json.Unmarshal(job.Params, &p); err != nil {
		return protocol.JobResult{Error: "malformed params"}
	}
	if err := p.Validate(); err != nil {
		return protocol.JobResult{Error: err.Error()}
	}
	out, err := sshKeyscan(ctx, p.Host)
	keys, perr := protocol.ParseHostKeys(p.Host, out)
	if perr != nil {
		return protocol.JobResult{Error: "the answer from " + p.Host + " was not a list of host keys"}
	}
	if len(keys) == 0 {
		msg := "no SSH host keys came back from " + p.Host + "; check the name and that this server can reach it on port 22"
		if err != nil {
			msg += " (" + err.Error() + ")"
		}
		return protocol.JobResult{Error: msg}
	}
	raw, _ := json.Marshal(keys)
	return protocol.JobResult{OK: true, Result: raw}
}
