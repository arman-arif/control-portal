// Backups of a site (its folder and chosen databases) or of one database.
import { useEffect, useState } from 'react'
import { api } from '../api.js'
import { usePolling } from '../usePolling.js'
import { Button, Card, ErrorNote, Field, Spinner } from './ui.jsx'
import { JobLog } from './Jobs.jsx'
import { formatBytes, timeAgo } from '../format.js'

const statusStyles = {
  running: 'bg-indigo-50 text-indigo-700',
  ready: 'bg-emerald-50 text-emerald-700',
  failed: 'bg-red-50 text-red-700',
  deleting: 'bg-slate-100 text-slate-600',
}

function BackupStatus({ status }) {
  return <span className={`rounded-full px-2 py-0.5 text-xs font-medium ${statusStyles[status] || ''}`}>{status}</span>
}

export const storageLabel = (d) => `${d.name} (${d.bucket}${d.prefix ? '/' + d.prefix : ''})`

const useDestinations = () => usePolling(() => api.destinations(), 60000).data

// BackupTarget picks where a new backup goes, once there is backup storage.
function BackupTarget({ destinations, value, onChange }) {
  if (!destinations?.length) return null
  return (
    <label className="flex items-center gap-2 text-xs text-slate-600">
      Keep it on
      <select className="rounded-md border border-slate-300 bg-white px-2 py-1 text-xs" value={value} onChange={(e) => onChange(e.target.value)}>
        <option value="">this server</option>
        {destinations.map((d) => (
          <option key={d.id} value={d.id}>
            {storageLabel(d)}
          </option>
        ))}
      </select>
    </label>
  )
}

const destinationName = (destinations, id) => destinations?.find((d) => d.id === id)?.name ?? 'backup storage'

// BackupList shows backups newest first, each with its job's log on demand.
// withNames adds what each backup is of, for lists that mix sites and
// databases.
export function BackupList({ backups, online, onChange, withNames = false }) {
  const destinations = useDestinations()
  const [open, setOpen] = useState(null)
  const [error, setError] = useState('')

  const remove = async (b) => {
    if (!confirm(`Delete the backup from ${new Date(b.created_at).toLocaleString()}? Its files are removed from the ${b.storage === 's3' ? 'storage' : 'server'}.`)) return
    setError('')
    try {
      await api.deleteBackup(b.id)
      onChange()
    } catch (err) {
      setError(err.message)
    }
  }

  if (!backups) {
    return (
      <div className="px-5 py-6">
        <Spinner />
      </div>
    )
  }
  if (backups.length === 0) return <p className="px-5 py-6 text-sm text-slate-500">No backups yet.</p>
  return (
    <>
      <ErrorNote>{error}</ErrorNote>
      <ul className="divide-y divide-slate-100">
        {backups.map((b) => (
          <li key={b.id} className="px-5 py-3">
            <div className="flex flex-wrap items-center gap-x-4 gap-y-1">
              <button
                className="flex items-center gap-3 text-left text-sm hover:underline"
                onClick={() => setOpen(open === b.id ? null : b.id)}
                aria-expanded={open === b.id}
              >
                <BackupStatus status={b.status} />
                <span title={new Date(b.created_at).toLocaleString()}>{timeAgo(b.created_at)}</span>
              </button>
              {withNames && (
                <span className="text-sm">
                  <span className="font-mono">{b.label}</span>
                  {(b.kind === 'site' ? b.site_id : b.database_id) === null && (
                    <span className="ml-1.5 text-xs text-slate-500">({b.kind} deleted)</span>
                  )}
                </span>
              )}
              {b.status === 'ready' && <span className="text-sm text-slate-500">{formatBytes(b.size)}</span>}
              {b.scheduled && <span className="text-xs text-slate-500">scheduled</span>}
              {b.storage === 's3' && (
                <span className="rounded bg-slate-100 px-1.5 py-0.5 text-xs text-slate-600">{destinationName(destinations, b.destination_id)}</span>
              )}
              <span className="text-sm text-slate-500">
                {b.kind === 'site'
                  ? b.databases.length
                    ? `Files and ${b.databases.join(', ')}`
                    : 'Files only'
                  : `Database ${b.databases[0]}`}
              </span>
              {restoring(b) && (
                <span className="flex items-center gap-1.5 text-xs text-indigo-700">
                  <Spinner /> Restoring…
                </span>
              )}
              {!restoring(b) && b.restored_at && (
                <span className="text-xs text-slate-500" title={new Date(b.restored_at).toLocaleString()}>
                  Restored {timeAgo(b.restored_at)}
                </span>
              )}
              <Button
                variant="danger"
                className="ml-auto px-2.5 py-1 text-xs"
                disabled={(!online && b.storage !== 's3') || b.status === 'running' || b.status === 'deleting' || restoring(b)}
                onClick={() => remove(b)}
              >
                Delete
              </Button>
            </div>
            {b.error && <p className="mt-1 text-xs text-red-600">{b.error}</p>}
            {b.restore_status === 'failed' && <p className="mt-1 text-xs text-red-600">The latest restore failed: {b.restore_error}</p>}
            {open === b.id && (
              <div className="mt-3 space-y-3">
                <p className="text-xs text-slate-500">
                  {b.storage === 's3' ? (
                    <>
                      In the storage {destinationName(destinations, b.destination_id)} under <code className="font-mono">{b.location}</code>
                    </>
                  ) : (
                    <>
                      On the server in <code className="font-mono">/var/backups/keel/{b.location}</code>
                    </>
                  )}
                </p>
                {b.status === 'ready' && !restoring(b) && b.server_id !== null && <RestoreForm backup={b} online={online} onDone={onChange} />}
                {b.server_id === null && (
                  <p className="text-xs text-slate-500">
                    The server this backup came from was removed. A backup is restored onto its own server, so this one can only be deleted
                    here, or downloaded from the bucket by hand.
                  </p>
                )}
                {b.restore_job_id && (
                  <div className="space-y-1">
                    <h3 className="text-xs font-medium text-slate-500">Latest restore</h3>
                    <JobLog jobId={b.restore_job_id} />
                  </div>
                )}
                {b.job_id && (
                  <div className="space-y-1">
                    <h3 className="text-xs font-medium text-slate-500">Backup</h3>
                    <JobLog jobId={b.job_id} />
                  </div>
                )}
              </div>
            )}
          </li>
        ))}
      </ul>
    </>
  )
}

