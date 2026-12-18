// S3-compatible buckets for backups, set up on the Settings page.
import { useState } from 'react'
import { api } from '../api.js'
import { usePolling } from '../usePolling.js'
import { Button, Card, ErrorNote, Field, Spinner } from './ui.jsx'
import { BackupList } from './Backups.jsx'

const empty = { name: '', endpoint: '', secure: true, region: '', bucket: '', prefix: 'keel', path_style: false, access_key: '', secret_key: '' }

export function StorageCard() {
  const { data, error, refresh } = usePolling(() => api.destinations(), 30000)
  const [form, setForm] = useState(null)
  const [busy, setBusy] = useState('')
  const [message, setMessage] = useState({ ok: '', error: '' })
  const [open, setOpen] = useState(null)
  const set = (k) => (e) => setForm({ ...form, [k]: e.target.type === 'checkbox' ? e.target.checked : e.target.value })

  const run = async (what, fn) => {
    setMessage({ ok: '', error: '' })
    setBusy(what)
    try {
      await fn()
    } catch (err) {
      setMessage({ ok: '', error: err.message })
    } finally {
      setBusy('')
    }
  }
  const test = () =>
    run('test', async () => {
      await api.testDestination(form)
      setMessage({ ok: 'Keel wrote, read and deleted a test file in this bucket.', error: '' })
    })
  const save = (e) => {
    e.preventDefault()
    run('save', async () => {
      await api.createDestination(form)
      setForm(null)
      refresh()
    })
  }
  const remove = (d) => {
    if (!confirm(`Remove the storage ${d.name}? The bucket and its files are not touched.`)) return
    run('remove', async () => {
      await api.deleteDestination(d.id)
      refresh()
    })
  }

  return (
    <Card>
      <div className="flex items-start gap-4 border-b border-slate-100 px-5 py-4">
        <div>
          <h2 className="font-medium">Backup storage</h2>
          <p className="mt-1 text-sm text-slate-500">
            S3-compatible buckets (Amazon S3, Cloudflare R2, Backblaze B2, Wasabi, MinIO…) that backups can go to instead of the server's own
            disk. Keel doesn't encrypt backups, so keep the bucket private. The secret key is stored encrypted and only sent to a server when it
            makes, restores or deletes a backup.
          </p>
        </div>
        {!form && (
          <Button className="shrink-0 px-2.5 py-1 text-xs" onClick={() => setForm(empty)}>
            Add storage
          </Button>
        )}
      </div>
      {error && (
        <div className="px-5 pt-3">
          <ErrorNote>{error.message}</ErrorNote>
        </div>
      )}
      {!form && message.error && (
        <div className="px-5 pt-3">
          <ErrorNote>{message.error}</ErrorNote>
        </div>
      )}
      {form && (
        <form onSubmit={save} className="space-y-4 border-b border-slate-100 px-5 py-4">
          <div className="grid gap-4 sm:grid-cols-2">
            <Field label="Name" placeholder="Wasabi EU" value={form.name} onChange={set('name')} required />
            <Field label="Endpoint" placeholder="s3.eu-central-1.amazonaws.com" value={form.endpoint} onChange={set('endpoint')} required />
            <Field label="Bucket" placeholder="my-backups" value={form.bucket} onChange={set('bucket')} required />
            <Field label="Region (optional)" placeholder="eu-central-1" value={form.region} onChange={set('region')} />
            <Field label="Folder in the bucket (optional)" placeholder="keel" value={form.prefix} onChange={set('prefix')} />
            <Field label="Access key" value={form.access_key} onChange={set('access_key')} required autoComplete="off" />
            <Field label="Secret key" type="password" value={form.secret_key} onChange={set('secret_key')} required autoComplete="new-password" />
          </div>
          <div className="flex flex-wrap gap-x-6 gap-y-2 text-sm">
            <label className="flex items-center gap-2">
              <input type="checkbox" checked={form.secure} onChange={set('secure')} /> Use HTTPS
            </label>
            <label className="flex items-center gap-2">
              <input type="checkbox" checked={form.path_style} onChange={set('path_style')} /> Path-style URLs (MinIO and some other servers)
            </label>
          </div>
          {message.ok && <p className="text-sm text-emerald-700">{message.ok}</p>}
          <ErrorNote>{message.error}</ErrorNote>
          <div className="flex gap-2">
            <Button type="button" variant="secondary" className="px-2.5 py-1 text-xs" onClick={test} disabled={!!busy}>
              {busy === 'test' && <Spinner />}
              Test from the panel
            </Button>
            <Button type="submit" className="px-2.5 py-1 text-xs" disabled={!!busy}>
              {busy === 'save' && <Spinner />}
              Save
            </Button>
            <Button
              type="button"
              variant="secondary"
              className="px-2.5 py-1 text-xs"
              onClick={() => {
                setForm(null)
                setMessage({ ok: '', error: '' })
              }}
            >
              Cancel
            </Button>
          </div>
        </form>
      )}
      {!data ? (
        <div className="px-5 py-6">
          <Spinner />
        </div>
      ) : data.length === 0 ? (
        <p className="px-5 py-6 text-sm text-slate-500">No backup storage yet: backups are kept on each server.</p>
      ) : (
        <ul className="divide-y divide-slate-100">
          {data.map((d) => (
            <li key={d.id} className="flex flex-wrap items-center gap-x-4 gap-y-1 px-5 py-3 text-sm">
              <span className="font-medium">{d.name}</span>
              <span className="font-mono text-xs text-slate-500">
                {d.bucket}
                {d.prefix ? '/' + d.prefix : ''} at {d.endpoint}
              </span>
              <button
                className="text-xs text-indigo-700 hover:underline disabled:text-slate-500 disabled:no-underline"
                disabled={d.backups === 0}
                aria-expanded={open === d.id}
                onClick={() => setOpen(open === d.id ? null : d.id)}
              >
                {d.backups === 1 ? '1 backup' : `${d.backups} backups`}
              </button>
              <Button variant="danger" className="ml-auto px-2.5 py-1 text-xs" disabled={d.backups > 0 || !!busy} onClick={() => remove(d)}>
                Remove
              </Button>
              {open === d.id && <DestinationBackups destination={d} onChange={refresh} />}
            </li>
          ))}
        </ul>
      )}
    </Card>
  )
}

// DestinationBackups lists what a bucket holds, including backups of servers
// that have been removed, which have no other page.
function DestinationBackups({ destination, onChange }) {
  const { data, error, refresh } = usePolling(() => api.destinationBackups(destination.id), 5000, destination.id)
  return (
    <div className="mt-2 w-full rounded-md border border-slate-200">
      {error && (
        <div className="px-5 pt-3">
          <ErrorNote>{error.message}</ErrorNote>
        </div>
      )}
      <BackupList
        backups={data?.backups}
        online
        withNames
        onChange={() => {
          refresh()
          onChange()
        }}
      />
    </div>
  )
}
