package api

import (
	"net/http"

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
	// Reads for admins.
	"GET /api/audit":               capServer,
	"GET /api/github-app/callback": capServer, // finishes making the GitHub App

	// Sites and what belongs to them.
	"POST /api/servers/{id}/sites":                 capSite,
	"PATCH /api/sites/{id}":                        capSite,
	"DELETE /api/sites/{id}":                       capSite,
	"POST /api/sites/{id}/ssl":                     capSite,
	"PUT /api/sites/{id}/repository":               capSite,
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

	// The team.
	"POST /api/team/invites":        capTeam,
	"DELETE /api/team/invites/{id}": capTeam,
	"PATCH /api/team/members/{id}":  capTeam,
	"DELETE /api/team/members/{id}": capTeam,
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