const restoring = (b) => b.restore_status === 'queued' || b.restore_status === 'running'

// RestoreForm puts a backup back: the site's files and the chosen databases
// are replaced, after the name is typed as confirmation.
function RestoreForm({ backup, online, onDone }) {
  const isSite = backup.kind === 'site'
  const siteGone = isSite && backup.site_id === null
  const [files, setFiles] = useState(isSite && !siteGone)
  const [keepEnv, setKeepEnv] = useState(false)
  const [databases, setDatabases] = useState(backup.databases)
  const [confirm, setConfirm] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')

  const toggle = (name) => setDatabases(databases.includes(name) ? databases.filter((d) => d !== name) : [...databases, name])
  const nothing = !files && databases.length === 0

  const submit = async (e) => {
    e.preventDefault()
    setError('')
    setBusy(true)
    try {
      await api.restoreBackup(backup.id, { confirm, files, keep_env: files && keepEnv, databases })
      setConfirm('')
      onDone()
    } catch (err) {
      setError(err.message)
    } finally {
      setBusy(false)
    }
  }

  return (
    <form onSubmit={submit} className="space-y-3 rounded-md border border-red-200 p-4">
      <div>
        <h3 className="text-sm font-medium text-red-700">Restore this backup</h3>
        <p className="mt-1 text-xs text-slate-600">
          What you tick is replaced by its state in this backup: files added since are removed, and each database is emptied and loaded from the
          backup. The backup's files are checked first, so a damaged backup changes nothing, and a copy of each database is kept until it has
          loaded, so a failed load puts it back. The server needs room for a second copy of the site and of each database while it runs.
        </p>
      </div>
      {isSite && (
        <div className="space-y-1">
          <label className="flex items-center gap-2 text-sm">
            <input type="checkbox" checked={files} onChange={(e) => setFiles(e.target.checked)} />
            The site's files
            {siteGone && <span className="text-xs text-slate-500">(the site was deleted: create {backup.label} again on this server first)</span>}
          </label>
          {files && (
            <label className="ml-6 flex items-center gap-2 text-sm">
              <input type="checkbox" checked={keepEnv} onChange={(e) => setKeepEnv(e.target.checked)} />
              Keep the current <code className="font-mono">.env</code> instead of the backup's
            </label>
          )}
        </div>
      )}
      {backup.databases.map((name) => (
        <label key={name} className="flex items-center gap-2 text-sm">
          <input type="checkbox" checked={databases.includes(name)} onChange={() => toggle(name)} />
          The database <span className="font-mono">{name}</span>
        </label>
      ))}
      <div className="max-w-sm">
        <Field label={`Type ${backup.label} to confirm`} value={confirm} onChange={(e) => setConfirm(e.target.value)} />
      </div>
      <ErrorNote>{error}</ErrorNote>
      <Button type="submit" variant="danger" className="px-2.5 py-1 text-xs" disabled={busy || !online || nothing || confirm !== backup.label}>
        {busy && <Spinner />}
        Restore
      </Button>
    </form>
  )
}

