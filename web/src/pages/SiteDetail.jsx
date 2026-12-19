import { useEffect, useState } from 'react'
import { Link, useNavigate, useParams, useSearchParams } from 'react-router-dom'
import { api } from '../api.js'
import { usePolling } from '../usePolling.js'
import { useAuth } from '../App.jsx'
import { Button, Card, ErrorNote, Field, Spinner, StatusDot } from '../components/ui.jsx'
import { JobLog, JobStatus, jobLabel } from '../components/Jobs.jsx'
import { SiteStatus, isApp, parseNames, sitePending, siteTypeLabel } from '../components/Sites.jsx'
import { DeploymentsTab } from '../components/Deploy.jsx'
import { EnvTab } from '../components/EnvEditor.jsx'
import { SiteBackupsTab } from '../components/Backups.jsx'
import { StagingCard } from '../components/Staging.jsx'
import { FileManager } from '../components/Files.jsx'
import { WorkersTab } from '../components/Workers.jsx'
import { timeAgo } from '../format.js'

export default function SiteDetail() {
  const { id } = useParams()
  const navigate = useNavigate()
  const { data: site, error, refresh } = usePolling(() => api.site(id), 2000, id)
  const { data: server } = usePolling(() => (site ? api.server(site.server_id) : Promise.resolve(null)), 5000, site?.server_id)
  const { data: stats } = usePolling(() => (site ? api.stats(site.server_id) : Promise.resolve(null)), 5000, site?.server_id)
  const [openJob, setOpenJob] = useState(null)
  const [searchParams, setSearchParams] = useSearchParams()
  const tab = ['deployments', 'environment', 'files', 'workers', 'backups'].includes(searchParams.get('tab')) ? searchParams.get('tab') : 'overview'

  // Once a delete has gone through, the site is gone: go back to its server.
  const [lastServer, setLastServer] = useState(null)
  useEffect(() => {
    if (site) setLastServer(site.server_id)
  }, [site])
  useEffect(() => {
    if (error?.status === 404 && lastServer) navigate(`/servers/${lastServer}?tab=sites`, { replace: true })
  }, [error, lastServer, navigate])

  if (error?.status === 404 && !lastServer) {
    return (
      <Card className="p-10 text-center">
        <p>This site does not exist.</p>
        <Link to="/servers" className="mt-3 inline-block text-sm text-indigo-600 hover:underline">
          Back to servers
        </Link>
      </Card>
    )
  }
  if (!site) return error ? <ErrorNote>{error.message}</ErrorNote> : <Spinner />

  const latestJob = site.jobs[0]
  const shownJob = openJob ?? (latestJob && (sitePending(site.status) || site.status === 'failed') ? latestJob.id : null)

  return (
    <div className="space-y-6">
      <div>
        <Link to={`/servers/${site.server_id}?tab=sites`} className="text-sm text-slate-500 hover:text-slate-900">
          ← {server?.name ?? 'Server'}
        </Link>
        <div className="mt-2 flex flex-wrap items-center gap-x-4 gap-y-2">
          <h1 className="text-2xl font-semibold tracking-tight">{site.domain}</h1>
          <SiteStatus status={site.status} />
          {server && <StatusDot online={server.online} />}
        </div>
        {site.status === 'failed' && site.error && <p className="mt-2 text-sm text-red-600">{site.error}</p>}
      </div>

      <div className="flex gap-1 border-b border-slate-200" role="tablist">
        {[
          ['overview', 'Overview'],
          ['deployments', 'Deployments'],
          ['environment', 'Environment'],
          ['files', 'Files'],
          ['workers', isApp(site.type) ? 'App & workers' : 'Workers'],
          ['backups', 'Backups'],
        ].map(([id, label]) => (
          <button
            key={id}
            role="tab"
            aria-selected={tab === id}
            className={`-mb-px border-b-2 px-3 py-2 text-sm font-medium ${
              tab === id ? 'border-indigo-600 text-indigo-700' : 'border-transparent text-slate-500 hover:text-slate-900'
            }`}
            onClick={() => setSearchParams(id === 'overview' ? {} : { tab: id }, { replace: true })}
          >
            {label}
          </button>
        ))}
      </div>

      {tab === 'deployments' && <DeploymentsTab site={site} online={!!server?.online} onChange={refresh} />}
      {tab === 'environment' && server && <EnvTab site={site} online={server.online} />}
      {tab === 'files' && server && (
        <FileManager serverId={site.server_id} scope={{ siteId: site.id }} online={server.online && !sitePending(site.status)} />
      )}
      {tab === 'workers' && <WorkersTab site={site} online={!!server?.online && !sitePending(site.status)} />}
      {tab === 'backups' && <SiteBackupsTab site={site} online={!!server?.online} />}
      {tab === 'overview' && (
        <>
          <Card>
            <dl className="grid gap-x-6 gap-y-3 px-5 py-4 text-sm sm:grid-cols-[10rem_1fr]">
              <dt className="text-slate-500">Domain</dt>
              <dd>
                <a href={`${site.ssl ? 'https' : 'http'}://${site.domain}`} target="_blank" rel="noreferrer" className="text-indigo-600 hover:underline">
                  {site.domain}
                </a>
                {site.aliases.length > 0 && <span className="text-slate-500"> · {site.aliases.join(', ')}</span>}
              </dd>
              <dt className="text-slate-500">Type</dt>
              <dd>{siteTypeLabel(site)}</dd>
              {isApp(site.type) && (
                <>
                  <dt className="text-slate-500">App address</dt>
                  <dd>
                    <span className="font-mono">127.0.0.1:{site.port}</span>
                    <span className="block text-xs text-slate-500">
                      Nginx passes every request here. Set the app's start command on the{' '}
                      <Link to={`/sites/${site.id}?tab=workers`} className="text-indigo-600 hover:underline">
                        App &amp; workers
                      </Link>{' '}
                      tab; it gets the port as <code className="font-mono">$PORT</code>.
                    </span>
                  </dd>
                </>
              )}
              <dt className="text-slate-500">System user</dt>
              <dd className="font-mono">{site.system_user}</dd>
              <dt className="text-slate-500">Site folder</dt>
              <dd className="font-mono break-all">{site.dir}</dd>
              <dt className="text-slate-500">Web root</dt>
              <dd className="font-mono break-all">{isApp(site.type) && !site.web_dir ? <span className="font-sans text-slate-500">None</span> : site.root}</dd>
            </dl>
          </Card>

          <SSLCard site={site} inventory={stats?.inventory} onIssued={refresh} />

          <SettingsCard key={`${site.php_version}|${site.web_dir}|${site.aliases.join(',')}`} site={site} inventory={stats?.inventory} onSaved={refresh} />
          <StagingCard site={site} online={!!server?.online} />

          <Card>
            <div className="border-b border-slate-100 px-5 py-3">
              <h2 className="font-medium">Activity</h2>
            </div>
            {site.jobs.length === 0 ? (
              <p className="px-5 py-6 text-sm text-slate-500">Nothing yet.</p>
            ) : (
              <ul className="divide-y divide-slate-100">
                {site.jobs.map((j) => (
                  <li key={j.id}>
                    <button
                      className={`flex w-full flex-wrap items-center gap-3 px-5 py-3 text-left hover:bg-slate-50 ${shownJob === j.id ? 'bg-slate-50' : ''}`}
                      onClick={() => setOpenJob(shownJob === j.id ? 0 : j.id)}
                    >
                      <JobStatus status={j.status} />
                      <span className="text-sm">{jobLabel(j.action, j.params)}</span>
                      <span className="ml-auto text-xs text-slate-500">
                        {j.actor ? `${j.actor} · ` : ''}
                        {timeAgo(j.created_at)}
                      </span>
                    </button>
                    {shownJob === j.id && (
                      <div className="px-5 pb-4">
                        <JobLog jobId={j.id} />
                      </div>
                    )}
                  </li>
                ))}
              </ul>
            )}
          </Card>

          <DeleteCard site={site} onDeleted={refresh} />
        </>
      )}
    </div>
  )
}

