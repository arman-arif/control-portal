// Queued jobs on a server: the recent list and a live log of one job.
import { useEffect, useRef, useState } from 'react'
import { api } from '../api.js'
import { usePolling } from '../usePolling.js'
import { Button, Card, ErrorNote, Spinner } from './ui.jsx'
import { timeAgo } from '../format.js'

const actionLabels = {
  'packages.refresh': 'Refresh package lists',
}

export const componentNames = {
  nginx: 'Nginx',
  php: 'PHP',
  mysql: 'MySQL',
  mariadb: 'MariaDB',
  redis: 'Redis',
  nodejs: 'Node.js',
  certbot: 'Certbot',
  composer: 'Composer',
  supervisor: 'Supervisor',
  python: 'Python',
}

// Apps Keel installs into a new site, as protocol.Installs.
export const installNames = {
  wordpress: 'WordPress',
  laravel: 'Laravel',
  symfony: 'Symfony',
  codeigniter: 'CodeIgniter',
  nextjs: 'Next.js',
  nestjs: 'Nest.js',
  nuxt: 'Nuxt',
  django: 'Django',
  flask: 'Flask',
  fastapi: 'FastAPI',
  html: 'A starter page',
}

const siteActionLabels = {
  'site.create': 'Create site',
  'site.update': 'Update site',
  'site.delete': 'Delete site',
  'site.ssl.issue': 'Get certificate for',
  'site.deploy': 'Deploy',
  'site.deploykey': 'Make deploy key for',
  'site.env.write': 'Save .env of',
}

const dbActionLabels = {
  'db.create': 'Create database',
  'db.drop': 'Drop database',
  'db.user.create': 'Set up database user',
  'db.user.grants': 'Change access of database user',
  'db.user.drop': 'Delete database user',
}

export function jobLabel(action, params) {
  if (action === 'cron.sync') {
    const who = params?.user === 'root' ? 'root' : params?.user ?? ''
    return `Update cron jobs of ${who}${params?.change ? ` (${params.change})` : ''}`
  }
  if (action === 'worker.sync') {
    const verb = { create: 'Add', update: 'Change', delete: 'Delete', start: 'Start', stop: 'Stop' }[params?.change] ?? 'Update'
    return `${verb} worker ${params?.worker ?? ''}`
  }
  if (action === 'worker.restart') return `Restart worker ${params?.worker ?? ''}`
  if (action === 'cron.run') return `Run cron command as ${params?.site?.system_user ?? 'root'}: ${params?.command ?? ''}`
  if (action === 'db.query') {
    if (params?.op === 'sql') return `Run SQL in ${params?.database ?? ''}`
    return `${{ insert: 'Insert a row into', update: 'Edit a row of', delete: 'Delete a row from' }[params?.op] ?? params?.op} ${params?.database ?? ''}.${params?.table ?? ''}`
  }
  if (action === 'files.op') {
    const verb = { save: 'Save', upload: 'Upload', mkdir: 'Make folder', rename: 'Rename', delete: 'Delete', chmod: `Set mode ${params?.mode} on` }[params?.op] ?? params?.op
    return `${verb} ${params?.path ?? ''}${params?.to ? ` to ${params.to}` : ''} (as ${params?.user ?? '?'})`
  }
  if (action === 'ssh.key.add') return `Add SSH key ${params?.comment || params?.fingerprint || ''} to ${params?.user ?? ''}`
  if (action === 'ssh.key.remove') return `Remove SSH key ${params?.fingerprint ?? ''} from ${params?.user ?? ''}`
  if (action === 'user.create') return `Create user ${params?.name ?? ''}${params?.sudo ? ' with sudo' : ''}`
  if (action === 'user.delete') return `Delete user ${params?.name ?? ''}`
  if (action === 'user.sudo') return `${params?.sudo ? 'Give' : 'Take'} sudo ${params?.sudo ? 'to' : 'from'} ${params?.name ?? ''}`
  if (action === 'firewall.install') return 'Install UFW'
  if (action === 'firewall.change') {
    const r = params?.rule
    switch (params?.op) {
      case 'add':
        return `Firewall: ${r?.action} ${r?.direction} ${r?.port}${r?.proto !== 'any' ? `/${r?.proto}` : ''}${r?.from ? ` from ${r.from}` : ''}`
      case 'delete':
        return `Firewall: delete rule ${params.raw}`
      case 'default':
        return `Firewall: ${params.policy} incoming by default`
      default:
        return params?.op === 'enable' ? 'Turn the firewall on' : 'Turn the firewall off'
    }
  }
  if (action === 'server.root_tools') return params?.enabled ? 'Turn on root tools' : 'Turn off root tools'
  if (action === 'backup.create') {
    return params?.site ? `Back up ${params.site.domain}` : `Back up database ${params?.databases?.[0] ?? ''}`.trim()
  }
  // A location is <server>/<sites|databases>/<name>/<time>.
  if (action === 'backup.restore') return `Restore a backup of ${params?.location?.split('/')[2] ?? ''}`.trim()
  if (action === 'backup.delete') return `Delete a backup of ${params?.location?.split('/')[2] ?? ''}`.trim()
  if (action === 'site.repo.connect') {
    const added = [params?.key_added && 'deploy key', params?.webhook_added && 'webhook'].filter(Boolean).join(' and ')
    return `${added ? `Add ${added} to` : 'Check deploy key and webhook on'} ${params?.repository ?? ''}`
  }
  if (action === 'site.install') return `Install ${installNames[params?.app] ?? params?.app ?? 'an app'} on ${params?.site?.domain ?? ''}`.trim()
  if (dbActionLabels[action]) return `${dbActionLabels[action]} ${params?.name ?? ''}`.trim()
  if (siteActionLabels[action]) return `${siteActionLabels[action]} ${params?.domain ?? params?.site?.domain ?? ''}`.trim()
  if (action === 'stack.install' && params?.component) {
    const name = componentNames[params.component] || params.component
    return `Install ${name}${params.version ? ` ${params.version}` : ''}`
  }
  return actionLabels[action] || action
}

