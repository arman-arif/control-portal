// Login users on a server and their SSH keys.
import { useState } from 'react'
import { api } from '../api.js'
import { usePolling } from '../usePolling.js'
import { Button, Card, ErrorNote, Field, Spinner } from './ui.jsx'

const badge = 'rounded px-1.5 py-0.5 text-xs font-medium'

export function UsersCard({ server }) {
  const { data, error, refresh, setData } = usePolling(() => api.serverUsers(server.id), 30000, `${server.id}-${server.root_tools}`)
  const [busy, setBusy] = useState(false)
  const [actionError, setActionError] = useState('')

  // change runs a request that answers with the users afterwards.
  const change = async (fn) => {
    setActionError('')
    setBusy(true)
    try {
      setData(await fn())
      return true
    } catch (err) {
      setActionError(err.message)
      return false
    } finally {
      setBusy(false)
    }
  }

  if (!server.online) return <Card className="p-6 text-sm text-slate-500">Users are read from the server, which is offline.</Card>
  if (!data) return error ? <ErrorNote>{error.message}</ErrorNote> : <Spinner />

  return (
    <div className="space-y-4">
      <p className="text-sm text-slate-500">
        Root and every user with a uid of 1000 or more. A site's user can always get SSH keys (its first key gives it a login shell, so it
        can use SSH and SFTP in its own home; removing its last key takes the shell away). Root, other users and new users need root
        tools, turned on in the Overview.
      </p>
      {error && <ErrorNote>{error.message}</ErrorNote>}
      <ErrorNote>{actionError}</ErrorNote>
      <div className="flex justify-end">
        <Button variant="secondary" onClick={refresh} disabled={busy}>
          Reload
        </Button>
      </div>
      {data.users.map((u) => (
        <UserCard key={u.name} serverId={server.id} user={u} busy={busy} change={change} />
      ))}
      {data.root_tools && <CreateUser serverId={server.id} busy={busy} change={change} />}
    </div>
  )
}

function UserCard({ serverId, user, busy, change }) {
  const [adding, setAdding] = useState(false)
  const [key, setKey] = useState('')

  return (
    <Card className={`space-y-3 p-5 ${user.manageable ? '' : 'opacity-70'}`}>
      <div className="flex flex-wrap items-center gap-2">
        <h2 className="font-mono font-medium">{user.name}</h2>
        {user.uid === 0 && <span className={`${badge} bg-amber-100 text-amber-800`}>root</span>}
        {user.site && <span className={`${badge} bg-slate-100 text-slate-700`}>site {user.site}</span>}
        {user.keel && <span className={`${badge} bg-indigo-50 text-indigo-700`}>made by Keel</span>}
        {user.sudo && user.uid !== 0 && <span className={`${badge} bg-amber-50 text-amber-800`}>sudo</span>}
        <span className="text-xs text-slate-500">
          uid {user.uid} · {user.home} · {user.shell}
        </span>
        {user.keel && (
          <div className="ml-auto flex items-center gap-2">
            <label className="flex items-center gap-1.5 text-sm text-slate-600">
              <input
                type="checkbox"
                checked={user.sudo}
                disabled={busy}
                onChange={(e) => change(() => api.setServerUserSudo(serverId, user.name, e.target.checked))}
              />
              sudo without a password
            </label>
            <Button
              variant="danger"
              disabled={busy}
              onClick={() =>
                confirm(`Delete user ${user.name} and its home folder ${user.home}? Its running processes are stopped.`) && change(() => api.deleteServerUser(serverId, user.name))
              }
            >
              Delete user
            </Button>
          </div>
        )}
      </div>
      {!user.manageable && <p className="text-sm text-slate-500">Turn on root tools to manage this user's keys.</p>}
      {user.keys_error && <ErrorNote>{user.keys_error}</ErrorNote>}
      {user.keys.length === 0 && !user.keys_error && <p className="text-sm text-slate-500">No SSH keys.</p>}
      {user.keys.length > 0 && (
        <ul className="divide-y divide-slate-100 rounded-md border border-slate-200">
          {user.keys.map((k) => (
            <li key={k.fingerprint} className="flex flex-wrap items-center gap-x-3 gap-y-1 px-3 py-2 text-sm">
              <span className="text-slate-500">{k.type}</span>
              <code className="font-mono text-xs break-all">{k.fingerprint}</code>
              {k.comment && <span className="text-slate-600">{k.comment}</span>}
              {user.manageable && (
                <Button
                  variant="danger"
                  className="ml-auto"
                  disabled={busy}
                  onClick={() =>
                    confirm(`Remove the key ${k.comment || k.fingerprint} from ${user.name}?`) &&
                    change(() => api.removeSSHKey(serverId, user.name, k.fingerprint))
                  }
                >
                  Remove
                </Button>
              )}
            </li>
          ))}
        </ul>
      )}
      {user.manageable &&
        (adding ? (
          <form
            className="space-y-2"
            onSubmit={async (e) => {
              e.preventDefault()
              if (await change(() => api.addSSHKey(serverId, user.name, key))) {
                setKey('')
                setAdding(false)
              }
            }}
          >
            <label className="block">
              <span className="mb-1 block text-sm font-medium text-slate-700">Public key</span>
              <textarea
                className="block w-full rounded-md border border-slate-300 px-3 py-2 font-mono text-xs shadow-sm"
                rows={3}
                value={key}
                onChange={(e) => setKey(e.target.value)}
                placeholder="ssh-ed25519 AAAA... you@laptop  (the contents of ~/.ssh/id_ed25519.pub)"
                required
              />
            </label>
            <div className="flex gap-2">
              <Button type="submit" disabled={busy || !key.trim()}>
                Add key
              </Button>
              <Button type="button" variant="secondary" onClick={() => setAdding(false)}>
                Cancel
              </Button>
            </div>
          </form>
        ) : (
          <Button variant="secondary" onClick={() => setAdding(true)} disabled={busy}>
            Add SSH key
          </Button>
        ))}
    </Card>
  )
}

function CreateUser({ serverId, busy, change }) {
  const [name, setName] = useState('')
  const [sudo, setSudo] = useState(false)
  return (
    <Card className="p-5">
      <form
        className="flex flex-wrap items-end gap-3"
        onSubmit={async (e) => {
          e.preventDefault()
          if (await change(() => api.createServerUser(serverId, name.trim(), sudo))) {
            setName('')
            setSudo(false)
          }
        }}
      >
        <div className="min-w-48 flex-1">
          <Field label="New user" value={name} onChange={(e) => setName(e.target.value)} placeholder="deploy" required />
        </div>
        <label className="flex items-center gap-1.5 pb-2 text-sm text-slate-600">
          <input type="checkbox" checked={sudo} onChange={(e) => setSudo(e.target.checked)} />
          sudo without a password
        </label>
        <Button type="submit" disabled={busy || !name.trim()}>
          Create user
        </Button>
      </form>
      <p className="mt-2 text-xs text-slate-500">
        The user gets a home folder and /bin/bash, but no password: add an SSH key to log in.
      </p>
    </Card>
  )
}