function SSLCard({ site, inventory, onIssued }) {
  const { user } = useAuth()
  const [email, setEmail] = useState(site.acme_email || user?.email || '')
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const cert = site.certificate
  const names = [site.domain, ...site.aliases]
  const uncovered = cert ? names.filter((n) => !cert.names.includes(n)) : []
  const daysLeft = cert ? Math.floor((new Date(cert.not_after) - Date.now()) / 86400000) : null
  const noCertbot = inventory && !inventory.certbot

  const issue = async (e) => {
    e.preventDefault()
    setError('')
    setBusy(true)
    try {
      await api.issueSSL(site.id, email.trim())
      onIssued()
    } catch (err) {
      setError(err.message)
    } finally {
      setBusy(false)
    }
  }

  if (site.ssl) {
    return (
      <Card className="px-5 py-4">
        <h2 className="font-medium">HTTPS</h2>
        {cert ? (
          <p className="mt-2 text-sm text-slate-600">
            Let's Encrypt certificate for {cert.names.join(', ')}, valid until {new Date(cert.not_after).toLocaleDateString()}
            {daysLeft !== null && ` (${daysLeft} days)`}. Certbot renews it automatically before it expires.
          </p>
        ) : (
          <p className="mt-2 text-sm text-slate-600">HTTPS is on. The certificate details appear once the server reports them.</p>
        )}
        {uncovered.length > 0 && (
          <p className="mt-2 text-sm text-amber-700">
            Not covered yet: {uncovered.join(', ')}. Saving the site's settings asks for a new certificate.
          </p>
        )}
        {cert && daysLeft < 14 && <p className="mt-2 text-sm text-red-600">The certificate expires soon. Check that renewal works on the server.</p>}
      </Card>
    )
  }

  return (
    <Card>
      <form onSubmit={issue} className="space-y-3 px-5 py-4">
        <h2 className="font-medium">HTTPS</h2>
        <p className="text-sm text-slate-600">
          Get a free Let's Encrypt certificate for {names.join(', ')}. Every name must already point at this server and port 80 must be
          reachable. Afterwards HTTP redirects to HTTPS, and the certificate renews automatically.
        </p>
        {noCertbot && <p className="rounded-md bg-amber-50 px-3 py-2 text-sm text-amber-800">Install Certbot from the server's Stack tab first.</p>}
        <div className="max-w-sm">
          <Field label="Email for expiry notices" type="email" value={email} onChange={(e) => setEmail(e.target.value)} required />
        </div>
        <p className="text-xs text-slate-500">
          By getting a certificate you agree to the{' '}
          <a href="https://letsencrypt.org/repository/" target="_blank" rel="noreferrer" className="underline">
            Let's Encrypt Subscriber Agreement
          </a>
          .
        </p>
        <ErrorNote>{error}</ErrorNote>
        <Button type="submit" disabled={busy || noCertbot || sitePending(site.status)}>
          {busy && <Spinner />}
          Get certificate
        </Button>
      </form>
    </Card>
  )
}

function SettingsCard({ site, inventory, onSaved }) {
  const [php, setPhp] = useState(site.php_version)
  const [aliases, setAliases] = useState(site.aliases.join(', '))
  const [webDir, setWebDir] = useState(site.web_dir)
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)

  const isPHP = site.type === 'php'
  const versions = [...new Set([...(inventory?.php ?? []), site.php_version])].sort()
  const changed = php !== site.php_version || webDir !== site.web_dir || parseNames(aliases).join(',') !== site.aliases.join(',')

  const save = async (e) => {
    e.preventDefault()
    setError('')
    setBusy(true)
    try {
      const body = { aliases: parseNames(aliases), web_dir: webDir }
      if (isPHP) body.php_version = php
      await api.updateSite(site.id, body)
      onSaved()
    } catch (err) {
      setError(err.message)
    } finally {
      setBusy(false)
    }
  }

  return (
    <Card>
      <form onSubmit={save} className="space-y-4 px-5 py-4">
        <h2 className="font-medium">Settings</h2>
        <div className={`grid gap-4 ${isPHP ? 'sm:grid-cols-3' : 'sm:grid-cols-2'}`}>
          {isPHP && (
            <label className="block">
              <span className="mb-1 block text-sm font-medium text-slate-700">PHP version</span>
              <select
                className="block w-full rounded-md border border-slate-300 bg-white px-3 py-2 text-sm shadow-sm"
                value={php}
                onChange={(e) => setPhp(e.target.value)}
              >
                {versions.map((v) => (
                  <option key={v} value={v}>
                    PHP {v}
                  </option>
                ))}
              </select>
            </label>
          )}
          <Field label="Aliases" placeholder="www.example.com" value={aliases} onChange={(e) => setAliases(e.target.value)} />
          <Field
            label={isApp(site.type) ? 'Web directory (optional)' : 'Web directory'}
            placeholder={isPHP ? 'public' : isApp(site.type) ? 'none' : 'the site folder'}
            value={webDir}
            onChange={(e) => setWebDir(e.target.value)}
          />
        </div>
        <ErrorNote>{error}</ErrorNote>
        <Button type="submit" disabled={busy || !changed || site.status === 'deleting'}>
          {busy && <Spinner />}
          Save changes
        </Button>
      </form>
    </Card>
  )
}