const statusStyles = {
  queued: 'bg-slate-100 text-slate-600',
  running: 'bg-indigo-50 text-indigo-700',
  succeeded: 'bg-emerald-50 text-emerald-700',
  failed: 'bg-red-50 text-red-700',
}

export function JobStatus({ status }) {
  return <span className={`rounded-full px-2 py-0.5 text-xs font-medium ${statusStyles[status] || ''}`}>{status}</span>
}

const isActive = (status) => status === 'queued' || status === 'running'

// Terminal colour codes that tools print even when told not to.
// eslint-disable-next-line no-control-regex
const stripANSI = (text) => text.replace(/\x1b\[[0-9;?]*[A-Za-z]/g, '')

// JobLog follows one job, fetching new output every second until it has
// finished and all output has arrived.
export function JobLog({ jobId }) {
  const [job, setJob] = useState(null)
  const [text, setText] = useState('')
  const [error, setError] = useState('')
  const pre = useRef(null)

  useEffect(() => {
    let after = 0
    let stopped = false
    let timer
    setJob(null)
    setText('')
    setError('')
    const poll = async () => {
      let more = false
      try {
        const res = await api.job(jobId, after)
        if (stopped) return
        setJob(res)
        if (res.logs.length) {
          after = res.logs[res.logs.length - 1].id
          setText((t) => t + res.logs.map((l) => stripANSI(l.text)).join(''))
          more = true
        }
        if (!isActive(res.status) && !more) return
      } catch (err) {
        if (stopped) return
        setError(err.message)
      }
      timer = setTimeout(poll, more ? 0 : 1000)
    }
    poll()
    return () => {
      stopped = true
      clearTimeout(timer)
    }
  }, [jobId])

  // Keep the newest output in view unless the user scrolled up.
  useEffect(() => {
    const el = pre.current
    if (el && el.scrollHeight - el.scrollTop - el.clientHeight < 80) el.scrollTop = el.scrollHeight
  }, [text])

  return (
    <div className="space-y-2">
      {job && (
        <div className="flex flex-wrap items-center gap-2 text-sm">
          <JobStatus status={job.status} />
          <span className="font-medium">{jobLabel(job.action, job.params)}</span>
          {job.status === 'running' && <Spinner />}
          {job.error && <span className="text-red-600">{job.error}</span>}
        </div>
      )}
      <pre
        ref={pre}
        className="max-h-96 overflow-auto rounded-md bg-slate-900 px-3 py-2.5 font-mono text-xs whitespace-pre-wrap text-slate-100"
      >
        {text || (job?.status === 'queued' ? 'Waiting for the server…' : job ? 'No output.' : 'Loading…')}
      </pre>
      <ErrorNote>{error}</ErrorNote>
    </div>
  )
}

export function JobsCard({ serverId, online }) {
  const { data: jobs, refresh } = usePolling(() => api.jobs(serverId), 3000, serverId)
  const [selected, setSelected] = useState(null)
  const [error, setError] = useState('')

  const refreshPackages = async () => {
    setError('')
    try {
      const job = await api.refreshPackages(serverId)
      setSelected(job.id)
      refresh()
    } catch (err) {
      setError(err.message)
    }
  }

  return (
    <Card>
      <div className="flex flex-wrap items-center gap-3 border-b border-slate-100 px-5 py-3">
        <h2 className="font-medium">Jobs</h2>
        <Button variant="secondary" className="ml-auto px-2.5 py-1 text-xs" onClick={refreshPackages}>
          Refresh package lists
        </Button>
      </div>
      {error && (
        <div className="px-5 pt-3">
          <ErrorNote>{error}</ErrorNote>
        </div>
      )}
      {!online && jobs?.some((j) => j.status === 'queued') && (
        <p className="px-5 pt-3 text-sm text-slate-500">Queued jobs start when the server comes back online.</p>
      )}
      {!jobs ? (
        <div className="px-5 py-6">
          <Spinner />
        </div>
      ) : jobs.length === 0 ? (
        <p className="px-5 py-6 text-sm text-slate-500">No jobs yet.</p>
      ) : (
        <ul className="divide-y divide-slate-100">
          {jobs.map((j) => (
            <li key={j.id}>
              <button
                className={`flex w-full flex-wrap items-center gap-3 px-5 py-3 text-left hover:bg-slate-50 ${selected === j.id ? 'bg-slate-50' : ''}`}
                onClick={() => setSelected(selected === j.id ? null : j.id)}
              >
                <JobStatus status={j.status} />
                <span className="text-sm">{jobLabel(j.action, j.params)}</span>
                <span className="ml-auto text-xs text-slate-500">
                  {j.actor ? `${j.actor} · ` : ''}
                  {timeAgo(j.created_at)}
                </span>
              </button>
              {selected === j.id && (
                <div className="px-5 pb-4">
                  <JobLog jobId={j.id} />
                </div>
              )}
            </li>
          ))}
        </ul>
      )}
    </Card>
  )
}
