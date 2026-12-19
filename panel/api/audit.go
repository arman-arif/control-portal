package api

import (
	"context"
	"log"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/arman-arif/control-portal/panel/store"
)

// The audit log records who did what: every change made through the API,
// logins and logouts, and a few reads of sensitive things. It keeps the
// route, its path values and chosen query values, never request bodies,
// which can hold secrets.

// auditRetention is how long entries are kept.
const auditRetention = 365 * 24 * time.Hour

// auditedReads are GET routes worth recording: they show secrets or data.
var auditedReads = []string{
	"GET /api/sites/{id}/env",
	"GET /api/servers/{id}/files/content",
	"GET /api/servers/{id}/files/download",
	"GET /api/databases/{id}/tables/{table}/rows",
}

// auditedQuery are query values kept with an entry (never secrets).
var auditedQuery = []string{"path", "site_id", "root", "fingerprint"}

// auditInfo travels in a request's context so handlers further in can say
// who acted, or name the action themselves.
type auditInfo struct {
	actor  *store.User
	action string // overrides the route, as for auth.login
	skip   bool
}

type auditKey struct{}

func auditFrom(ctx context.Context) *auditInfo {
	info, _ := ctx.Value(auditKey{}).(*auditInfo)
	return info
}

// statusRecorder keeps the status a handler wrote.
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(code int) {
	if s.status == 0 {
		s.status = code
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusRecorder) Write(b []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK
	}
	return s.ResponseWriter.Write(b)
}

func (s *statusRecorder) Unwrap() http.ResponseWriter { return s.ResponseWriter }

// audited reports whether a request may be recorded, before it runs.
func audited(r *http.Request) bool {
	p := r.URL.Path
	return strings.HasPrefix(p, "/api/") && !strings.HasPrefix(p, "/api/agent/") && !strings.HasPrefix(p, "/api/hooks/")
}

var patternWildcard = regexp.MustCompile(`\{([a-z_]+)\}`)

// auditMiddleware wraps the router. The router sets r.Pattern and the path
// values on the request it is given, so they are known afterwards.
func (a *API) auditMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !audited(r) || r.Method == http.MethodHead {
			next.ServeHTTP(w, r)
			return
		}
		info := &auditInfo{}
		r = r.WithContext(context.WithValue(r.Context(), auditKey{}, info))
		rec := &statusRecorder{ResponseWriter: w}
		next.ServeHTTP(rec, r)
		if info.skip || info.actor == nil || r.Pattern == "" {
			return
		}
		if r.Method == http.MethodGet && info.action == "" && !slices.Contains(auditedReads, r.Pattern) {
			return
		}
		target := map[string]string{}
		for _, m := range patternWildcard.FindAllStringSubmatch(r.Pattern, -1) {
			target[m[1]] = r.PathValue(m[1])
		}
		q := r.URL.Query()
		for _, k := range auditedQuery {
			if v := q.Get(k); v != "" {
				target[k] = v
			}
		}
		action := info.action
		if action == "" {
			action = r.Pattern
		}
		ua := r.UserAgent()
		if len(ua) > 300 {
			ua = ua[:300]
		}
		e := store.AuditEntry{AccountID: info.actor.AccountID, ActorID: &info.actor.ID, ActorEmail: info.actor.Email,
			Action: action, Target: target, Status: rec.status, IP: a.clientIP(r), UserAgent: ua}
		if err := a.store.AddAudit(context.WithoutCancel(r.Context()), e); err != nil {
			log.Printf("audit log: %v", err)
		}
	})
}

// setAuditActor records who is acting, for the middleware and for jobs.
func setAuditActor(r *http.Request, u store.User, action string) *http.Request {
	if info := auditFrom(r.Context()); info != nil {
		info.actor = &u
		if action != "" {
			info.action = action
		}
	}
	return r.WithContext(store.WithActor(r.Context(), u.ID))
}

func (a *API) handleListAudit(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	actor, _ := strconv.ParseInt(q.Get("actor"), 10, 64)
	before, _ := strconv.ParseInt(q.Get("before"), 10, 64)
	accountID := accountID(r)
	entries, err := a.store.ListAudit(r.Context(), accountID, store.AuditFilter{ActorID: actor, Before: before, Limit: 50})
	if err != nil {
		internalError(w, err)
		return
	}
	actors, err := a.store.AuditActors(r.Context(), accountID)
	if err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": entries, "actors": actors, "more": len(entries) == 50})
}

// pruneAudit deletes entries past the retention, at most once an hour.
func (a *API) pruneAudit(ctx context.Context, now time.Time) {
	if now.Sub(a.auditPruned) < time.Hour {
		return
	}
	a.auditPruned = now
	if n, err := a.store.PruneAudit(ctx, now.Add(-auditRetention)); err != nil {
		log.Printf("pruning the audit log: %v", err)
	} else if n > 0 {
		log.Printf("pruned %d audit log entries older than a year", n)
	}
}
