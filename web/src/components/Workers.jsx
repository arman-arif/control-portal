import { useState } from 'react'
import { Link } from 'react-router-dom'
import { api } from '../api.js'
import { can, useAuth } from '../App.jsx'
import { usePolling } from '../usePolling.js'
import { Button, Card, ErrorNote, Field, Spinner } from './ui.jsx'

// Common workers; "Custom" starts empty.
const presets = [
  { label: 'Laravel queue', name: 'Queue', command: 'php artisan queue:work --sleep=3 --tries=3 --max-time=3600', stop_wait: 60 },
  { label: 'Laravel Horizon', name: 'Horizon', command: 'php artisan horizon', stop_wait: 60 },
  { label: 'Laravel scheduler', name: 'Scheduler', command: 'php artisan schedule:work', stop_wait: 10 },
  { label: 'Custom', name: '', command: '', stop_wait: 10 },
]

// Start commands for an app's web process, by site type. The process gets
// the site's port as PORT and must listen on 127.0.0.1.
const appPresets = {
  node: [
    { label: 'Next.js', command: 'npx next start -H 127.0.0.1 -p $PORT' },
    { label: 'Nest.js', command: 'node dist/main.js' },
    { label: 'Nuxt', command: 'node .output/server/index.mjs' },
    { label: 'npm start', command: 'npm start' },
  ],
  python: [
    { label: 'Django', command: 'gunicorn --bind 127.0.0.1:$PORT --workers 2 myproject.wsgi' },
    { label: 'Flask', command: 'gunicorn --bind 127.0.0.1:$PORT --workers 2 app:app' },
    { label: 'FastAPI', command: 'uvicorn main:app --host 127.0.0.1 --port $PORT' },
  ],
}
const isAppSite = (site) => site.type === 'node' || site.type === 'python'

const blank = { name: '', command: '', directory: '', processes: 1, stop_wait: 10 }

const stateClass = (state) =>
  state === 'RUNNING'
    ? 'bg-emerald-100 text-emerald-800'
    : state === 'STARTING' || state === 'STOPPING'
      ? 'bg-amber-100 text-amber-800'
      : state === 'FATAL' || state === 'BACKOFF' || state === 'EXITED'
        ? 'bg-red-100 text-red-700'
        : 'bg-slate-100 text-slate-600'

// With app set, the form is for the site's web process: one process, no name.
function WorkerForm({ initial, isNew, app, site, onSave, onCancel }) {
  const [form, setForm] = useState(initial)
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const set = (key) => (e) => setForm({ ...form, [key]: e.target.value })
  return (
    <form
      className="space-y-3 rounded-md bg-slate-50 p-4"
      onSubmit={async (e) => {
        e.preventDefault()
        setError('')
        setBusy(true)
        try {
          await onSave({ ...form, processes: Number(form.processes), stop_wait: Number(form.stop_wait) })
        } catch (err) {
          setError(err.message)
        } finally {
          setBusy(false)
        }
      }}
    >
      {app && (appPresets[site.type] ?? []).length > 0 && (
        <div className="flex flex-wrap gap-2">
          {appPresets[site.type].map((p) => (
            <Button key={p.label} type="button" variant="secondary" onClick={() => setForm({ ...form, command: p.command })}>
              {p.label}
            </Button>
          ))}
        </div>
      )}
      {isNew && !app && site.type === 'php' && (
        <div className="flex flex-wrap gap-2">
          {presets.map((p) => (
            <Button
              key={p.label}
              type="button"
              variant="secondary"
              onClick={() => setForm({ ...form, name: p.name, command: p.command, stop_wait: p.stop_wait })}
            >
              {p.label}
            </Button>
          ))}
        </div>
      )}
      <div className="grid gap-3 sm:grid-cols-2">
        {!app && <Field label="Name" required maxLength={60} value={form.name} onChange={set('name')} />}
        <Field
          label="Folder inside the site (optional)"
          placeholder="current"
          value={form.directory}
          onChange={set('directory')}
        />
      </div>
      <Field
        label={app ? 'Start command' : 'Command'}
        required
        placeholder={app ? (site.type === 'python' ? 'gunicorn --bind 127.0.0.1:$PORT app:app' : 'npm start') : 'php artisan queue:work'}
        value={form.command}
        onChange={set('command')}
      />
      <div className="grid gap-3 sm:grid-cols-2">
        {!app && <Field label="Processes" type="number" min={1} max={16} required value={form.processes} onChange={set('processes')} />}
        <Field
          label="Seconds to finish work when stopping"
          type="number"
          min={1}
          max={3600}
          required
          value={form.stop_wait}
          onChange={set('stop_wait')}
        />
      </div>
      <p className="text-sm text-slate-500">
        {app ? (
          <>
            The command runs as the site's user in the site's folder and is started again whenever it exits. It must listen on 127.0.0.1
            at the port in <code className="font-mono">$PORT</code> ({site.port}). Saving restarts it, and so does every deploy.
            {site.type === 'python' &&
              " It runs in the site's own Python environment, so gunicorn or uvicorn must be in requirements.txt; change the module name to yours."}
          </>
        ) : (
          "The command runs as the site's user, as typed in a shell, and is started again whenever it exits. Saving restarts it."
        )}
      </p>
      <ErrorNote>{error}</ErrorNote>
      <div className="flex gap-2">
        <Button type="submit" disabled={busy}>
          {busy && <Spinner />}
          {isNew ? (app ? 'Save and start' : 'Add and start') : 'Save'}
        </Button>
        <Button type="button" variant="secondary" onClick={onCancel}>
          Cancel
        </Button>
      </div>
    </form>
  )
}

