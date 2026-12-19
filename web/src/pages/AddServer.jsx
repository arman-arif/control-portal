import { useState } from 'react'
import { Link, useNavigate } from 'react-router-dom'
import { api } from '../api.js'
import { Button, Card, ErrorNote, Field, Spinner } from '../components/ui.jsx'
import InstallSteps from '../components/InstallSteps.jsx'
import { CloudServerFields } from '../components/Cloud.jsx'
import { usePolling } from '../usePolling.js'

export default function AddServer() {
  const navigate = useNavigate()
  const [name, setName] = useState('')
  const [created, setCreated] = useState(null)
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const { data: cloud } = usePolling(() => api.cloudAccounts().catch(() => null), 60000)
  const accounts = cloud?.accounts ?? []
  const [where, setWhere] = useState('own') // 'own' or 'cloud'
  const [choice, setChoice] = useState(null)

  const submit = async (e) => {
    e.preventDefault()
    setError('')
    setBusy(true)
    try {
      const res = await api.createServer(name, where === 'cloud' ? choice : null)
      if (res.cloud) {
        navigate(`/servers/${res.server.id}`) // its page follows the machine while it boots
        return
      }
      setCreated(res)
    } catch (err) {
      setError(err.message)
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="mx-auto max-w-2xl">
      <Link to="/servers" className="text-sm text-slate-500 hover:text-slate-900">
        ← Servers
      </Link>
      <h1 className="mt-2 mb-6 text-2xl font-semibold tracking-tight">Add a server</h1>

      {!created ? (
        <Card className="p-6">
          <form onSubmit={submit} className="space-y-4">
            <Field
              label="Server name"
              placeholder="e.g. web-production"
              maxLength={64}
              required
              autoFocus
              value={name}
              onChange={(e) => setName(e.target.value)}
            />
            {accounts.length > 0 && (
              <div className="flex flex-wrap gap-4 text-sm">
                <label className="flex items-center gap-2">
                  <input type="radio" checked={where === 'own'} onChange={() => setWhere('own')} />A server I already have
                </label>
                <label className="flex items-center gap-2">
                  <input type="radio" checked={where === 'cloud'} onChange={() => setWhere('cloud')} />
                  Create one at a cloud provider
                </label>
              </div>
            )}
            {where === 'cloud' ? (
              <>
                <CloudServerFields accounts={accounts} onChange={setChoice} />
                <p className="text-sm text-slate-500">
                  The provider starts billing for the machine as soon as it is created. It installs the Keel agent on first boot and links
                  itself, which takes a few minutes.
                </p>
              </>
            ) : (
              <p className="text-sm text-slate-500">
                Use a fresh Ubuntu 22.04 or 24.04, or Debian 12 or 13, server. You will get a command to run on it next.
              </p>
            )}
            <ErrorNote>{error}</ErrorNote>
            <Button type="submit" disabled={busy || (where === 'cloud' && !choice)}>
              {busy && <Spinner />}
              {where === 'cloud' ? 'Create server' : 'Continue'}
            </Button>
          </form>
        </Card>
      ) : (
        <Card className="p-6">
          <InstallSteps install={created.install} />
          <div className="mt-6 flex gap-3">
            <Button onClick={() => navigate(`/servers/${created.server.id}`)}>Go to server</Button>
          </div>
        </Card>
      )}
    </div>
  )
}
