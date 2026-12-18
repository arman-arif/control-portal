package api

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/arman-arif/control-portal/panel/store"
)

// Alert thresholds. Disk and load clear below a lower mark than the one that
// raises them, so a value hovering at the line doesn't send an email a
// minute.
const (
	offlineAfter   = 5 * time.Minute
	diskAlertAt    = 0.90
	diskClearBelow = 0.85
	loadAlertAt    = 2.0 // × CPUs, over 15 minutes
	loadClearBelow = 1.5
	certAlertDays  = 14 // Certbot renews at 30 days, so this means renewal is failing
)

type alertStatus int

const (
	alertUnknown alertStatus = iota // no data, or between the marks: leave as it is
	alertClear
	alertBreach
)

type alertCheck struct {
	kind, key string
	status    alertStatus
	// subject and body of the email for the status: an alert for a breach,
	// a recovery for clear.
	subject, body string
	detail        string
}

// RunAlerts checks servers and sends alert emails until ctx ends.
func (a *API) RunAlerts(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		a.runAlerts(ctx, time.Now())
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (a *API) runAlerts(ctx context.Context, now time.Time) {
	servers, err := a.store.AlertServers(ctx)
	if err != nil {
		log.Printf("alerts: listing servers: %v", err)
		return
	}
	settings := map[int64]*store.SMTP{} // nil: no email set up
	for _, sv := range servers {
		m, seen := settings[sv.UserID]
		if !seen {
			s, err := a.store.GetSMTP(ctx, sv.UserID)
			if err != nil && !isNotFound(err) {
				log.Printf("alerts: email settings of user %d: %v", sv.UserID, err)
				continue
			}
			if err == nil {
				m = &s
			}
			settings[sv.UserID] = m
		}
		a.alertServer(ctx, now, sv, m)
	}
}

func (a *API) alertServer(ctx context.Context, now time.Time, sv store.AlertServer, m *store.SMTP) {
	open, err := a.store.OpenAlerts(ctx, sv.ID)
	if err != nil {
		log.Printf("alerts: server %d: %v", sv.ID, err)
		return
	}
	isOpen := map[[2]string]bool{}
	for _, o := range open {
		isOpen[[2]string{o.Kind, o.Key}] = true
	}
	if m == nil {
		// Email was turned off: there's no one to tell about recoveries.
		for _, o := range open {
			a.store.CloseAlert(ctx, sv.ID, o.Kind, o.Key)
		}
		return
	}
	checks := a.alertChecks(now, sv, m.Alerts)
	checked := map[[2]string]bool{}
	for _, c := range checks {
		k := [2]string{c.kind, c.key}
		checked[k] = true
		switch {
		case c.status == alertBreach && !isOpen[k]:
			if a.sendAlert(ctx, sv, c) {
				if err := a.store.OpenAlert(ctx, store.AlertState{ServerID: sv.ID, Kind: c.kind, Key: c.key, Detail: c.detail}); err != nil {
					log.Printf("alerts: server %d: %v", sv.ID, err)
				}
			}
		case c.status == alertClear && isOpen[k]:
			if a.sendAlert(ctx, sv, c) {
				if err := a.store.CloseAlert(ctx, sv.ID, c.kind, c.key); err != nil {
					log.Printf("alerts: server %d: %v", sv.ID, err)
				}
			}
		}
	}
	// An open alert that is no longer checked, because its kind was turned
	// off or its certificate is gone, is closed without an email.
	online := a.hub.Online(sv.ID)
	for _, o := range open {
		if checked[[2]string{o.Kind, o.Key}] {
			continue
		}
		turnedOff := !alertEnabled(m.Alerts, o.Kind)
		// A certificate's alert can only be judged gone from a fresh
		// inventory of an online server.
		_, hasInventory := a.hub.Inventory(sv.ID)
		if turnedOff || (o.Kind == "cert" && online && hasInventory) {
			a.store.CloseAlert(ctx, sv.ID, o.Kind, o.Key)
		}
	}
}

func alertEnabled(on store.Alerts, kind string) bool {
	switch kind {
	case "offline":
		return on.Offline
	case "disk":
		return on.Disk
	case "load":
		return on.Load
	case "cert":
		return on.Cert
	}
	return false
}

// sendAlert emails an alert or a recovery, reporting whether it was sent.
func (a *API) sendAlert(ctx context.Context, sv store.AlertServer, c alertCheck) bool {
	sctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	body := fmt.Sprintf("%s\n\n%s/servers/%d\n\n-- \nKeel. Choose which alerts you get under Settings, Email.\n", c.body, a.cfg.PublicURL, sv.ID)
	if err := a.sendAccountMail(sctx, sv.UserID, sv.OwnerEmail, "Keel: "+c.subject, body); err != nil {
		log.Printf("alerts: emailing about server %d (%s %s): %v", sv.ID, c.kind, c.key, err)
		return false
	}
	return true
}

// alertChecks judges each enabled alert of a server from what the panel
// knows now.
func (a *API) alertChecks(now time.Time, sv store.AlertServer, on store.Alerts) []alertCheck {
	snap := a.hub.Snapshot(sv.ID)
	var out []alertCheck
	if on.Offline {
		c := alertCheck{kind: "offline"}
		if snap.Online {
			c.status = alertClear
			c.subject = sv.Name + " is back online"
			c.body = fmt.Sprintf("The Keel agent on %s is connected again.", sv.Name)
		} else {
			// Counted from when the panel started too, so agents have time
			// to reconnect after a restart before anyone hears about it.
			since := a.started
			for _, t := range []*time.Time{sv.LastSeenAt, sv.LinkedAt} {
				if t != nil && t.After(since) {
					since = *t
				}
			}
			if now.Sub(since) >= offlineAfter {
				c.status = alertBreach
				c.subject = sv.Name + " is offline"
				c.body = fmt.Sprintf("Keel hasn't heard from the agent on %s since %s UTC. The server may be down, or the keel-agent service stopped.",
					sv.Name, since.UTC().Format("2006-01-02 15:04"))
			}
		}
		out = append(out, c)
	}
	if !snap.Online {
		return out // nothing else can be judged
	}
	if n := len(snap.History); n > 0 {
		st := snap.History[n-1]
		if on.Disk && st.DiskTotal > 0 {
			used := float64(st.DiskUsed) / float64(st.DiskTotal)
			c := alertCheck{kind: "disk", detail: fmt.Sprintf("%.0f%%", used*100)}
			switch {
			case used > diskAlertAt:
				c.status = alertBreach
				c.subject = fmt.Sprintf("%s's disk is %.0f%% full", sv.Name, used*100)
				c.body = fmt.Sprintf("The disk of %s is %.0f%% full: %s free of %s. Sites, databases and backups may start failing when it fills up.",
					sv.Name, used*100, humanBytes(st.DiskTotal-st.DiskUsed), humanBytes(st.DiskTotal))
			case used < diskClearBelow:
				c.status = alertClear
				c.subject = fmt.Sprintf("%s's disk is below %.0f%% again", sv.Name, diskClearBelow*100)
				c.body = fmt.Sprintf("The disk of %s is %.0f%% full now.", sv.Name, used*100)
			}
			out = append(out, c)
		}
		if on.Load && sv.CPUs > 0 {
			cpus := float64(sv.CPUs)
			c := alertCheck{kind: "load", detail: fmt.Sprintf("%.2f", st.Load15)}
			switch {
			case st.Load15 > loadAlertAt*cpus:
				c.status = alertBreach
				c.subject = fmt.Sprintf("%s is overloaded", sv.Name)
				c.body = fmt.Sprintf("The load on %s has averaged %.2f over the last 15 minutes, with %d CPUs. Sites on it may be slow.",
					sv.Name, st.Load15, sv.CPUs)
			case st.Load15 < loadClearBelow*cpus:
				c.status = alertClear
				c.subject = fmt.Sprintf("%s's load is back to normal", sv.Name)
				c.body = fmt.Sprintf("The load on %s has averaged %.2f over the last 15 minutes, with %d CPUs.", sv.Name, st.Load15, sv.CPUs)
			}
			out = append(out, c)
		}
	}
	if on.Cert && snap.Inventory != nil {
		for _, cert := range snap.Inventory.Certificates {
			days := int(cert.NotAfter.Sub(now).Hours() / 24)
			c := alertCheck{kind: "cert", key: cert.Domain, detail: cert.NotAfter.UTC().Format(time.RFC3339)}
			if days < certAlertDays {
				c.status = alertBreach
				c.subject = fmt.Sprintf("The certificate of %s expires in %d days", cert.Domain, days)
				if days < 0 {
					c.subject = fmt.Sprintf("The certificate of %s has expired", cert.Domain)
				}
				c.body = fmt.Sprintf("The HTTPS certificate of %s on %s expires on %s UTC. Certbot renews certificates 30 days before they expire, so renewing it has been failing: check that the domain still points at %s, and try issuing it again from the site's page in Keel.",
					cert.Domain, sv.Name, cert.NotAfter.UTC().Format("2006-01-02 15:04"), sv.Name)
			} else {
				c.status = alertClear
				c.subject = fmt.Sprintf("The certificate of %s was renewed", cert.Domain)
				c.body = fmt.Sprintf("The HTTPS certificate of %s on %s now expires on %s UTC.", cert.Domain, sv.Name, cert.NotAfter.UTC().Format("2006-01-02"))
			}
			out = append(out, c)
		}
	}
	return out
}

func humanBytes(n uint64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := uint64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}
