// Cloud accounts in Settings, and the pieces Add server and a server's page
// use for machines Keel creates at a cloud provider.
import { useEffect, useState } from 'react'
import { api } from '../api.js'
import { usePolling } from '../usePolling.js'
import { Button, Card, ErrorNote, Field, Spinner } from './ui.jsx'

const selectClass = 'block w-full rounded-md border border-slate-300 bg-white px-3 py-2 text-sm shadow-sm'

export const sizeLabel = (s) =>
  `${s.vcpus} vCPU · ${s.memory_mb >= 1024 ? `${+(s.memory_mb / 1024).toFixed(1)} GB` : `${s.memory_mb} MB`} RAM · ${s.disk_gb} GB disk` +
  (s.price_monthly > 0 ? ` · about ${s.price_monthly} ${s.currency} a month` : '') +
  ` (${s.id})`

export function CloudAccountsCard() {
  const { data, error, refresh } = usePolling(() => api.cloudAccounts(), 30000)
  const [adding, setAdding] = useState(false)
  const [provider, setProvider] = useState('')
  const [name, setName] = useState('')
  const [values, setValues] = useState({})
  const [formError, setFormError] = useState('')
  const [busy, setBusy] = useState(false)
  const chosen = data?.providers.find((p) => p.id === (provider || data.providers[0]?.id))

  const save = async (e) => {
    e.preventDefault()
    setFormError('')
    setBusy(true)
    try {
      await api.createCloudAccount(chosen.id, name, values)
      setAdding(false)
      setName('')
      setValues({})
      await refresh()
    } catch (err) {
      setFormError(err.message)
    } finally {
      setBusy(false)
    }
  }
  const remove = async (a) => {
    const kept = a.servers > 0 ? ` Its ${a.servers} server${a.servers === 1 ? '' : 's'} stay, but Keel can no longer destroy them at ${a.provider_title}.` : ''
    if (!confirm(`Remove the cloud account ${a.name} from Keel?${kept}`)) return
    try {
      await api.deleteCloudAccount(a.id)
      await refresh()
    } catch (err) {
      setFormError(err.message)
    }
  }

  return (
    <Card>
      <div className="flex items-center border-b border-slate-100 px-5 py-3">
        <h2 className="font-medium">Cloud accounts</h2>
        {!adding && data && (
          <Button className="ml-auto px-2.5 py-1 text-xs" onClick={() => setAdding(true)}>
            Add account
          </Button>
        )}
      </div>
      <div className="space-y-4 px-5 py-4">
        <p className="text-sm text-slate-600">
          Optional. With a provider's API credentials saved, Add server can create the machine for you; it installs the Keel agent on first
          boot. The credentials are stored encrypted and are used only by this panel. Servers you create this way are billed by the provider.
        </p>
        <ErrorNote>{formError || error?.message}</ErrorNote>
        {adding && chosen && (
          <form onSubmit={save} className="space-y-3 rounded-md bg-slate-50 p-4">
            <div className="grid gap-3 sm:grid-cols-2">
              <label className="block">
                <span className="mb-1 block text-sm font-medium text-slate-700">Provider</span>
                <select
                  className={selectClass}
                  value={chosen.id}
                  onChange={(e) => {
                    setProvider(e.target.value)
                    setValues({})
                  }}
                >
                  {data.providers.map((p) => (
                    <option key={p.id} value={p.id}>
                      {p.title}
                    </option>
                  ))}
                </select>
              </label>
              <Field label="Name in Keel (optional)" placeholder={chosen.title} maxLength={60} value={name} onChange={(e) => setName(e.target.value)} />
            </div>
            {chosen.fields.map((f) => (
              <div key={f.name}>
                <Field
                  label={f.label}
                  type={f.secret ? 'password' : 'text'}
                  autoComplete="off"
                  required
                  value={values[f.name] ?? ''}
                  onChange={(e) => setValues({ ...values, [f.name]: e.target.value })}
                />
                {f.help && <p className="mt-1 text-xs text-slate-500">{f.help}</p>}
              </div>
            ))}
            <div className="flex gap-2">
              <Button type="submit" disabled={busy}>
                {busy && <Spinner />}
                Check and save
              </Button>
              <Button type="button" variant="secondary" onClick={() => setAdding(false)}>
                Cancel
              </Button>
            </div>
          </form>
        )}
        {!data ? (
          <Spinner />
        ) : data.accounts.length === 0 ? (
          !adding && <p className="text-sm text-slate-500">No cloud accounts yet.</p>
        ) : (
          <ul className="divide-y divide-slate-100">
            {data.accounts.map((a) => (
              <li key={a.id} className="flex flex-wrap items-center gap-3 py-2 text-sm">
                <span className="font-medium">{a.name}</span>
                <span className="text-slate-500">
                  {a.provider_title} · {a.servers} server{a.servers === 1 ? '' : 's'}
                </span>
                <button className="ml-auto text-red-600 hover:underline" onClick={() => remove(a)}>
                  Remove
                </button>
              </li>
            ))}
          </ul>
        )}
      </div>
    </Card>
  )
}

