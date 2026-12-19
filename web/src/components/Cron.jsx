// Cron jobs Keel writes to /etc/cron.d on a server, as a site's user or root.
import { useState } from 'react'
import { api } from '../api.js'
import { usePolling } from '../usePolling.js'
import { Button, Card, ErrorNote, Field, Spinner } from './ui.jsx'
import { JobLog } from './Jobs.jsx'

const presets = [
  ['Every minute', '* * * * *'],
  ['Every 5 minutes', '*/5 * * * *'],
  ['Every hour', '0 * * * *'],
  ['Every day at 03:00', '0 3 * * *'],
  ['Every Sunday at 03:00', '0 3 * * 0'],
  ['First of the month at 03:00', '0 3 1 * *'],
]

const days = ['Sunday', 'Monday', 'Tuesday', 'Wednesday', 'Thursday', 'Friday', 'Saturday', 'Sunday']
const macros = {
  '@hourly': 'every hour',
  '@daily': 'every day at midnight',
  '@weekly': 'every Sunday at midnight',
  '@monthly': 'on the first of the month at midnight',
  '@yearly': 'on 1 January at midnight',
  '@annually': 'on 1 January at midnight',
  '@reboot': 'when the server starts',
}
const num = /^\d+$/
const pad = (n) => String(n).padStart(2, '0')

// describe puts the common schedules into words; others show as written.
export function describe(schedule) {
  if (macros[schedule]) return macros[schedule]
  const f = schedule.split(' ')
  if (f.length !== 5) return ''
  const [min, hour, dom, mon, dow] = f
  if (f.every((x) => x === '*')) return 'every minute'
  const step = /^\*\/(\d+)$/.exec(min)
  if (step && [hour, dom, mon, dow].every((x) => x === '*')) return `every ${step[1]} minutes`
  if (!num.test(min) || mon !== '*') return ''
  if (hour === '*' && dom === '*' && dow === '*') return `every hour at :${pad(min)}`
  if (!num.test(hour)) return ''
  const at = `at ${pad(hour)}:${pad(min)}`
  if (dom === '*' && dow === '*') return `every day ${at}`
  if (dom === '*' && num.test(dow) && Number(dow) <= 7) return `every ${days[dow]} ${at}`
  if (dow === '*' && num.test(dom)) return `on day ${dom} of the month ${at}`
  return ''
}

export function CronCard({ serverId, online }) {
  const { data, error, refresh } = usePolling(() => api.cronJobs(serverId), 5000, serverId)
  const { data: sites } = usePolling(() => api.sites(serverId), 15000, serverId)
  const [adding, setAdding] = useState(false)
  const [running, setRunning] = useState(null) // id of the queued "run now" job

  if (!data) return error ? <ErrorNote>{error.message}</ErrorNote> : <Spinner />
  const rootTools = data.root_tools

  return (
    <div className="space-y-4">
      <p className="text-sm text-slate-500">
        Keel writes these to <code className="font-mono">/etc/cron.d</code>, one file per user, and leaves users' own crontabs alone.
        Times are in the server's time zone. Output is discarded unless the command sends it somewhere, such as{' '}
        <code className="font-mono">&gt;&gt; cron.log 2&gt;&amp;1</code>. A job starts in its site's folder (root's start in{' '}
        <code className="font-mono">/root</code>).
      </p>
      {error && <ErrorNote>{error.message}</ErrorNote>}
      <Card>
        <div className="flex items-center border-b border-slate-200 px-5 py-3">
          <h2 className="font-medium">Cron jobs</h2>
          {!adding && (
            <Button className="ml-auto" onClick={() => setAdding(true)} disabled={!online}>
              Add cron job
            </Button>
          )}
        </div>
        {adding && (
          <div className="border-b border-slate-200 p-5">
            <CronForm
              sites={sites ?? []}
              rootTools={rootTools}
              onCancel={() => setAdding(false)}
              onSave={async (job) => {
                await api.createCronJob(serverId, job)
                setAdding(false)
                refresh()
              }}
            />
          </div>
        )}
        {data.jobs.length === 0 && !adding && <p className="px-5 py-6 text-sm text-slate-500">No cron jobs yet.</p>}
        <ul className="divide-y divide-slate-100">
          {data.jobs.map((job) => (
            <CronRow
              key={job.id}
              job={job}
              sites={sites ?? []}
              rootTools={rootTools}
              online={online}
              onChange={refresh}
              onRun={setRunning}
            />
          ))}
        </ul>
      </Card>
      {running && (
        <Card className="space-y-2 p-5">
          <div className="flex items-center">
            <h2 className="font-medium">Run now</h2>
            <button className="ml-auto text-sm text-slate-500 hover:text-slate-900" onClick={() => setRunning(null)}>
              Close
            </button>
          </div>
          <JobLog jobId={running} />
        </Card>
      )}
    </div>
  )
}

