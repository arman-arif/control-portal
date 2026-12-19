// gitlab.com and Bitbucket connected by OAuth, in Settings.
import { useState } from 'react'
import { useSearchParams } from 'react-router-dom'
import { api } from '../api.js'
import { usePolling } from '../usePolling.js'
import { Button, Card, CopyBox, ErrorNote, Field, Spinner } from './ui.jsx'

export const gitHostNames = { gitlab: 'GitLab', bitbucket: 'Bitbucket' }

// Where to register the OAuth application, and what to tick there.
const setup = {
  gitlab: {
    where: 'On gitlab.com, open your avatar → Edit profile → Applications → Add new application.',
    what: 'Give it this redirect URI, keep "Confidential" ticked, and tick the api scope. Then paste its Application ID and Secret here.',
    idLabel: 'Application ID',
    secretLabel: 'Secret',
  },
  bitbucket: {
    where: 'On bitbucket.org, open the workspace settings → OAuth consumers → Add consumer.',
    what: 'Give it this callback URL, leave "This is a private consumer" ticked, and give it the permissions Repositories: Admin and Webhooks: Read and write. Then paste its Key and Secret here.',
    idLabel: 'Key',
    secretLabel: 'Secret',
  },
}

function HostRow({ host, onChange }) {
  const name = gitHostNames[host.provider]
  const help = setup[host.provider]
  const [editing, setEditing] = useState(false)
  const [clientId, setClientId] = useState('')
  const [clientSecret, setClientSecret] = useState('')
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)

  const run = async (fn) => {
    setError('')
    setBusy(true)
    try {
      await fn()
    } catch (err) {
      setError(err.message)
    } finally {
      setBusy(false)
    }
  }
  const connect = () =>
    run(async () => {
      const { url } = await api.connectGitHost(host.provider)
      window.location.assign(url)
    })
  const save = (e) => {
    e.preventDefault()
    run(async () => {
      await api.saveGitApp(host.provider, clientId.trim(), clientSecret.trim())
      setEditing(false)
      setClientSecret('')
      await onChange()
    })
  }
  const remove = () =>
    confirm(`Remove the ${name} connection? Sites keep deploying with their deploy keys; Keel just can't list repositories or add keys there.`) &&
    run(async () => {
      await api.deleteGitHost(host.provider)
      await onChange()
    })

  return (
    <li className="space-y-3 py-4">
      <div className="flex flex-wrap items-center gap-3">
        <span className="font-medium">{name}</span>
        {host.connected ? (
          <span className="rounded-full bg-emerald-50 px-2 py-0.5 text-xs font-medium text-emerald-700">connected as {host.username}</span>
        ) : host.configured ? (
          <span className="rounded-full bg-amber-50 px-2 py-0.5 text-xs font-medium text-amber-700">not connected yet</span>
        ) : (
          <span className="text-sm text-slate-500">not set up</span>
        )}
        <span className="ml-auto flex gap-2">
          {host.configured && (
            <Button variant={host.connected ? 'secondary' : 'primary'} disabled={busy} onClick={connect}>
              {host.connected ? 'Connect again' : `Connect ${name}`}
            </Button>
          )}
          {!editing && (
            <Button variant="secondary" onClick={() => setEditing(true)}>
              {host.configured ? 'Change application' : 'Set up'}
            </Button>
          )}
          {host.configured && (
            <Button variant="secondary" disabled={busy} onClick={remove}>
              Remove
            </Button>
          )}
        </span>
      </div>
      <ErrorNote>{error}</ErrorNote>
      {editing && (
        <form onSubmit={save} className="space-y-3 rounded-md bg-slate-50 p-4">
          <p className="text-sm text-slate-600">
            {help.where} {help.what}
          </p>
          <CopyBox text={host.callback_url} />
          <div className="grid gap-3 sm:grid-cols-2">
            <Field label={help.idLabel} value={clientId} onChange={(e) => setClientId(e.target.value)} required autoComplete="off" />
            <Field
              label={help.secretLabel}
              type="password"
              value={clientSecret}
              onChange={(e) => setClientSecret(e.target.value)}
              required
              autoComplete="off"
            />
          </div>
          <div className="flex gap-2">
            <Button type="submit" disabled={busy}>
              {busy && <Spinner />}
              Save application
            </Button>
            <Button type="button" variant="secondary" onClick={() => setEditing(false)}>
              Cancel
            </Button>
          </div>
        </form>
      )}
    </li>
  )
}

export function GitHostsCard() {
  const { data, error, refresh } = usePolling(() => api.gitHosts(), 15000)
  const [params, setParams] = useSearchParams()
  const connected = params.get('git')
  const failure = params.get('git_error') || ''
  return (
    <Card>
      <div className="border-b border-slate-100 px-5 py-3">
        <h2 className="font-medium">GitLab and Bitbucket</h2>
      </div>
      <div className="px-5 py-4">
        <p className="text-sm text-slate-600">
          Optional. Connect gitlab.com or Bitbucket and a site's Deployments tab lets you pick a repository from a list, and adds the site's
          deploy key and webhook there for you. Deploys still use each site's own key; the connection never goes to a server.
        </p>
        {connected && gitHostNames[connected] && (
          <p className="mt-3 flex rounded-md bg-emerald-50 px-3 py-2 text-sm text-emerald-800">
            {gitHostNames[connected]} is connected.
            <button className="ml-auto text-emerald-700" onClick={() => setParams({}, { replace: true })}>
              ×
            </button>
          </p>
        )}
        <div className="mt-3">
          <ErrorNote>{failure || error?.message}</ErrorNote>
        </div>
        {!data ? (
          <Spinner />
        ) : (
          <ul className="divide-y divide-slate-100">
            {data.map((h) => (
              <HostRow key={h.provider} host={h} onChange={refresh} />
            ))}
          </ul>
        )}
      </div>
    </Card>
  )
}
