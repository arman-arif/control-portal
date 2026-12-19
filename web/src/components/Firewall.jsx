// The server's UFW firewall: Keel lists and manages every rule, and keeps SSH
// reachable.
import { useState } from 'react'
import { api } from '../api.js'
import { usePolling } from '../usePolling.js'
import { Button, Card, ErrorNote, Field, Spinner } from './ui.jsx'
import { JobLog } from './Jobs.jsx'

const actionStyles = {
  allow: 'bg-emerald-50 text-emerald-700',
  limit: 'bg-sky-50 text-sky-700',
  deny: 'bg-red-50 text-red-700',
  reject: 'bg-red-50 text-red-700',
}

const select = 'block w-full rounded-md border border-slate-300 px-3 py-2 text-sm shadow-sm'

// allowsPort mirrors the agent's check, to mark the rules that keep SSH open.
function allowsPort(rule, port) {
  if (!rule.parsed || rule.route || rule.direction !== 'in' || !['allow', 'limit'].includes(rule.action)) return false
  if (rule.proto !== 'any' && rule.proto !== 'tcp') return false
  if (rule.app) return port === 22 && rule.app.toLowerCase() === 'openssh'
  return rule.port.split(',').some((p) => {
    const [lo, hi = lo] = p.split(':').map(Number)
    return port >= lo && port <= hi
  })
}

export function FirewallCard({ serverId, online }) {
  const { data: st, error, refresh, setData } = usePolling(() => api.firewall(serverId), 15000, serverId)
  const [installing, setInstalling] = useState(null)
  const [busy, setBusy] = useState(false)
  const [actionError, setActionError] = useState('')

  const change = async (body) => {
    setActionError('')
    setBusy(true)
    try {
      // The answer is the firewall's new state.
      setData(await api.changeFirewall(serverId, body))
      return true
    } catch (err) {
      setActionError(err.message)
      return false
    } finally {
      setBusy(false)
    }
  }

  if (!online) return <Card className="p-6 text-sm text-slate-500">The firewall is read from the server, which is offline.</Card>
  if (!st) return error ? <ErrorNote>{error.message}</ErrorNote> : <Spinner />

  if (!st.installed) {
    return (
      <Card className="space-y-3 p-5">
        <h2 className="font-medium">Firewall</h2>
        <p className="text-sm text-slate-600">UFW is not installed on this server.</p>
        <Button
          disabled={busy || installing}
          onClick={async () => {
            setActionError('')
            try {
              setInstalling((await api.installFirewall(serverId)).id)
            } catch (err) {
              setActionError(err.message)
            }
          }}
        >
          Install UFW
        </Button>
        <ErrorNote>{actionError}</ErrorNote>
        {installing && (
          <>
            <JobLog jobId={installing} />
            <Button variant="secondary" onClick={refresh}>
              Check again
            </Button>
          </>
        )}
      </Card>
    )
  }

  const sshPorts = st.ssh_ports ?? []
  return (
    <div className="space-y-4">
      {error && <ErrorNote>{error.message}</ErrorNote>}
      <Card className="space-y-4 p-5">
        <div className="flex flex-wrap items-center gap-3">
          <h2 className="font-medium">Firewall (UFW)</h2>
          <span
            className={`rounded-full px-2 py-0.5 text-xs font-medium ${st.active ? 'bg-emerald-50 text-emerald-700' : 'bg-slate-100 text-slate-600'}`}
          >
            {st.active ? 'Active' : 'Inactive'}
          </span>
          <div className="ml-auto flex gap-2">
            {st.active ? (
              <Button
                variant="secondary"
                disabled={busy}
                onClick={() => confirm('Turn the firewall off? Every port will be open.') && change({ op: 'disable' })}
              >
                Turn off
              </Button>
            ) : (
              <Button disabled={busy} onClick={() => change({ op: 'enable' })}>
                Turn on
              </Button>
            )}
          </div>
        </div>
        <div className="flex flex-wrap items-end gap-4 text-sm">
          <label className="block">
            <span className="mb-1 block font-medium text-slate-700">Incoming, unless a rule says otherwise</span>
            <select
              className={select}
              value={st.incoming}
              disabled={busy}
              onChange={(e) => change({ op: 'default', policy: e.target.value })}
            >
              <option value="deny">Deny</option>
              <option value="reject">Reject</option>
              <option value="allow">Allow</option>
            </select>
          </label>
          <p className="text-slate-500">Outgoing: {st.outgoing || 'allow'}</p>
        </div>
        <p className="text-sm text-slate-500">
          {sshPorts.length
            ? `SSH listens on port ${sshPorts.join(', ')}. Keel won't let a change close it: turning the firewall on adds a rule for it if there is none.`
            : 'No SSH server was found on this server.'}{' '}
          The Keel agent connects out to the panel, so it keeps working whatever the incoming rules are.
        </p>
        <ErrorNote>{actionError}</ErrorNote>
      </Card>

      <Card>
        <div className="border-b border-slate-200 px-5 py-3">
          <h2 className="font-medium">Rules</h2>
          <p className="text-sm text-slate-500">
            Every rule on the server, including ones made by hand. UFW checks them in this order and the first match wins.
          </p>
        </div>
        {st.rules.length === 0 && <p className="px-5 py-6 text-sm text-slate-500">No rules.</p>}
        <ul className="divide-y divide-slate-100">
          {st.rules.map((rule) => (
            <RuleRow key={rule.raw} rule={rule} ssh={sshPorts.some((p) => allowsPort(rule, p))} busy={busy} onDelete={() => change({ op: 'delete', raw: rule.raw })} />
          ))}
        </ul>
        <div className="border-t border-slate-200 p-5">
          <AddRule busy={busy} onAdd={(rule) => change({ op: 'add', rule })} />
        </div>
      </Card>
    </div>
  )
}