function WorkerLog({ worker, onClose }) {
  const [process, setProcess] = useState(0)
  const { data: log, error, refresh } = usePolling(() => api.workerLog(worker.id, process), 5000, `${worker.id}-${process}`)
  return (
    <div className="space-y-2">
      <div className="flex flex-wrap items-center gap-2 text-sm">
        <span className="font-medium">Output of {worker.name}</span>
        {worker.processes > 1 && (
          <select
            className="rounded-md border border-slate-300 px-2 py-1 text-sm"
            aria-label="Process"
            value={process}
            onChange={(e) => setProcess(Number(e.target.value))}
          >
            {Array.from({ length: worker.processes }, (_, i) => (
              <option key={i} value={i}>
                process {i + 1}
              </option>
            ))}
          </select>
        )}
        <span className="ml-auto flex gap-2">
          <Button variant="secondary" onClick={refresh}>
            Reload
          </Button>
          <Button variant="secondary" onClick={onClose}>
            Close
          </Button>
        </span>
      </div>
      <ErrorNote>{error?.message}</ErrorNote>
      {log && (
        <pre className="max-h-96 overflow-auto rounded-md bg-slate-900 p-3 text-xs leading-5 text-slate-100">
          {log.truncated && '… earlier output is not shown …\n'}
          {log.text || 'No output yet.'}
        </pre>
      )}
    </div>
  )
}