// CloudServerFields picks where and what to create. It reports the choice
// through onChange as { account_id, region, size, image }, or null while it
// is incomplete.
export function CloudServerFields({ accounts, onChange }) {
  const [accountId, setAccountId] = useState(accounts[0].id)
  const [options, setOptions] = useState(null)
  const [error, setError] = useState('')
  const [region, setRegion] = useState('')
  const [size, setSize] = useState('')
  const [image, setImage] = useState('')

  useEffect(() => {
    let stale = false
    setOptions(null)
    setError('')
    api
      .cloudOptions(accountId)
      .then((o) => {
        if (stale) return
        setOptions(o)
        setRegion(o.regions[0]?.id ?? '')
        setImage(o.images[o.images.length - 1]?.id ?? '')
      })
      .catch((err) => !stale && setError(err.message))
    return () => {
      stale = true
    }
  }, [accountId])

  const sizes = (options?.sizes ?? []).filter((s) => !s.regions?.length || s.regions.includes(region))
  const sizeOk = sizes.some((s) => s.id === size)
  useEffect(() => {
    if (options && !sizeOk) setSize(sizes[0]?.id ?? '')
  }, [options, region]) // eslint-disable-line
  useEffect(() => {
    onChange(options && region && sizeOk && image ? { account_id: accountId, region, size, image } : null)
  }, [options, accountId, region, size, image, sizeOk]) // eslint-disable-line

  return (
    <div className="space-y-3">
      {accounts.length > 1 && (
        <label className="block">
          <span className="mb-1 block text-sm font-medium text-slate-700">Cloud account</span>
          <select className={selectClass} value={accountId} onChange={(e) => setAccountId(Number(e.target.value))}>
            {accounts.map((a) => (
              <option key={a.id} value={a.id}>
                {a.name} ({a.provider_title})
              </option>
            ))}
          </select>
        </label>
      )}
      <ErrorNote>{error}</ErrorNote>
      {!options ? (
        !error && <Spinner />
      ) : (
        <>
          <div className="grid gap-3 sm:grid-cols-2">
            <label className="block">
              <span className="mb-1 block text-sm font-medium text-slate-700">Region</span>
              <select className={selectClass} value={region} onChange={(e) => setRegion(e.target.value)}>
                {options.regions.map((r) => (
                  <option key={r.id} value={r.id}>
                    {r.name}
                  </option>
                ))}
              </select>
            </label>
            <label className="block">
              <span className="mb-1 block text-sm font-medium text-slate-700">System</span>
              <select className={selectClass} value={image} onChange={(e) => setImage(e.target.value)}>
                {options.images.map((i) => (
                  <option key={i.id} value={i.id}>
                    {i.name}
                  </option>
                ))}
              </select>
            </label>
          </div>
          <label className="block">
            <span className="mb-1 block text-sm font-medium text-slate-700">Size</span>
            <select className={selectClass} value={size} onChange={(e) => setSize(e.target.value)}>
              {sizes.length === 0 && <option value="">Nothing on offer in this region</option>}
              {sizes.map((s) => (
                <option key={s.id} value={s.id}>
                  {sizeLabel(s)}
                </option>
              ))}
            </select>
          </label>
        </>
      )}
    </div>
  )
}

const cloudStatusText = {
  provisioning: 'The provider is still creating the machine.',
  running: 'The machine is running. It installs the Keel agent on first boot, which takes a few minutes; this page changes when it links.',
  off: 'The machine is switched off at the provider.',
  gone: 'The provider no longer has this machine.',
}

// CloudBooting is shown on a server's page until a machine Keel created links.
export function CloudBooting({ server }) {
  const { data, error } = usePolling(() => api.serverCloud(server.id), 10000, server.id)
  return (
    <Card className="space-y-2 p-6">
      <h2 className="font-medium">This server is being set up</h2>
      {error ? (
        <ErrorNote>{error.message}</ErrorNote>
      ) : !data ? (
        <Spinner />
      ) : (
        <p className="text-sm text-slate-600">
          {cloudStatusText[data.status] ?? data.status}
          {data.ip && (
            <>
              {' '}
              Its address is <span className="font-mono">{data.ip}</span>.
            </>
          )}
        </p>
      )}
      <p className="text-sm text-slate-500">
        If it has not linked after ten minutes, look at <span className="font-mono">/var/log/cloud-init-output.log</span> on the machine,
        or get an install command below and run it there yourself.
      </p>
    </Card>
  )
}