function RuleRow({ rule, ssh, busy, onDelete }) {
  const where = rule.app ? `${rule.app} (app)` : rule.port ? `${rule.port}${rule.proto !== 'any' ? `/${rule.proto}` : ''}` : 'all ports'
  return (
    <li className="flex flex-wrap items-center gap-x-4 gap-y-2 px-5 py-3 text-sm">
      {rule.parsed ? (
        <div className="flex min-w-0 flex-1 flex-wrap items-center gap-2">
          <span className={`rounded px-1.5 py-0.5 text-xs font-medium uppercase ${actionStyles[rule.action] || ''}`}>{rule.action}</span>
          <span className="text-slate-500">{rule.direction}</span>
          <code className="font-mono">{where}</code>
          <span className="text-slate-500">from</span>
          <code className="font-mono">{rule.from === 'any' ? 'anywhere' : rule.from}</code>
          {rule.from_port && <span className="text-slate-500">port {rule.from_port}</span>}
          {rule.to !== 'any' && <span className="text-slate-500">to {rule.to}</span>}
          {rule.interface && <span className="text-slate-500">on {rule.interface}</span>}
          {ssh && <span className="rounded bg-amber-50 px-1.5 py-0.5 text-xs font-medium text-amber-800">SSH</span>}
          {rule.comment && <span className="text-slate-500">· {rule.comment}</span>}
        </div>
      ) : (
        <code className="min-w-0 flex-1 font-mono break-all">ufw {rule.raw}</code>
      )}
      <Button variant="danger" disabled={busy} title={`ufw ${rule.raw}`} onClick={() => confirm(`Delete the rule "ufw ${rule.raw}"?`) && onDelete()}>
        Delete
      </Button>
    </li>
  )
}

function AddRule({ busy, onAdd }) {
  const empty = { action: 'allow', direction: 'in', port: '', proto: 'tcp', from: '', comment: '' }
  const [rule, setRule] = useState(empty)
  const set = (k) => (e) => setRule({ ...rule, [k]: e.target.value })

  return (
    <form
      className="space-y-3"
      onSubmit={async (e) => {
        e.preventDefault()
        if (await onAdd({ ...rule, port: rule.port.trim(), from: rule.from.trim(), comment: rule.comment.trim() })) setRule(empty)
      }}
    >
      <h3 className="text-sm font-medium">Add a rule</h3>
      <div className="grid gap-3 sm:grid-cols-3 lg:grid-cols-6">
        <label className="block text-sm">
          <span className="mb-1 block font-medium text-slate-700">Action</span>
          <select className={select} value={rule.action} onChange={set('action')}>
            <option value="allow">Allow</option>
            <option value="limit">Limit (slow down repeated connections)</option>
            <option value="deny">Deny</option>
            <option value="reject">Reject</option>
          </select>
        </label>
        <label className="block text-sm">
          <span className="mb-1 block font-medium text-slate-700">Direction</span>
          <select className={select} value={rule.direction} onChange={set('direction')}>
            <option value="in">Incoming</option>
            <option value="out">Outgoing</option>
          </select>
        </label>
        <Field label="Port" value={rule.port} onChange={set('port')} placeholder="443, 8000:8100, 80,443" required />
        <label className="block text-sm">
          <span className="mb-1 block font-medium text-slate-700">Protocol</span>
          <select className={select} value={rule.proto} onChange={set('proto')}>
            <option value="tcp">TCP</option>
            <option value="udp">UDP</option>
            <option value="any">Any</option>
          </select>
        </label>
        <Field label="From (optional)" value={rule.from} onChange={set('from')} placeholder="anywhere, or 203.0.113.0/24" />
        <Field label="Comment (optional)" value={rule.comment} onChange={set('comment')} maxLength={100} />
      </div>
      <Button type="submit" disabled={busy || !rule.port.trim()}>
        Add rule
      </Button>
    </form>
  )
}
