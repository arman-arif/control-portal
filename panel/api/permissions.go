package api

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/arman-arif/control-portal/panel/store"
)

// Roles. Each can do what the ones below it can:
//
//	viewer     sees everything except secrets and data (env files, file
//	           contents, table rows, passwords)
//	developer  sites, deploys, databases, site files, backups, site cron
//	admin      everything else: servers, root tools, firewall, server users,
//	           account settings, the audit log
//	owner      the team: invites, roles, removing members
type capability int

const (
	capRead capability = iota
	capSite
	capServer
	capTeam
)

var roleCaps = map[string]capability{
	"viewer":        capRead,
	"developer":     capSite,
	"admin":         capServer,
	store.RoleOwner: capTeam,
}

// Roles a member can be given; the owner is whoever owns the account.
var memberRoles = []string{"admin", "developer", "viewer"}

// dbUserCredRoute shows or resets a database user's password. It is a
// constant so the table below has no line that reads like a credential.
const dbUserCredRoute = "/api/database-users/{id}/password"

// routeCaps lists routes whose need differs from the default: reading is
// capRead, any change capServer. Handlers whose need depends on the request
// (root's cron, root file browsing) check more with allow.
var routeCaps = map[string]capability{
	// Your own login settings.
	"POST /api/account/2fa/totp":            capRead,
	"POST /api/account/2fa/totp/confirm":    capRead,
	"POST /api/account/2fa/totp/disable":    capRead,
	"POST /api/account/2fa/recovery":        capRead,
	"POST /api/account/2fa/email":           capRead,
	"POST /api/account/2fa/email/confirm":   capRead,
	"POST /api/account/2fa/email/disable":   capRead,
	"POST /api/account/2fa/passkeys":        capRead,
	"POST /api/account/2fa/passkeys/finish": capRead,
	"PATCH /api/account/2fa/passkeys/{id}":  capRead,
	"DELETE /api/account/2fa/passkeys/{id}": capRead,

	// Reads that show secrets or data.
	"GET /api/sites/{id}/env":                     capSite,
	"GET /api/sites/{id}/webhook-secret":          capSite,
	"GET " + dbUserCredRoute:                      capSite,
	"GET /api/servers/{id}/files/content":         capSite,
	"GET /api/servers/{id}/files/download":        capSite,
	"GET /api/databases/{id}/tables/{table}/rows": capSite,
	"GET /api/workers/{id}/log":                   capSite, // output can hold data
	// Reads for admins.
	"GET /api/audit":               capServer,
	"GET /api/github-app/callback": capServer, // finishes making the GitHub App

	// Sites and what belongs to them.
	"POST /api/servers/{id}/sites":                 capSite,
	"PATCH /api/sites/{id}":                        capSite,
	"DELETE /api/sites/{id}":                       capSite,
	"POST /api/sites/{id}/ssl":                     capSite,
	"PUT /api/sites/{id}/repository":               capSite,
	"POST /api/sites/{id}/repository/connect":      capSite,
	"GET /api/cloud-accounts":                      capServer, // who can create servers, and where
	"GET /api/cloud-accounts/{id}/options":         capServer,
	"GET /api/git-hosts/{provider}/callback":       capServer, // finishes connecting a git host
	"GET /api/git-hosts/{provider}/repositories":   capSite,   // names of private repositories
	"POST /api/sites/{id}/repository/host-keys":    capSite,
	"PUT /api/sites/{id}/deploy-script":            capSite,
	"POST /api/sites/{id}/deploy":                  capSite,
	"PUT /api/sites/{id}/env":                      capSite,
	"POST /api/sites/{id}/staging":                 capSite,
	"POST /api/sites/{id}/push":                    capSite,
	"POST /api/sites/{id}/backups":                 capSite,
	"PUT /api/sites/{id}/backup-databases":         capSite,
	"PUT /api/sites/{id}/backup-schedule":          capSite,
	"POST /api/servers/{id}/databases":             capSite,
	"DELETE /api/databases/{id}":                   capSite,
	"POST /api/databases/{id}/backups":             capSite,
	"PUT /api/databases/{id}/backup-schedule":      capSite,
	"POST /api/databases/{id}/tables/{table}/rows": capSite,
	"POST /api/databases/{id}/sql":                 capSite,
	"POST /api/servers/{id}/database-users":        capSite,
	"PUT /api/database-users/{id}/databases":       capSite,
	"POST " + dbUserCredRoute:                      capSite,
	"DELETE /api/database-users/{id}":              capSite,
	"DELETE /api/backups/{id}":                     capSite,
	"POST /api/backups/{id}/restore":               capSite,
	"POST /api/servers/{id}/cron":                  capSite, // root's: capServer
	"PUT /api/cron/{id}":                           capSite,
	"DELETE /api/cron/{id}":                        capSite,
	"POST /api/cron/{id}/run":                      capSite,
	"PUT /api/servers/{id}/files/content":          capSite, // root=1: capServer
	"POST /api/servers/{id}/files/upload":          capSite,
	"POST /api/servers/{id}/files/op":              capSite,

	"POST /api/sites/{id}/workers":   capSite,
	"PUT /api/workers/{id}":          capSite,
	"DELETE /api/workers/{id}":       capSite,
	"POST /api/workers/{id}/restart": capSite,

	// The team.
	"PUT /api/team/settings":        capTeam,
	"POST /api/team/invites":        capTeam,
	"DELETE /api/team/invites/{id}": capTeam,
	"PATCH /api/team/members/{id}":  capTeam,
	"DELETE /api/team/members/{id}": capTeam,
}

