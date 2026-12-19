// Deploying a site from GitHub: repository, deploy key, webhook, script and history.
import { useState } from 'react'
import { api } from '../api.js'
import { usePolling } from '../usePolling.js'
import { Button, Card, CopyBox, ErrorNote, Field, Spinner } from './ui.jsx'
import { JobLog, JobStatus } from './Jobs.jsx'
import { timeAgo } from '../format.js'

// The repository's page on its host, from either form of its address.
const repoLink = (url) => url.replace(/^git@([^:]+):/, 'https://$1/').replace(/\.git$/, '')

// Hosts whose SSH keys the agent carries, as protocol.PinnedHost.
const pinnedHosts = ['github.com', 'gitlab.com', 'bitbucket.org']
// The host of an SSH address as typed, or '' for https and owner/repo.
const sshHost = (repo) => repo.trim().match(/^git@([^:]+):/)?.[1] ?? ''

// Where each host keeps deploy keys and webhooks, and what its webhook form asks for.
const providers = {
  github: {
    name: 'GitHub',
    keys: (link) => `${link}/settings/keys/new`,
    hooks: (link) => `${link}/settings/hooks/new`,
    hookHelp: (
      <>
        add this payload URL with content type <code className="font-mono">application/json</code>, the secret below, and just the push
        event
      </>
    ),
  },
  gitlab: {
    name: 'GitLab',
    keys: (link) => `${link}/-/settings/repository`,
    hooks: (link) => `${link}/-/hooks`,
    hookHelp: <>add this URL, put the secret below in "Secret token", and tick only "Push events"</>,
  },
  bitbucket: {
    name: 'Bitbucket',
    keys: (link) => `${link}/admin/access-keys/`,
    hooks: (link) => `${link}/admin/webhooks`,
    hookHelp: <>add this URL, put the secret below in "Secret", and keep the "Repository push" trigger</>,
  },
}

