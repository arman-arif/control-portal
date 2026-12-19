// The per-server switch for tools that act as root.
import { useState } from 'react'
import { api } from '../api.js'
import { Button, Card, ErrorNote, Field } from './ui.jsx'

export function RootToolsCard({ server, onChange }) {
  const [confirmName, setConfirmName] = useState('')
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)

  const set = async (enabled) => {
    setError('')
    setBusy(true)
    try {
      await api.setRootTools(server.id, enabled, enabled ? confirmName : '')
      setConfirmName('')
      onChange()
    } catch (err) {
      setError(err.message)
    } finally {
      setBusy(false)
    }
  }

  return (
    <Card className={`space-y-3 p-5 ${server.root_tools ? 'border-amber-300' : ''}`}>
      <div className="flex flex-wrap items-center gap-3">
        <h2 className="font-medium">Root tools</h2>
        <span
          className={`rounded-full px-2 py-0.5 text-xs font-medium ${server.root_tools ? 'bg-amber-100 text-amber-800' : 'bg-slate-100 text-slate-600'}`}
        >
          {server.root_tools ? 'On' : 'Off'}
        </span>
      </div>
      <p className="text-sm text-slate-600">
        Root tools let this panel run cron jobs as root, manage the SSH keys of root and of users that aren't a site's, create users with sudo, and browse the whole server in the file manager. With them on, anyone who can log in to Keel can run commands as root on{' '}
        {server.name}. Site tools always work without them.
      </p>
      {server.root_tools ? (
        <>
          <p className="text-sm text-slate-600">Turning them off removes root's cron jobs from the server; they stay here, paused.</p>
          <Button variant="secondary" disabled={busy} onClick={() => set(false)}>
            Turn off root tools
          </Button>
        </>
      ) : (
        <form
          className="flex flex-wrap items-end gap-3"
          onSubmit={(e) => {
            e.preventDefault()
            set(true)
          }}
        >
          <div className="min-w-64 flex-1">
            <Field
              label={`Type ${server.name} to turn them on`}
              value={confirmName}
              onChange={(e) => setConfirmName(e.target.value)}
              autoComplete="off"
            />
          </div>
          <Button type="submit" variant="danger" disabled={busy || confirmName !== server.name}>
            Turn on root tools
          </Button>
        </form>
      )}
      <ErrorNote>{error}</ErrorNote>
    </Card>
  )
}