// Per-server limits. A limited member's requests are checked here, from the
// route alone: /api/<kind>/{id}/... names a server or something on one
// server. A server they don't have answers 404, like one that isn't there.

// serverKinds are the route prefixes whose {id} is on one server.
var serverKinds = map[string]bool{
	"servers": true, "sites": true, "databases": true, "database-users": true,
	"backups": true, "cron": true, "jobs": true, "workers": true,
}

// accountKinds are the other prefixes with an {id}: account-level things,
// not on a server. Lists among them are filtered by their handlers.
var accountKinds = map[string]bool{
	"storage-destinations": true, // its backups list is filtered
	"team":                 true,
	"account":              true,
	"hooks":                true, // outside sessions
	"git-hosts":            true, // {provider}, not an id
	"cloud-accounts":       true,
}

// routeKind is the first path segment after /api/ of a route pattern.
func routeKind(pattern string) string {
	_, path, _ := strings.Cut(pattern, " ")
	kind, _, _ := strings.Cut(strings.TrimPrefix(path, "/api/"), "/")
	return kind
}

// memberServers returns the servers the person is limited to, or nil if
// they have all of the account's.
func (a *API) memberServers(r *http.Request) (map[int64]bool, error) {
	u := userFrom(r)
	if !u.Limited {
		return nil, nil
	}
	return a.store.MemberServers(r.Context(), u.ID)
}

// withinServers checks that a limited member's request is for one of
// their servers, and answers 404 if not.
func (a *API) withinServers(w http.ResponseWriter, r *http.Request) bool {
	u := userFrom(r)
	kind := routeKind(r.Pattern)
	if !u.Limited || !serverKinds[kind] || !strings.Contains(r.Pattern, "/{id}") {
		return true
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		return true // the handler answers 404
	}
	serverID := &id
	if kind != "servers" {
		serverID, err = a.store.ResourceServer(r.Context(), u.AccountID, kind, id)
		if isNotFound(err) {
			return true // the handler answers 404
		} else if err != nil {
			internalError(w, err)
			return false
		}
	}
	mine, err := a.store.MemberServers(r.Context(), u.ID)
	if err != nil {
		internalError(w, err)
		return false
	}
	if serverID == nil || !mine[*serverID] {
		writeError(w, http.StatusNotFound, "not found")
		return false
	}
	return true
}

// routeCap is what a request needs.
func routeCap(r *http.Request) capability {
	if c, ok := routeCaps[r.Pattern]; ok {
		return c
	}
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return capRead
	}
	return capServer
}

func roleName(c capability) string {
	switch c {
	case capSite:
		return "developer"
	case capServer:
		return "admin"
	case capTeam:
		return "owner"
	}
	return "viewer"
}

// allow checks that the person's role has a capability, and answers 403
// if not.
func (a *API) allow(w http.ResponseWriter, r *http.Request, need capability) bool {
	u := userFrom(r)
	if roleCaps[u.Role] >= need {
		return true
	}
	writeError(w, http.StatusForbidden, "your role ("+u.Role+") can't do this; it needs "+roleName(need))
	return false
}