const weekdays = ['Sunday', 'Monday', 'Tuesday', 'Wednesday', 'Thursday', 'Friday', 'Saturday']
const pad = (n) => String(n).padStart(2, '0')

// localTime shows a UTC weekday and hour in the browser's time.
function localTime(frequency, weekday, hour) {
  const d = new Date()
  d.setUTCHours(hour, 0, 0, 0)
  if (frequency === 'weekly') d.setUTCDate(d.getUTCDate() + ((weekday - d.getUTCDay() + 7) % 7))
  const time = d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })
  return frequency === 'weekly' ? `${d.toLocaleDateString([], { weekday: 'long' })} ${time}` : time
}

// BackupSchedule makes backups of a site or database on its own, daily or
// weekly, and keeps the newest few of them.
function BackupSchedule({ kind, id, destinations, online }) {
  const { data, refresh } = usePolling(() => api.backupSchedule(kind, id), 15000, `${kind}/${id}`)
  const [form, setForm] = useState(null)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const current = data?.frequency ? data : null
  const edit = () =>
    setForm(
      current
        ? { frequency: current.frequency, weekday: current.weekday, hour: current.hour, destination_id: current.destination_id ?? '', keep: current.keep }
        : { frequency: 'daily', weekday: 0, hour: 2, destination_id: '', keep: 7 },
    )
  const set = (k) => (e) => setForm({ ...form, [k]: e.target.value })

  const save = async (frequency) => {
    setError('')
    setBusy(true)
    try {
      await api.setBackupSchedule(kind, id, {
        frequency,
        weekday: Number(form?.weekday ?? 0),
        hour: Number(form?.hour ?? 0),
        destination_id: form?.destination_id ? Number(form.destination_id) : null,
        keep: Number(form?.keep ?? 1),
      })
      setForm(null)
      refresh()
    } catch (err) {
      setError(err.message)
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="space-y-2 border-b border-slate-100 px-5 py-3 text-sm">
      {!form && (
        <div className="flex flex-wrap items-center gap-x-4 gap-y-1">
          {current ? (
            <span>
              Backed up {current.frequency === 'weekly' ? `every ${localTime('weekly', current.weekday, current.hour)}` : `daily at ${localTime('daily', 0, current.hour)}`}{' '}
              to {current.destination_id ? destinationName(destinations, current.destination_id) : 'this server'}, keeping {current.keep}.{' '}
              {data.next_run && <span className="text-slate-500">Next: {new Date(data.next_run).toLocaleString()}.</span>}
            </span>
          ) : (
            <span className="text-slate-500">No schedule: backups are only made when you click Back up now.</span>
          )}
          <Button variant="secondary" className="ml-auto px-2.5 py-1 text-xs" onClick={edit}>
            {current ? 'Change schedule' : 'Schedule backups'}
          </Button>
          {current?.last_run_at && (
            <span className="w-full text-xs text-slate-500">
              Last run {timeAgo(current.last_run_at)}: {current.last_result}
            </span>
          )}
        </div>
      )}
      {form && (
        <div className="space-y-3">
          <div className="flex flex-wrap items-end gap-3 text-xs">
            <label className="space-y-1">
              <span className="block text-slate-600">How often</span>
              <select className="rounded-md border border-slate-300 bg-white px-2 py-1" value={form.frequency} onChange={set('frequency')}>
                <option value="daily">Daily</option>
                <option value="weekly">Weekly</option>
              </select>
            </label>
            {form.frequency === 'weekly' && (
              <label className="space-y-1">
                <span className="block text-slate-600">Day (UTC)</span>
                <select className="rounded-md border border-slate-300 bg-white px-2 py-1" value={form.weekday} onChange={set('weekday')}>
                  {weekdays.map((d, i) => (
                    <option key={d} value={i}>
                      {d}
                    </option>
                  ))}
                </select>
              </label>
            )}
            <label className="space-y-1">
              <span className="block text-slate-600">Hour (UTC)</span>
              <select className="rounded-md border border-slate-300 bg-white px-2 py-1" value={form.hour} onChange={set('hour')}>
                {Array.from({ length: 24 }, (_, h) => (
                  <option key={h} value={h}>
                    {pad(h)}:00
                  </option>
                ))}
              </select>
            </label>
            {destinations?.length > 0 && (
              <label className="space-y-1">
                <span className="block text-slate-600">Keep it on</span>
                <select className="rounded-md border border-slate-300 bg-white px-2 py-1" value={form.destination_id} onChange={set('destination_id')}>
                  <option value="">this server</option>
                  {destinations.map((d) => (
                    <option key={d.id} value={d.id}>
                      {storageLabel(d)}
                    </option>
                  ))}
                </select>
              </label>
            )}
            <label className="space-y-1">
              <span className="block text-slate-600">Backups to keep</span>
              <input type="number" min="1" max="365" className="w-20 rounded-md border border-slate-300 px-2 py-1" value={form.keep} onChange={set('keep')} />
            </label>
          </div>
          <p className="text-xs text-slate-500">
            That is {localTime(form.frequency, Number(form.weekday), Number(form.hour))} your time. After each scheduled backup, older scheduled ones
            beyond the number to keep are deleted; backups made with Back up now are never deleted. A server that is offline at the time is skipped
            until the next one.
          </p>
          <ErrorNote>{error}</ErrorNote>
          <div className="flex gap-2">
            <Button className="px-2.5 py-1 text-xs" disabled={busy || !online} onClick={() => save(form.frequency)}>
              {busy && <Spinner />}
              Save schedule
            </Button>
            {current && (
              <Button variant="danger" className="px-2.5 py-1 text-xs" disabled={busy} onClick={() => save('off')}>
                Turn off
              </Button>
            )}
            <Button variant="secondary" className="px-2.5 py-1 text-xs" onClick={() => setForm(null)}>
              Cancel
            </Button>
          </div>
        </div>
      )}
    </div>
  )
}

// SiteBackupsTab is the Backups tab of a site: what goes into its backups,
// a button to make one now, and the list.
export function SiteBackupsTab({ site, online }) {
  const { data, error, refresh } = usePolling(() => api.siteBackups(site.id), 3000, site.id)
  const destinations = useDestinations()
  const [target, setTarget] = useState('')
  const [picked, setPicked] = useState(null) // database IDs while editing
  const [saving, setSaving] = useState(false)
  const [busy, setBusy] = useState(false)
  const [actionError, setActionError] = useState('')

  const chosen = data?.databases.map((d) => d.id) ?? []
  useEffect(() => setPicked(null), [site.id])
  const current = picked ?? chosen
  const changed = picked !== null && (picked.length !== chosen.length || picked.some((id) => !chosen.includes(id)))
  const pending = data?.backups.some((b) => b.status === 'running')

  const save = async () => {
    setActionError('')
    setSaving(true)
    try {
      await api.setSiteBackupDatabases(site.id, picked)
      await refresh()
      setPicked(null)
    } catch (err) {
      setActionError(err.message)
    } finally {
      setSaving(false)
    }
  }

  const backUp = async () => {
    setActionError('')
    setBusy(true)
    try {
      await api.createSiteBackup(site.id, target ? Number(target) : null)
      await refresh()
    } catch (err) {
      setActionError(err.message)
    } finally {
      setBusy(false)
    }
  }

  const toggle = (id) => setPicked(current.includes(id) ? current.filter((x) => x !== id) : [...current, id])

  return (
    <div className="space-y-6">
      <Card className="space-y-4 p-5">
        <div>
          <h2 className="font-medium">What a backup holds</h2>
          <p className="mt-1 text-sm text-slate-500">
            The site folder <code className="font-mono">{site.dir}</code>, <code className="font-mono">.env</code> included, and the
            databases ticked here. Backups are kept on the server in <code className="font-mono">/var/backups/keel</code>, readable
            only by root, or in backup storage set up on the Settings page.
          </p>
        </div>
        {error && <ErrorNote>{error.message}</ErrorNote>}
        {data &&
          (data.available.length === 0 ? (
            <p className="text-sm text-slate-500">There are no databases on this server, so backups hold the site folder only.</p>
          ) : (
            <fieldset>
              <legend className="mb-2 text-sm font-medium text-slate-700">Databases</legend>
              <div className="flex flex-wrap gap-x-5 gap-y-2">
                {data.available.map((d) => (
                  <label key={d.id} className="flex items-center gap-2 text-sm">
                    <input type="checkbox" checked={current.includes(d.id)} onChange={() => toggle(d.id)} />
                    <span className="font-mono">{d.name}</span>
                  </label>
                ))}
              </div>
            </fieldset>
          ))}
        {changed && (
          <div className="flex gap-2">
            <Button className="px-2.5 py-1 text-xs" onClick={save} disabled={saving}>
              {saving && <Spinner />}
              Save
            </Button>
            <Button variant="secondary" className="px-2.5 py-1 text-xs" onClick={() => setPicked(null)}>
              Cancel
            </Button>
          </div>
        )}
      </Card>

      <Card>
        <div className="flex items-center border-b border-slate-100 px-5 py-3">
          <h2 className="font-medium">Backups</h2>
          <div className="ml-auto flex items-center gap-3">
            <BackupTarget destinations={destinations} value={target} onChange={setTarget} />
            <Button className="px-2.5 py-1 text-xs" onClick={backUp} disabled={busy || pending || changed || !online || site.status !== 'active'}>
              {(busy || pending) && <Spinner />}
              {pending ? 'Backing up…' : 'Back up now'}
            </Button>
          </div>
        </div>
        {actionError && (
          <div className="px-5 pt-3">
            <ErrorNote>{actionError}</ErrorNote>
          </div>
        )}
        <BackupSchedule kind="sites" id={site.id} destinations={destinations} online={online} />
        <BackupList backups={data?.backups} online={online} onChange={refresh} />
      </Card>
    </div>
  )
}

// DatabaseBackups lists one database's own backups, with a button to make one.
export function DatabaseBackups({ database, online }) {
  const { data, error, refresh } = usePolling(() => api.databaseBackups(database.id), 3000, database.id)
  const destinations = useDestinations()
  const [target, setTarget] = useState('')
  const [busy, setBusy] = useState(false)
  const [actionError, setActionError] = useState('')
  const pending = data?.backups.some((b) => b.status === 'running')

  const backUp = async () => {
    setActionError('')
    setBusy(true)
    try {
      await api.createDatabaseBackup(database.id, target ? Number(target) : null)
      await refresh()
    } catch (err) {
      setActionError(err.message)
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="mt-3 w-full rounded-md border border-slate-200">
      <div className="flex items-center border-b border-slate-100 px-5 py-2">
        <h3 className="text-sm font-medium">Backups of {database.name}</h3>
        <div className="ml-auto flex items-center gap-3">
          <BackupTarget destinations={destinations} value={target} onChange={setTarget} />
          <Button className="px-2.5 py-1 text-xs" onClick={backUp} disabled={busy || pending || !online || database.status !== 'active'}>
            {(busy || pending) && <Spinner />}
            {pending ? 'Backing up…' : 'Back up now'}
          </Button>
        </div>
      </div>
      {(error || actionError) && (
        <div className="px-5 pt-3">
          <ErrorNote>{actionError || error.message}</ErrorNote>
        </div>
      )}
      <BackupSchedule kind="databases" id={database.id} destinations={destinations} online={online} />
      <BackupList backups={data?.backups} online={online} onChange={refresh} />
    </div>
  )
}

// ServerBackupsCard lists every backup on a server, including those of sites
// and databases that have since been deleted.
export function ServerBackupsCard({ serverId, online }) {
  const { data, error, refresh } = usePolling(() => api.serverBackups(serverId), 5000, serverId)
  return (
    <Card>
      <div className="border-b border-slate-100 px-5 py-3">
        <h2 className="font-medium">Backups on this server</h2>
        <p className="mt-1 text-sm text-slate-500">
          Every site and database backup in <code className="font-mono">/var/backups/keel</code>, including those of sites and databases that have
          been deleted since. Make new ones from a site's Backups tab or the Databases tab.
        </p>
      </div>
      {error && (
        <div className="px-5 pt-3">
          <ErrorNote>{error.message}</ErrorNote>
        </div>
      )}
      <BackupList backups={data?.backups} online={online} onChange={refresh} withNames />
    </Card>
  )
}
