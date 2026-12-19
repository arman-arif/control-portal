import { useCallback, useEffect, useState } from 'react'
import { Link } from 'react-router-dom'
import { api } from '../api.js'
import { Button, Card, ErrorNote, Spinner } from './ui.jsx'

// What each recorded route means, in words. {x} is a path value.
const labels = {
  'auth.signup': 'Signed up',
  'auth.login': 'Logged in',
  'auth.login_failed': 'Failed to log in (wrong password)',
  'auth.logout': 'Logged out',
  'auth.password_ok': 'Entered the right password (second step needed)',
  'auth.2fa_failed': 'Failed the second login step',
  'auth.login_recovery': 'Logged in with a recovery code',
  'auth.2fa_email_sent': 'Was emailed a login code',
  'POST /api/sites/{id}/workers': 'Added a worker to site {id}',
  'PUT /api/workers/{id}': 'Changed worker {id}',
  'DELETE /api/workers/{id}': 'Deleted worker {id}',
  'POST /api/workers/{id}/restart': 'Restarted worker {id}',
  'team.joined': 'Joined the team',
  'PUT /api/team/settings': 'Changed the team\'s two-factor rule',
  'POST /api/team/invites': 'Invited someone to the team',
  'DELETE /api/team/invites/{id}': 'Cancelled an invite',
  'PATCH /api/team/members/{id}': 'Changed a member\'s role or servers',
  'DELETE /api/team/members/{id}': 'Removed a member',
  'POST /api/account/2fa/passkeys': 'Started adding a passkey',
  'POST /api/account/2fa/passkeys/finish': 'Added a passkey',
  'PATCH /api/account/2fa/passkeys/{id}': 'Renamed a passkey',
  'DELETE /api/account/2fa/passkeys/{id}': 'Removed a passkey',
  'POST /api/account/2fa/email': 'Was emailed a code to turn on email codes',
  'POST /api/account/2fa/email/confirm': 'Turned on email codes',
  'POST /api/account/2fa/email/disable': 'Turned off email codes',
  'POST /api/account/2fa/totp': 'Started setting up an authenticator app',
  'POST /api/account/2fa/totp/confirm': 'Turned on the authenticator app',
  'POST /api/account/2fa/totp/disable': 'Turned off the authenticator app',
  'POST /api/account/2fa/recovery': 'Made new recovery codes',
  'POST /api/servers': 'Added a server',
  'DELETE /api/servers/{id}': 'Removed server {id}',
  'POST /api/servers/{id}/install-command': 'Made a new install command for server {id}',
  'POST /api/servers/{id}/services/{name}/{action}': 'Ran {action} on {name} (server {id})',
  'POST /api/servers/{id}/packages/refresh': 'Refreshed package lists on server {id}',
  'POST /api/servers/{id}/stack/install': 'Installed stack software on server {id}',
  'POST /api/servers/{id}/sites': 'Created a site on server {id}',
  'PATCH /api/sites/{id}': 'Changed site {id}',
  'DELETE /api/sites/{id}': 'Deleted site {id}',
  'POST /api/sites/{id}/ssl': 'Requested HTTPS for site {id}',
  'PUT /api/sites/{id}/repository': 'Set the repository of site {id}',
  'PUT /api/sites/{id}/deploy-script': 'Changed the deploy script of site {id}',
  'POST /api/sites/{id}/deploy': 'Deployed site {id}',
  'GET /api/sites/{id}/env': 'Viewed the .env of site {id}',
  'PUT /api/sites/{id}/env': 'Saved the .env of site {id}',
  'DELETE /api/github-app': 'Removed the GitHub App',
  'POST /api/github-app/manifest': 'Started setting up the GitHub App',
  'POST /api/servers/{id}/databases': 'Created a database on server {id}',
  'DELETE /api/databases/{id}': 'Dropped database {id}',
  'POST /api/servers/{id}/database-users': 'Created a database user on server {id}',
  'PUT /api/database-users/{id}/databases': "Changed database user {id}'s access",
  'POST /api/database-users/{id}/password': 'Made a new password for database user {id}',
  'DELETE /api/database-users/{id}': 'Deleted database user {id}',
  'POST /api/sites/{id}/backups': 'Backed up site {id}',
  'PUT /api/sites/{id}/backup-databases': 'Chose the databases backed up with site {id}',
  'POST /api/databases/{id}/backups': 'Backed up database {id}',
  'PUT /api/smtp': 'Changed the email settings',
  'DELETE /api/smtp': 'Removed the email settings',
  'POST /api/smtp/test': 'Sent a test email',
  'POST /api/storage-destinations': 'Added backup storage',
  'POST /api/storage-destinations/test': 'Tested backup storage',
  'DELETE /api/storage-destinations/{id}': 'Removed backup storage {id}',
  'DELETE /api/backups/{id}': 'Deleted backup {id}',
  'POST /api/backups/{id}/restore': 'Restored backup {id}',
  'POST /api/sites/{id}/staging': 'Made a staging copy of site {id}',
  'POST /api/sites/{id}/push': 'Pushed staging site {id} to live',
  'PUT /api/sites/{id}/backup-schedule': 'Changed the backup schedule of site {id}',
  'PUT /api/databases/{id}/backup-schedule': 'Changed the backup schedule of database {id}',
  'GET /api/databases/{id}/tables/{table}/rows': 'Viewed rows of {table} (database {id})',
  'POST /api/databases/{id}/tables/{table}/rows': 'Changed a row of {table} (database {id})',
  'POST /api/databases/{id}/sql': 'Ran SQL in database {id}',
  'PUT /api/servers/{id}/root-tools': 'Turned root tools on or off on server {id}',
  'POST /api/servers/{id}/cron': 'Added a cron job on server {id}',
  'PUT /api/cron/{id}': 'Changed cron job {id}',
  'DELETE /api/cron/{id}': 'Deleted cron job {id}',
  'POST /api/cron/{id}/run': 'Ran cron job {id}',
  'POST /api/servers/{id}/firewall': 'Changed the firewall of server {id}',
  'POST /api/servers/{id}/firewall/install': 'Installed UFW on server {id}',
  'POST /api/servers/{id}/system-users': 'Created a user on server {id}',
  'DELETE /api/servers/{id}/system-users/{name}': 'Deleted user {name} on server {id}',
  'PUT /api/servers/{id}/system-users/{name}/sudo': 'Changed sudo for {name} on server {id}',
  'POST /api/servers/{id}/system-users/{name}/keys': 'Added an SSH key for {name} on server {id}',
  'DELETE /api/servers/{id}/system-users/{name}/keys': 'Removed SSH key {fingerprint} from {name} on server {id}',
  'GET /api/servers/{id}/files/content': 'Opened {path} on server {id}',
  'PUT /api/servers/{id}/files/content': 'Saved {path} on server {id}',
  'GET /api/servers/{id}/files/download': 'Downloaded {path} from server {id}',
  'POST /api/servers/{id}/files/upload': 'Uploaded {path} to server {id}',
  'POST /api/servers/{id}/files/op': 'Changed files on server {id}',
}

