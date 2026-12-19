import { useCallback, useEffect, useState } from 'react'
import { api } from '../api.js'
import { can, useAuth } from '../App.jsx'
import { Button, Card, CopyBox, ErrorNote, Field, Spinner } from './ui.jsx'
import { timeAgo } from '../format.js'

export const roleHelp = {
  owner: 'Everything, and the team.',
  admin: 'Everything but the team: servers, root tools, firewall, server users, settings, the audit log.',
  developer: 'Sites, deploys, databases, site files, backups and site cron. Sees .env files and data.',
  viewer: "Sees servers, sites and jobs, but not .env files, file contents or data. Can't change anything.",
}

const selectClass = 'rounded-md border border-slate-300 px-2 py-1.5 text-sm shadow-sm'

// ServerPicker chooses all servers (null) or some of them (a list of ids).
function ServerPicker({ servers, value, onChange }) {
  const toggle = (id) => onChange(value.includes(id) ? value.filter((x) => x !== id) : [...value, id])
  return (
    <div className="space-y-1 text-sm">
      <label className="flex items-center gap-2">
        <input type="checkbox" checked={value === null} onChange={(e) => onChange(e.target.checked ? null : [])} />
        All servers, including ones added later
      </label>
      {value !== null && (
        <div className="ml-6 space-y-1">
          {servers.length === 0 && <p className="text-slate-500">There are no servers yet.</p>}
          {servers.map((s) => (
            <label key={s.id} className="flex items-center gap-2">
              <input type="checkbox" checked={value.includes(s.id)} onChange={() => toggle(s.id)} />
              {s.name}
            </label>
          ))}
          {servers.length > 0 && value.length === 0 && <p className="text-amber-700">With none chosen, they see no servers.</p>}
        </div>
      )}
    </div>
  )
}

function serversLabel(m, servers) {
  if (m.all_servers) return 'all servers'
  const names = servers.filter((s) => m.server_ids.includes(s.id)).map((s) => s.name)
  return names.length === 0 ? 'no servers' : names.length <= 2 ? names.join(', ') : `${names.length} servers`
}

// MemberServers shows a member's servers, and lets the owner change them.
function MemberServers({ member, servers, canEdit, onSave }) {
  const [value, setValue] = useState(undefined) // undefined while not editing
  if (member.role === 'owner' || member.role === 'admin' || !canEdit) {
    return <span className="text-xs text-slate-500">{serversLabel(member, servers)}</span>
  }
  if (value === undefined) {
    return (
      <button
        className="text-xs text-indigo-600 hover:underline"
        onClick={() => setValue(member.all_servers ? null : member.server_ids)}
      >
        {serversLabel(member, servers)}
      </button>
    )
  }
  return (
    <div className="order-last w-full space-y-2 rounded-md bg-slate-50 p-3">
      <ServerPicker servers={servers} value={value} onChange={setValue} />
      <div className="flex gap-2">
        <Button
          onClick={async () => {
            await onSave(value)
            setValue(undefined)
          }}
        >
          Save
        </Button>
        <Button variant="secondary" onClick={() => setValue(undefined)}>
          Cancel
        </Button>
      </div>
    </div>
  )
}

function InviteForm({ roles, servers, onInvited }) {
  const [email, setEmail] = useState('')
  const [role, setRole] = useState('developer')
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const [sent, setSent] = useState(null)
  const [serverIds, setServerIds] = useState(null)

  return (
    <div className="space-y-3">
      <form
        className="flex flex-wrap items-end gap-3"
        onSubmit={async (e) => {
          e.preventDefault()
          setError('')
          setBusy(true)
          try {
            setSent(await api.createInvite(email, role, role === 'admin' ? null : serverIds))
            setEmail('')
            onInvited()
          } catch (err) {
            setError(err.message)
          } finally {
            setBusy(false)
          }
        }}
      >
        <div className="w-72">
          <Field label="Email" type="email" required value={email} onChange={(e) => setEmail(e.target.value)} />
        </div>
        <label className="block">
          <span className="mb-1 block text-sm font-medium text-slate-700">Role</span>
          <select className={`${selectClass} py-2`} value={role} onChange={(e) => setRole(e.target.value)}>
            {roles.map((r) => (
              <option key={r} value={r}>
                {r}
              </option>
            ))}
          </select>
        </label>
        <Button type="submit" disabled={busy}>
          {busy && <Spinner />}
          Invite
        </Button>
      </form>
      <p className="text-sm text-slate-500">{roleHelp[role]}</p>
      {role !== 'admin' && <ServerPicker servers={servers} value={serverIds} onChange={setServerIds} />}
      <ErrorNote>{error}</ErrorNote>
      {sent && (
        <div className="space-y-2 rounded-md bg-slate-50 p-3 text-sm text-slate-700">
          <p>
            {sent.emailed
              ? `We emailed an invite to ${sent.invite.email}. You can also send them this link:`
              : `Send ${sent.invite.email} this link${sent.mail_error ? ` (the email failed: ${sent.mail_error})` : ' (set up email under General to send invites)'}:`}
          </p>
          <CopyBox text={sent.link} />
          <p className="text-slate-500">It works once, for 7 days. It is shown only now.</p>
        </div>
      )}
    </div>
  )
}