function DeleteCard({ site, onDeleted }) {
  const [deleteFiles, setDeleteFiles] = useState(false)
  const [confirmText, setConfirmText] = useState('')
  const [error, setError] = useState('')

  const remove = async (e) => {
    e.preventDefault()
    setError('')
    try {
      await api.deleteSite(site.id, deleteFiles)
      onDeleted()
    } catch (err) {
      setError(err.message)
    }
  }

  return (
    <Card className="border-red-200">
      <form onSubmit={remove} className="space-y-3 px-5 py-4">
        <h2 className="font-medium text-red-700">Delete site</h2>
        <p className="text-sm text-slate-600">
          Removes the site's Nginx config{site.type === 'php' ? ' and PHP-FPM pool' : ''}, so the server stops serving it. The files in {site.dir} stay unless you choose
          otherwise. Backups of the site are kept; find them on the server's Backups tab.
        </p>
        <label className="flex items-center gap-2 text-sm">
          <input type="checkbox" checked={deleteFiles} onChange={(e) => setDeleteFiles(e.target.checked)} />
          Also delete the system user {site.system_user} and all files in {`/home/${site.system_user}`}
        </label>
        <Field
          label={`Type ${site.domain} to confirm`}
          value={confirmText}
          onChange={(e) => setConfirmText(e.target.value)}
          autoComplete="off"
        />
        <ErrorNote>{error}</ErrorNote>
        <Button variant="danger" type="submit" disabled={confirmText.trim() !== site.domain || site.status === 'deleting'}>
          {site.status === 'deleting' ? 'Deleting…' : 'Delete site'}
        </Button>
      </form>
    </Card>
  )
}