// Where an entry's id points, by the start of its route.
function linkFor(action, target) {
  const path = action.replace(/^[A-Z]+ /, '')
  if (!target.id || action.startsWith('DELETE')) return null
  if (path.startsWith('/api/servers/{id}')) return `/servers/${target.id}`
  if (path.startsWith('/api/sites/{id}')) return `/sites/${target.id}`
  if (path.startsWith('/api/databases/{id}')) return `/databases/${target.id}`
  return null
}

export function auditLabel(action, target = {}) {
  const text = labels[action] ?? action
  return text.replace(/\{(\w+)\}/g, (_, k) => target[k] ?? `{${k}}`)
}

export function AuditLogCard() {
  const [entries, setEntries] = useState(null)
  const [actors, setActors] = useState([])
  const [actor, setActor] = useState('')
  const [more, setMore] = useState(false)
  const [error, setError] = useState('')
  const [loading, setLoading] = useState(false)

  const load = useCallback(
    async (before) => {
      setLoading(true)
      setError('')
      try {
        const res = await api.audit({ actor, before })
        setEntries((old) => (before ? [...(old ?? []), ...res.entries] : res.entries))
        setActors(res.actors)
        setMore(res.more)
      } catch (err) {
        setError(err.message)
      } finally {
        setLoading(false)
      }
    },
    [actor],
  )
  useEffect(() => {
    load()
  }, [load])

  return (
    <Card>
      <div className="flex flex-wrap items-center gap-3 border-b border-slate-100 px-5 py-3">
        <h2 className="font-medium">Audit log</h2>
        <select
          aria-label="Person"
          className="ml-auto rounded-md border border-slate-300 px-2 py-1.5 text-sm"
          value={actor}
          onChange={(e) => setActor(e.target.value)}
        >
          <option value="">Everyone</option>
          {actors.map((a) => (
            <option key={a.actor_id} value={a.actor_id}>
              {a.actor_email}
            </option>
          ))}
        </select>
        <Button variant="secondary" disabled={loading} onClick={() => load()}>
          Reload
        </Button>
      </div>
      <p className="px-5 pt-3 text-sm text-slate-500">
        Every change made in Keel, logins, and views of secrets (.env files, file contents, table rows). Entries are kept for a
        year; request bodies are never recorded.
      </p>
      <div className="px-5 py-3">
        <ErrorNote>{error}</ErrorNote>
        {!entries ? (
          <Spinner />
        ) : entries.length === 0 ? (
          <p className="text-sm text-slate-500">Nothing recorded yet.</p>
        ) : (
          <div className="overflow-x-auto">
            <table className="w-full text-sm">
              <thead className="text-left text-xs text-slate-500">
                <tr>
                  <th className="py-2 pr-3 font-medium">When</th>
                  <th className="py-2 pr-3 font-medium">Who</th>
                  <th className="py-2 pr-3 font-medium">What</th>
                  <th className="py-2 pr-3 font-medium">Result</th>
                  <th className="py-2 font-medium">From</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-slate-100">
                {entries.map((e) => {
                  const link = linkFor(e.action, e.target ?? {})
                  const label = auditLabel(e.action, e.target ?? {})
                  const ok = e.status < 400
                  return (
                    <tr key={e.id} className="align-top">
                      <td className="py-1.5 pr-3 whitespace-nowrap text-slate-600">{new Date(e.created_at).toLocaleString()}</td>
                      <td className="py-1.5 pr-3">{e.actor_email}</td>
                      <td className="py-1.5 pr-3">
                        {link ? (
                          <Link to={link} className="text-indigo-700 hover:underline">
                            {label}
                          </Link>
                        ) : (
                          label
                        )}
                      </td>
                      <td className={`py-1.5 pr-3 whitespace-nowrap ${ok ? 'text-emerald-700' : 'text-red-600'}`}>
                        {ok ? 'done' : `refused (${e.status})`}
                      </td>
                      <td className="py-1.5 text-xs whitespace-nowrap text-slate-500" title={e.user_agent}>
                        {e.ip}
                      </td>
                    </tr>
                  )
                })}
              </tbody>
            </table>
          </div>
        )}
        {more && (
          <Button variant="secondary" className="mt-3" disabled={loading} onClick={() => load(entries[entries.length - 1].id)}>
            Older entries
          </Button>
        )}
      </div>
    </Card>
  )
}