export function TeamCard() {
  const { user } = useAuth()
  const owner = can(user, 'owner')
  const [team, setTeam] = useState(null)
  const [error, setError] = useState('')

  const load = useCallback(() => {
    api.team().then(setTeam, (err) => setError(err.message))
  }, [])
  useEffect(load, [load])
  const [servers, setServers] = useState([])
  useEffect(() => {
    api.servers().then(setServers, () => {})
  }, [])

  const act = async (fn) => {
    setError('')
    try {
      await fn()
      load()
    } catch (err) {
      setError(err.message)
    }
  }

  return (
    <Card className="space-y-5 p-5">
      <div>
        <h2 className="font-medium">Team</h2>
        <p className="mt-1 text-sm text-slate-500">
          Everyone here works on the same servers and sites, each with their own login and a role.
          {!owner && ' Only the owner can invite people or change roles.'}
        </p>
      </div>
      <ErrorNote>{error}</ErrorNote>
      {!team ? (
        <Spinner />
      ) : (
        <>
          <label className="flex items-start gap-2 text-sm">
            <input
              type="checkbox"
              className="mt-0.5"
              checked={team.require_2fa}
              disabled={!owner}
              onChange={(e) => act(() => api.setTeamSettings({ require_2fa: e.target.checked }))}
            />
            <span>
              <span className="font-medium text-slate-800">Require two-factor login for everyone</span>
              <span className="block text-slate-500">
                Anyone without it can only set it up after logging in, until it is on. You need it on yourself first.
              </span>
            </span>
          </label>
          <ul className="divide-y divide-slate-100 text-sm">
            {team.members.map((m) => (
              <li key={m.id} className="flex flex-wrap items-center gap-x-3 gap-y-1 py-2">
                <span className="font-medium text-slate-800">{m.email}</span>
                {m.id === user.id && <span className="text-xs text-slate-400">you</span>}
                <span className={`text-xs ${m.two_factor ? 'text-emerald-700' : 'text-amber-700'}`}>
                  {m.two_factor ? 'two-factor on' : 'no two-factor'}
                </span>
                <MemberServers
                  member={m}
                  servers={servers}
                  canEdit={owner}
                  onSave={(ids) => act(() => api.setMemberServers(m.id, ids))}
                />
                <span className="ml-auto flex items-center gap-3">
                  {owner && m.role !== 'owner' ? (
                    <>
                      <select
                        className={selectClass}
                        aria-label={`Role of ${m.email}`}
                        value={m.role}
                        onChange={(e) => act(() => api.setMemberRole(m.id, e.target.value))}
                      >
                        {team.roles.map((r) => (
                          <option key={r} value={r}>
                            {r}
                          </option>
                        ))}
                      </select>
                      <RemoveButton label={`Remove ${m.email}`} onConfirm={() => act(() => api.removeMember(m.id))} />
                    </>
                  ) : (
                    <span className="text-slate-600" title={roleHelp[m.role]}>
                      {m.role}
                    </span>
                  )}
                </span>
              </li>
            ))}
          </ul>
          {owner && (
            <>
              <InviteForm roles={team.roles} servers={servers} onInvited={load} />
              {team.invites.length > 0 && (
                <div>
                  <h3 className="text-sm font-medium text-slate-700">Waiting to join</h3>
                  <ul className="mt-1 divide-y divide-slate-100 text-sm">
                    {team.invites.map((i) => (
                      <li key={i.id} className="flex flex-wrap items-center gap-3 py-2">
                        <span>{i.email}</span>
                        <span className="text-slate-500">{i.role}</span>
                        <span className="text-xs text-slate-400">invited {timeAgo(i.created_at)}</span>
                        <button
                          className="ml-auto text-red-600 hover:underline"
                          onClick={() => act(() => api.deleteInvite(i.id))}
                        >
                          Cancel invite
                        </button>
                      </li>
                    ))}
                  </ul>
                </div>
              )}
            </>
          )}
        </>
      )}
    </Card>
  )
}

// RemoveButton asks again in place, without a browser dialog.
function RemoveButton({ label, onConfirm }) {
  const [asking, setAsking] = useState(false)
  if (!asking) {
    return (
      <button className="text-red-600 hover:underline" onClick={() => setAsking(true)}>
        Remove
      </button>
    )
  }
  return (
    <span className="flex items-center gap-2">
      <span className="text-slate-600">Remove their login?</span>
      <button className="font-medium text-red-600 hover:underline" aria-label={label} onClick={onConfirm}>
        Yes, remove
      </button>
      <button className="text-slate-500 hover:underline" onClick={() => setAsking(false)}>
        No
      </button>
    </span>
  )
}
