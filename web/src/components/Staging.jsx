// Staging copies of a site, on the same server, and pushing one to live.
import { useState } from 'react'
import { Link, useNavigate } from 'react-router-dom'
import { api } from '../api.js'
import { usePolling } from '../usePolling.js'
import { Button, Card, ErrorNote, Field, Spinner } from './ui.jsx'
import { JobLog } from './Jobs.jsx'

export function StagingCard({ site, online }) {
  return site.staging_of ? <StagingCopy site={site} online={online} /> : <MakeStaging site={site} online={online} />
}

// MakeStaging is on a live site: a link to its staging copy, or a way to make one.
function MakeStaging({ site, online }) {
  const { data: copies } = usePolling(() => api.stagingSites(site.id), 10000, site.id)
  const [domain, setDomain] = useState(`staging.${site.domain}`)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const navigate = useNavigate()

  const make = async (e) => {
    e.preventDefault()
    setError('')
    setBusy(true)
    try {
      const res = await api.createStaging(site.id, domain.trim())
      navigate(`/sites/${res.site.id}`)
    } catch (err) {
      setError(err.message)
      setBusy(false)
    }
  }

  return (
    <Card className="space-y-3 p-5">
      <h2 className="font-medium">Staging</h2>
      {copies?.length > 0 ? (
        <p className="text-sm">
          Staging copy:{' '}
          <Link to={`/sites/${copies[0].id}`} className="font-medium text-indigo-600 hover:underline">
            {copies[0].domain}
          </Link>
          . Try changes there, then push them here from its page.
        </p>
      ) : (
        <form onSubmit={make} className="space-y-3">
          <p className="text-sm text-slate-600">
            A copy of this site on the same server, under another domain, to try changes without touching the live site. It gets its own system
            user, the site's files from a fresh backup, and a copy of each database in the site's backups (named <code className="font-mono">…_stg</code>)
            with a user of its own; only <code className="font-mono">DB_DATABASE</code>, <code className="font-mono">DB_USERNAME</code> and{' '}
            <code className="font-mono">DB_PASSWORD</code> in its <code className="font-mono">.env</code> are changed to point at them. Point the
            domain at this server; anything else that names the live site, such as <code className="font-mono">APP_URL</code>, is yours to change.
          </p>
          <div className="max-w-sm">
            <Field label="Staging domain" value={domain} onChange={(e) => setDomain(e.target.value)} required />
          </div>
          <ErrorNote>{error}</ErrorNote>
          <Button type="submit" className="px-2.5 py-1 text-xs" disabled={busy || !online || site.status !== 'active'}>
            {busy && <Spinner />}
            Make a staging copy
          </Button>
        </form>
      )}
    </Card>
  )
}

// StagingCopy is on a staging site: how its latest copy or push went, and a
// form to push it to the live site.
function StagingCopy({ site, online }) {
  const { data: live } = usePolling(() => api.site(site.staging_of), 15000, site.staging_of)
  const { data: backups } = usePolling(() => api.siteBackups(site.id), 15000, site.id)
  const [files, setFiles] = useState(true)
  const [databases, setDatabases] = useState(null)
  const [confirm, setConfirm] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [jobId, setJobId] = useState(null)

  const copies = (backups?.databases ?? []).map((d) => d.name).filter((n) => n.endsWith('_stg'))
  const picked = databases ?? []
  const toggle = (n) => setDatabases(picked.includes(n) ? picked.filter((x) => x !== n) : [...picked, n])
  const latestJob = jobId ?? site.staging_job_id

  const pushIt = async (e) => {
    e.preventDefault()
    setError('')
    setBusy(true)
    try {
      const res = await api.pushStaging(site.id, { confirm, files, databases: picked })
      setJobId(res.job.id)
      setConfirm('')
    } catch (err) {
      setError(err.message)
    } finally {
      setBusy(false)
    }
  }

  return (
    <Card className="space-y-4 p-5">
      <div>
        <h2 className="font-medium">Staging copy</h2>
        <p className="mt-1 text-sm text-slate-600">
          This site is a staging copy of{' '}
          {live ? (
            <Link to={`/sites/${live.id}`} className="font-medium text-indigo-600 hover:underline">
              {live.domain}
            </Link>
          ) : (
            '…'
          )}
          .
        </p>
      </div>
      {latestJob && (
        <div className="space-y-1">
          <h3 className="text-xs font-medium text-slate-500">Latest copy or push</h3>
          <JobLog jobId={latestJob} />
        </div>
      )}
      {live && (
        <form onSubmit={pushIt} className="space-y-3 rounded-md border border-red-200 p-4">
          <div>
            <h3 className="text-sm font-medium text-red-700">Push to {live.domain}</h3>
            <p className="mt-1 text-xs text-slate-600">
              What you tick replaces the live site's: its files (the live <code className="font-mono">.env</code> is always kept) and each chosen
              database's contents. The live site is backed up first, and nothing is pushed if that backup fails, so you can undo a push by restoring
              that backup from the live site's Backups tab.
            </p>
          </div>
          <label className="flex items-center gap-2 text-sm">
            <input type="checkbox" checked={files} onChange={(e) => setFiles(e.target.checked)} /> The files
          </label>
          {copies.map((n) => (
            <label key={n} className="flex items-center gap-2 text-sm">
              <input type="checkbox" checked={picked.includes(n)} onChange={() => toggle(n)} />
              The database <span className="font-mono">{n}</span> into <span className="font-mono">{n.replace(/_stg$/, '')}</span>
            </label>
          ))}
          <div className="max-w-sm">
            <Field label={`Type ${live.domain} to confirm`} value={confirm} onChange={(e) => setConfirm(e.target.value)} />
          </div>
          <ErrorNote>{error}</ErrorNote>
          <Button
            type="submit"
            variant="danger"
            className="px-2.5 py-1 text-xs"
            disabled={busy || !online || confirm !== live.domain || (!files && picked.length === 0)}
          >
            {busy && <Spinner />}
            Push to live
          </Button>
        </form>
      )}
    </Card>
  )
}