function CronRow({ job, sites, rootTools, online, onChange, onRun }) {
  const [editing, setEditing] = useState(false)
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const paused = job.site_id === null && !rootTools

  const act = async (fn) => {
    setError('')
    setBusy(true)
    try {
      await fn()
      onChange()
    } catch (err) {
      setError(err.message)
    } finally {
      setBusy(false)
    }
  }
  const body = (changes) => ({ schedule: job.schedule, command: job.command, description: job.description, enabled: job.enabled, ...changes })

  if (editing) {
    return (
      <li className="p-5">
        <CronForm
          job={job}
          sites={sites}
          rootTools={rootTools}
          onCancel={() => setEditing(false)}
          onSave={async (changes) => {
            await api.updateCronJob(job.id, body(changes))
            setEditing(false)
            onChange()
          }}
        />
      </li>
    )
  }
  const when = describe(job.schedule)
  return (
    <li className="space-y-2 px-5 py-3">
      <div className="flex flex-wrap items-start gap-x-4 gap-y-2">
        <div className="min-w-0 flex-1">
          <div className="flex flex-wrap items-center gap-2 text-sm">
            <span className={`rounded px-1.5 py-0.5 text-xs font-medium ${job.site_id ? 'bg-slate-100 text-slate-700' : 'bg-amber-50 text-amber-800'}`}>
              {job.site_id ? job.domain : 'root'}
            </span>
            <code className="font-mono text-slate-700">{job.schedule}</code>
            {when && <span className="text-slate-500">{when}</span>}
            {!job.enabled && <span className="text-xs text-slate-500">disabled</span>}
            {paused && job.enabled && <span className="text-xs text-amber-700">paused: root tools are off</span>}
          </div>
          <code className="mt-1 block font-mono text-sm break-all">{job.command}</code>
          {job.description && <p className="mt-0.5 text-sm text-slate-500">{job.description}</p>}
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <label className="flex items-center gap-1.5 text-sm text-slate-600">
            <input
              type="checkbox"
              checked={job.enabled}
              disabled={busy || !online}
              onChange={(e) => act(() => api.updateCronJob(job.id, body({ enabled: e.target.checked })))}
            />
            Enabled
          </label>
          <Button
            variant="secondary"
            disabled={busy || !online || paused}
            title={paused ? 'Turn on root tools to run root jobs' : undefined}
            onClick={() => act(async () => onRun((await api.runCronJob(job.id)).id))}
          >
            Run now
          </Button>
          <Button variant="secondary" disabled={busy} onClick={() => setEditing(true)}>
            Edit
          </Button>
          <Button
            variant="danger"
            disabled={busy}
            onClick={() => confirm(`Delete the cron job "${job.command}"?`) && act(() => api.deleteCronJob(job.id))}
          >
            Delete
          </Button>
        </div>
      </div>
      <ErrorNote>{error}</ErrorNote>
    </li>
  )
}

function CronForm({ job, sites, rootTools, onSave, onCancel }) {
  const activeSites = sites.filter((s) => s.status !== 'deleting')
  const [siteId, setSiteId] = useState(job ? job.site_id ?? 'root' : activeSites[0]?.id ?? (rootTools ? 'root' : ''))
  const [schedule, setSchedule] = useState(job?.schedule ?? '* * * * *')
  const [command, setCommand] = useState(job?.command ?? '')
  const [description, setDescription] = useState(job?.description ?? '')
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)

  const submit = async (e) => {
    e.preventDefault()
    setError('')
    setBusy(true)
    try {
      const fields = { schedule: schedule.trim(), command, description }
      await onSave(job ? fields : { ...fields, site_id: siteId === 'root' ? null : Number(siteId), enabled: true })
    } catch (err) {
      setError(err.message)
      setBusy(false)
    }
  }
  const preset = presets.find(([, s]) => s === schedule.trim())
  const when = describe(schedule.trim())

  return (
    <form onSubmit={submit} className="space-y-3">
      {!job && (
        <label className="block">
          <span className="mb-1 block text-sm font-medium text-slate-700">Run as</span>
          <select
            className="block w-full rounded-md border border-slate-300 px-3 py-2 text-sm shadow-sm"
            value={siteId}
            onChange={(e) => setSiteId(e.target.value)}
            required
          >
            {activeSites.length === 0 && !rootTools && <option value="">No sites on this server</option>}
            {activeSites.map((s) => (
              <option key={s.id} value={s.id}>
                {s.domain} ({s.system_user})
              </option>
            ))}
            <option value="root" disabled={!rootTools}>
              root{rootTools ? '' : ' (turn on root tools in Overview)'}
            </option>
          </select>
        </label>
      )}
      <div className="grid gap-3 sm:grid-cols-2">
        <label className="block">
          <span className="mb-1 block text-sm font-medium text-slate-700">Schedule</span>
          <select
            className="block w-full rounded-md border border-slate-300 px-3 py-2 text-sm shadow-sm"
            value={preset ? preset[1] : 'custom'}
            onChange={(e) => e.target.value !== 'custom' && setSchedule(e.target.value)}
          >
            {presets.map(([label, s]) => (
              <option key={s} value={s}>
                {label}
              </option>
            ))}
            <option value="custom">Custom</option>
          </select>
        </label>
        <div>
          <Field label="Cron expression" value={schedule} onChange={(e) => setSchedule(e.target.value)} required />
          <p className="mt-1 text-xs text-slate-500">
            {when ? `Runs ${when}.` : 'minute hour day-of-month month day-of-week, or @daily, @reboot, …'}
          </p>
        </div>
      </div>
      <Field
        label="Command"
        value={command}
        onChange={(e) => setCommand(e.target.value)}
        placeholder="php artisan schedule:run"
        required
      />
      <Field label="Description (optional)" value={description} onChange={(e) => setDescription(e.target.value)} maxLength={200} />
      <ErrorNote>{error}</ErrorNote>
      <div className="flex gap-2">
        <Button type="submit" disabled={busy || !siteId}>
          {busy ? 'Saving…' : job ? 'Save' : 'Add'}
        </Button>
        <Button type="button" variant="secondary" onClick={onCancel}>
          Cancel
        </Button>
      </div>
    </form>
  )
}