export function DeploymentsTab({ site, online, onChange }) {
  const { data: deployments, refresh } = usePolling(() => api.deployments(site.id), 2000, site.id)
  const [open, setOpen] = useState(null)
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const running = deployments?.find((d) => d.status === 'queued' || d.status === 'running')
  const needsKey = site.repo_url.startsWith('git@') && !site.deploy_key

  const deploy = async () => {
    setError('')
    setBusy(true)
    try {
      const d = await api.deploy(site.id)
      setOpen(d.id)
      refresh()
    } catch (err) {
      setError(err.message)
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="space-y-6">
      <RepositoryCard site={site} onChange={onChange} />
      {site.repo_url && (
        <Card>
          <div className="flex flex-wrap items-center gap-3 border-b border-slate-100 px-5 py-3">
            <h2 className="font-medium">Deployments</h2>
            <Button className="ml-auto px-2.5 py-1 text-xs" onClick={deploy} disabled={busy || !online || needsKey || !!running}>
              {(busy || running) && <Spinner />}
              {running ? 'Deploying…' : 'Deploy now'}
            </Button>
          </div>
          {error && (
            <div className="px-5 pt-3">
              <ErrorNote>{error}</ErrorNote>
            </div>
          )}
          {!deployments ? (
            <div className="px-5 py-6">
              <Spinner />
            </div>
          ) : deployments.length === 0 ? (
            <p className="px-5 py-6 text-sm text-slate-500">No deployments yet.</p>
          ) : (
            <ul className="divide-y divide-slate-100">
              {deployments.map((d) => {
                const shown = open === d.id || (open === null && d === running)
                return (
                  <li key={d.id}>
                    <button
                      className={`flex w-full flex-wrap items-center gap-3 px-5 py-3 text-left hover:bg-slate-50 ${shown ? 'bg-slate-50' : ''}`}
                      onClick={() => setOpen(shown ? 0 : d.id)}
                    >
                      <JobStatus status={d.status} />
                      <span className="font-mono text-xs text-slate-500">{d.commit_sha ? d.commit_sha.slice(0, 7) : '—'}</span>
                      <span className="min-w-0 flex-1 truncate text-sm">{d.commit_message || (d.trigger === 'push' ? 'Push' : 'Manual deploy')}</span>
                      <span className="text-xs text-slate-500">
                        {d.trigger === 'push' ? 'push' : 'manual'} · {timeAgo(d.created_at)}
                      </span>
                    </button>
                    {shown && d.job_id && (
                      <div className="px-5 pb-4">
                        <JobLog jobId={d.job_id} />
                      </div>
                    )}
                  </li>
                )
              })}
            </ul>
          )}
        </Card>
      )}
      {site.repo_url && <ScriptCard key={site.deploy_script + site.deploy_timeout} site={site} onChange={onChange} />}
    </div>
  )
}

function RepositoryCard({ site, onChange }) {
  const { data: app } = usePolling(() => api.githubApp(), 60000)
  const [useApp, setUseApp] = useState(site.github_installation_id != null)
  const [appRepos, setAppRepos] = useState(null)
  const [repo, setRepo] = useState(site.repo_url)
  const [branch, setBranch] = useState(site.branch || 'main')
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const [secret, setSecret] = useState('')
  const [scan, setScan] = useState(null) // host keys waiting to be confirmed
  const { data: gitHosts } = usePolling(() => api.gitHosts(), 60000)
  const connectedHosts = (gitHosts ?? []).filter((h) => h.connected)
  const [pickFrom, setPickFrom] = useState(null) // provider whose repositories are listed
  const [hostRepos, setHostRepos] = useState(null)
  const [connectNote, setConnectNote] = useState('')
  const openPicker = async (p) => {
    setPickFrom(p)
    setHostRepos(null)
    setError('')
    try {
      setHostRepos(await api.gitHostRepos(p))
    } catch (err) {
      setError(err.message)
      setPickFrom(null)
    }
  }
  // Adds the site's key and webhook through the account's connection.
  const connectRepo = async () => {
    setError('')
    setBusy(true)
    try {
      const res = await api.connectRepository(site.id)
      setConnectNote(
        res.key_added || res.webhook_added
          ? `Added ${[res.key_added && 'the deploy key', res.webhook_added && 'the webhook'].filter(Boolean).join(' and ')}. Pushes to ${site.branch} now deploy.`
          : 'The deploy key and webhook were already there.',
      )
      onChange()
    } catch (err) {
      setError(err.message)
    } finally {
      setBusy(false)
    }
  }
  const canConnect = connectedHosts.some((h) => h.provider === site.repo_provider) && site.repo_host === { gitlab: 'gitlab.com', bitbucket: 'bitbucket.org' }[site.repo_provider]
  const provider = providers[site.repo_provider] ?? providers.github
  const appRepoName = (url) => url.replace(/^https:\/\/github\.com\//, '').replace(/\.git$/, '')
  const picked = useApp ? appRepos?.find((r) => r.full_name === appRepoName(repo)) : null
  const changed =
    repo.trim() !== site.repo_url || branch.trim() !== site.branch || useApp !== (site.github_installation_id != null)

  const chooseApp = async (on) => {
    setUseApp(on)
    setError('')
    if (on && !appRepos) {
      try {
        setAppRepos(await api.githubAppRepos())
      } catch (err) {
        setError(err.message)
      }
    }
  }

  // An SSH host Keel has no keys for must have its keys confirmed, once.
  const needsHostKeys = () => {
    const host = sshHost(repo)
    return !useApp && host && !pinnedHosts.includes(host) && !(host === site.repo_host && site.repo_host_keys?.length > 0)
  }

  const save = async (e, confirmed) => {
    e?.preventDefault()
    setError('')
    setBusy(true)
    try {
      if (!confirmed && needsHostKeys()) {
        setScan(await api.scanHostKeys(site.id, repo.trim()))
        return
      }
      const v = useApp
        ? await api.setRepository(site.id, repo.trim(), branch.trim(), picked?.installation_id ?? site.github_installation_id)
        : await api.setRepository(site.id, repo.trim(), branch.trim(), null, confirmed?.map((k) => k.line))
      setScan(null)
      setRepo(v.repo_url)
      setBranch(v.branch)
      onChange()
    } catch (err) {
      setError(err.message)
    } finally {
      setBusy(false)
    }
  }
  const showSecret = async () => {
    try {
      setSecret((await api.webhookSecret(site.id)).secret)
    } catch (err) {
      setError(err.message)
    }
  }
  const ssh = site.repo_url.startsWith('git@')

  return (
    <Card>
      <form onSubmit={save} className="space-y-4 px-5 py-4">
        <h2 className="font-medium">Repository</h2>
        {app?.configured && (
          <div className="flex flex-wrap gap-4 text-sm">
            <label className="flex items-center gap-2">
              <input type="radio" checked={!useApp} onChange={() => chooseApp(false)} />
              Deploy key or public repository
            </label>
            <label className="flex items-center gap-2">
              <input type="radio" checked={useApp} onChange={() => chooseApp(true)} />
              Through the GitHub App ({app.app.name})
            </label>
          </div>
        )}
        <div className="grid gap-4 sm:grid-cols-[2fr_1fr]">
          {useApp ? (
            <label className="block">
              <span className="mb-1 block text-sm font-medium text-slate-700">Repository</span>
              <select
                className="block w-full rounded-md border border-slate-300 bg-white px-3 py-2 text-sm shadow-sm"
                value={appRepoName(repo)}
                onChange={(e) => {
                  const r = appRepos.find((x) => x.full_name === e.target.value)
                  setRepo(`https://github.com/${r.full_name}.git`)
                  setBranch(r.default_branch)
                }}
                required
              >
                <option value="">{appRepos ? 'Pick a repository' : 'Loading…'}</option>
                {(appRepos ?? []).map((r) => (
                  <option key={r.full_name} value={r.full_name}>
                    {r.full_name}
                    {r.private ? ' (private)' : ''}
                  </option>
                ))}
                {!appRepos && site.github_installation_id != null && <option value={appRepoName(site.repo_url)}>{appRepoName(site.repo_url)}</option>}
              </select>
            </label>
          ) : (
            <Field
              label="Repository"
              placeholder="git@github.com:owner/repo.git"
              value={repo}
              onChange={(e) => {
                setRepo(e.target.value)
                setScan(null)
              }}
              required
            />
          )}
          <Field label="Branch" placeholder="main" value={branch} onChange={(e) => setBranch(e.target.value)} />
        </div>
        {!useApp && connectedHosts.length > 0 && (
          <div className="space-y-2">
            <div className="flex flex-wrap items-center gap-2 text-sm">
              <span className="text-slate-600">Or pick from:</span>
              {connectedHosts.map((h) => (
                <Button key={h.provider} type="button" variant="secondary" className="px-2.5 py-1 text-xs" onClick={() => openPicker(h.provider)}>
                  {providers[h.provider].name} ({h.username})
                </Button>
              ))}
            </div>
            {pickFrom && (
              <select
                className="block w-full rounded-md border border-slate-300 bg-white px-3 py-2 text-sm shadow-sm"
                aria-label={`${providers[pickFrom].name} repository`}
                value=""
                onChange={(e) => {
                  const r = hostRepos.find((x) => x.ssh_url === e.target.value)
                  setRepo(r.ssh_url)
                  if (r.default_branch) setBranch(r.default_branch)
                  setPickFrom(null)
                }}
              >
                <option value="">{hostRepos ? (hostRepos.length ? 'Pick a repository' : 'No repositories you can administer') : 'Loading…'}</option>
                {(hostRepos ?? []).map((r) => (
                  <option key={r.ssh_url} value={r.ssh_url}>
                    {r.full_name}
                    {r.private ? ' (private)' : ''}
                  </option>
                ))}
              </select>
            )}
          </div>
        )}
        <p className="text-xs text-slate-500">
          {useApp
            ? "Keel gets a short-lived, read-only token for the repository at each deploy. Pushes reach Keel through the app's webhook."
            : 'GitHub, GitLab (also your own) or Bitbucket. Use the SSH address (git@host:owner/repo.git) for a private repository; the server gets its own deploy key for it. An https address works for public repositories without a key.'}
        </p>
        {scan && (
          <div className="space-y-2 rounded-md border border-amber-200 bg-amber-50 p-3 text-sm text-amber-900">
            <p>
              Keel doesn't know <span className="font-medium">{scan.host}</span>. This is what it showed the server. Compare the fingerprints
              with the ones its administrator publishes (on GitLab: Help → Instance configuration) before you trust them: a wrong key means
              someone else is answering for that host.
            </p>
            <ul className="space-y-1 font-mono text-xs">
              {scan.keys.map((k) => (
                <li key={k.line} className="break-all">
                  {k.type} {k.fingerprint}
                </li>
              ))}
            </ul>
            <div className="flex gap-2">
              <Button type="button" disabled={busy} onClick={() => save(null, scan.keys)}>
                Trust these keys and save
              </Button>
              <Button type="button" variant="secondary" onClick={() => setScan(null)}>
                Cancel
              </Button>
            </div>
          </div>
        )}
        {!scan && site.repo_host_keys?.length > 0 && (
          <p className="text-xs text-slate-500">
            Trusted host keys of {site.repo_host}: <span className="font-mono">{site.repo_host_keys.map((k) => k.fingerprint).join(', ')}</span>
          </p>
        )}
        <ErrorNote>{error}</ErrorNote>
        {!scan && (
          <Button type="submit" disabled={busy || !changed}>
            {busy && <Spinner />}
            Save repository
          </Button>
        )}
      </form>

      {site.repo_url && site.github_installation_id == null && (
        <div className="space-y-5 border-t border-slate-100 px-5 py-4">
          {ssh && canConnect && (
            <div className="space-y-2 rounded-md bg-indigo-50 p-3 text-sm text-indigo-900">
              <p>
                {provider.name} is connected, so Keel can add the deploy key and the webhook to this repository for you instead of the two
                steps below.
              </p>
              <Button type="button" disabled={busy || !site.deploy_key} onClick={connectRepo}>
                {busy && <Spinner />}
                {site.deploy_key ? 'Add key and webhook' : 'Waiting for the deploy key…'}
              </Button>
              {connectNote && <p className="text-emerald-800">{connectNote}</p>}
            </div>
          )}
          {ssh && (
            <div className="space-y-2">
              <h3 className="text-sm font-medium">1. Deploy key</h3>
              {site.deploy_key ? (
                <>
                  <p className="text-sm text-slate-600">
                    In{' '}
                    <a href={provider.keys(repoLink(site.repo_url))} target="_blank" rel="noreferrer" className="text-indigo-600 hover:underline">
                      the repository's deploy keys on {provider.name}
                    </a>
                    , add this key. Leave write access off.
                  </p>
                  <CopyBox text={site.deploy_key} />
                </>
              ) : (
                <p className="flex items-center gap-2 text-sm text-slate-500">
                  <Spinner /> The server is making the key…
                </p>
              )}
            </div>
          )}
          <div className="space-y-2">
            <h3 className="text-sm font-medium">{ssh ? '2. ' : ''}Deploy on push (optional)</h3>
            <p className="text-sm text-slate-600">
              In{' '}
              <a href={provider.hooks(repoLink(site.repo_url))} target="_blank" rel="noreferrer" className="text-indigo-600 hover:underline">
                the repository's webhooks
              </a>
              , {provider.hookHelp}. Pushes to <code className="font-mono">{site.branch}</code> then deploy automatically. {provider.name}{' '}
              must be able to reach this panel.
            </p>
            <CopyBox text={site.webhook_url} />
            {secret ? (
              <CopyBox text={secret} />
            ) : (
              <Button variant="secondary" className="px-2.5 py-1 text-xs" onClick={showSecret}>
                Show secret
              </Button>
            )}
          </div>
        </div>
      )}
    </Card>
  )
}

function ScriptCard({ site, onChange }) {
  const [script, setScript] = useState(site.deploy_script)
  const [timeout, setTimeoutMinutes] = useState(String(site.deploy_timeout))
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const changed = script !== site.deploy_script || Number(timeout) !== site.deploy_timeout

  const save = async (reset) => {
    setError('')
    setBusy(true)
    try {
      await api.setDeployScript(site.id, reset ? null : script, Number(timeout))
      onChange()
    } catch (err) {
      setError(err.message)
    } finally {
      setBusy(false)
    }
  }

  return (
    <Card>
      <form
        onSubmit={(e) => {
          e.preventDefault()
          save(false)
        }}
        className="space-y-3 px-5 py-4"
      >
        <h2 className="font-medium">Deploy script</h2>
        <p className="text-sm text-slate-600">
          Runs with <code className="font-mono">bash -e</code> as {site.system_user} in {site.dir}, after the code is checked out. Your{' '}
          <code className="font-mono">.env</code> file is left alone.
          {site.type === 'php' && (
            <>
              {' '}
              <code className="font-mono">php</code> is PHP {site.php_version}.
            </>
          )}
          {site.port > 0 && (
            <>
              {' '}
              <code className="font-mono">$KEEL_PORT</code> is the app's port, {site.port}.
            </>
          )}
        </p>
        <textarea
          aria-label="Deploy script"
          className="block h-64 w-full rounded-md border border-slate-300 bg-slate-900 px-3 py-2 font-mono text-xs text-slate-100 shadow-sm"
          value={script}
          onChange={(e) => setScript(e.target.value)}
          spellCheck={false}
        />
        <div className="w-40">
          <Field label="Timeout (minutes)" type="number" min="1" max="180" value={timeout} onChange={(e) => setTimeoutMinutes(e.target.value)} />
        </div>
        <ErrorNote>{error}</ErrorNote>
        <div className="flex gap-2">
          <Button type="submit" disabled={busy || !changed}>
            Save script
          </Button>
          {!site.default_deploy_script && (
            <Button type="button" variant="secondary" disabled={busy} onClick={() => save(true)}>
              Use Keel's default
            </Button>
          )}
        </div>
      </form>
    </Card>
  )
}