export function WorkersTab({ site, online }) {
  const { user } = useAuth()
  const canEdit = can(user, 'developer')
  const { data, error: loadError, refresh } = usePolling(() => api.workers(site.id), 5000, site.id)
  const [editing, setEditing] = useState(null) // 'new' or a worker id
  const [logOf, setLogOf] = useState(null)
  const [error, setError] = useState('')

  const act = async (fn) => {
    setError('')
    try {
      await fn()
      await refresh()
    } catch (err) {
      setError(err.message)
    }
  }
  const body = (w, changes) => ({
    name: w.name,
    command: w.command,
    directory: w.directory,
    processes: w.processes,
    stop_wait: w.stop_wait,
    enabled: w.enabled,
    ...changes,
  })

  if (!data) {
    return <Card className="p-6">{loadError ? <ErrorNote>{loadError.message}</ErrorNote> : <Spinner />}</Card>
  }
  const logWorker = data.workers.find((w) => w.id === logOf)
  const appSite = isAppSite(site)
  const appProcess = data.workers.find((w) => w.kind === 'app')
  // The app's own process comes first.
  const workers = [...data.workers].sort((a, b) => (b.kind === 'app') - (a.kind === 'app'))
  return (
    <Card className="space-y-4 p-5">
      <div className="flex flex-wrap items-center gap-3">
        <div className="min-w-0 flex-1">
          <h2 className="font-medium">{appSite ? 'App and workers' : 'Workers'}</h2>
          <p className="mt-1 text-sm text-slate-500">
            {appSite
              ? `The app's own process, and other long-running commands such as queue workers, kept running by Supervisor as ${site.system_user}.`
              : `Long-running commands, such as queue workers, kept running by Supervisor as ${site.system_user}.`}
          </p>
        </div>
        {canEdit && data.supervisor && editing === null && appSite && !appProcess && (
          <Button disabled={!online} onClick={() => setEditing('app')}>
            Set start command
          </Button>
        )}
        {canEdit && data.supervisor && editing === null && (
          <Button variant={appSite && !appProcess ? 'secondary' : undefined} disabled={!online} onClick={() => setEditing('new')}>
            Add worker
          </Button>
        )}
      </div>
      {!data.supervisor && (
        <p className="rounded-md bg-amber-50 p-3 text-sm text-amber-800">
          Supervisor is not installed on this server. Install it from the server's{' '}
          <Link to={`/servers/${site.server_id}?tab=stack`} className="font-medium underline">
            Stack tab
          </Link>
          .
        </p>
      )}
      {data.status_error && data.workers.length > 0 && (
        <p className="text-sm text-amber-700">Status unknown: {data.status_error}.</p>
      )}
      <ErrorNote>{error}</ErrorNote>
      {editing === 'new' && (
        <WorkerForm
          isNew
          site={site}
          initial={blank}
          onCancel={() => setEditing(null)}
          onSave={async (form) => {
            await api.createWorker(site.id, form)
            setEditing(null)
            refresh()
          }}
        />
      )}
      {editing === 'app' && (
        <WorkerForm
          isNew
          app
          site={site}
          initial={blank}
          onCancel={() => setEditing(null)}
          onSave={async (form) => {
            await api.createWorker(site.id, { ...form, kind: 'app', name: 'App', processes: 1 })
            setEditing(null)
            refresh()
          }}
        />
      )}
      {appSite && !appProcess && editing === null && data.supervisor && (
        <p className="rounded-md bg-amber-50 p-3 text-sm text-amber-800">
          This app has no start command yet, so nothing answers on its port and visitors get an error page.
        </p>
      )}
      {data.workers.length === 0 && editing === null && data.supervisor && !appSite && (
        <p className="text-sm text-slate-500">No workers yet.</p>
      )}
      <ul className="divide-y divide-slate-100">
        {workers.map((w) =>
          editing === w.id ? (
            <li key={w.id} className="py-3">
              <WorkerForm
                app={w.kind === 'app'}
                site={site}
                initial={body(w)}
                onCancel={() => setEditing(null)}
                onSave={async (form) => {
                  await api.updateWorker(w.id, { ...form, enabled: w.enabled })
                  setEditing(null)
                  refresh()
                }}
              />
            </li>
          ) : (
            <li key={w.id} className="flex flex-wrap items-start gap-x-4 gap-y-2 py-3">
              <div className="min-w-0 flex-1">
                <div className="flex flex-wrap items-center gap-2">
                  <span className="font-medium text-slate-900">{w.name}</span>
                  {w.kind === 'app' && (
                    <span className="rounded-full bg-indigo-50 px-2 py-0.5 text-xs font-medium text-indigo-700">port {site.port}</span>
                  )}
                  {!w.enabled ? (
                    <span className="rounded-full bg-slate-100 px-2 py-0.5 text-xs font-medium text-slate-600">stopped</span>
                  ) : (
                    w.status.map((p) => (
                      <span
                        key={p.process}
                        title={p.info}
                        className={`rounded-full px-2 py-0.5 text-xs font-medium ${stateClass(p.state)}`}
                      >
                        {p.state.toLowerCase()}
                      </span>
                    ))
                  )}
                  {w.processes > 1 && <span className="text-xs text-slate-500">{w.processes} processes</span>}
                </div>
                <code className="mt-1 block break-all text-sm text-slate-600">{w.command}</code>
                {w.directory && <div className="mt-0.5 text-xs text-slate-500">in {w.directory}</div>}
                {w.enabled && w.status.some((p) => p.state === 'FATAL' || p.state === 'BACKOFF') && (
                  <div className="mt-1 text-xs text-red-600">
                    {w.status.find((p) => p.state === 'FATAL' || p.state === 'BACKOFF').info}
                  </div>
                )}
              </div>
              <div className="flex flex-wrap gap-3 text-sm">
                {canEdit && (
                  <button className="text-indigo-600 hover:underline" onClick={() => setLogOf(logOf === w.id ? null : w.id)}>
                    Output
                  </button>
                )}
                {canEdit && w.enabled && (
                  <button
                    className="text-indigo-600 hover:underline"
                    disabled={!online}
                    onClick={() => act(() => api.restartWorker(w.id))}
                  >
                    Restart
                  </button>
                )}
                {canEdit && (
                  <button
                    className="text-indigo-600 hover:underline"
                    disabled={!online}
                    onClick={() => act(() => api.updateWorker(w.id, body(w, { enabled: !w.enabled })))}
                  >
                    {w.enabled ? 'Stop' : 'Start'}
                  </button>
                )}
                {canEdit && (
                  <button className="text-indigo-600 hover:underline" onClick={() => setEditing(w.id)}>
                    Edit
                  </button>
                )}
                {canEdit && (
                  <button
                    className="text-red-600 hover:underline"
                    disabled={!online}
                    onClick={() =>
                      confirm(
                        w.kind === 'app'
                          ? 'Delete the start command? The app is stopped and visitors get an error page.'
                          : `Delete the worker ${w.name}? Its processes are stopped.`,
                      ) && act(() => api.deleteWorker(w.id))
                    }
                  >
                    Delete
                  </button>
                )}
              </div>
            </li>
          ),
        )}
      </ul>
      {logWorker && <WorkerLog worker={logWorker} onClose={() => setLogOf(null)} />}
    </Card>
  )
}
