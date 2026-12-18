// The SMTP server the panel sends email through, such as alerts.
import { useEffect, useState } from 'react'
import { api } from '../api.js'
import { Button, Card, ErrorNote, Field, Spinner } from './ui.jsx'

const allAlerts = { offline: true, disk: true, load: true, cert: true }
const blank = { host: '', port: 587, tls_mode: 'starttls', username: '', password: '', from: '', alert_email: '', alerts: allAlerts }
const alertKinds = [
  ['offline', 'A server is offline for more than 5 minutes'],
  ['disk', 'A disk is more than 90% full'],
  ['load', 'The load stays above twice the CPUs for 15 minutes'],
  ['cert', 'A site certificate expires within 14 days (renewal is failing)'],
]

export function EmailCard() {
  const [saved, setSaved] = useState(undefined) // undefined: loading; null: none
  const [form, setForm] = useState(blank)
  const [busy, setBusy] = useState('')
  const [message, setMessage] = useState({ ok: '', error: '' })

  const load = async () => {
    try {
      const s = await api.smtp()
      setSaved(s)
      setForm(s ? { ...blank, ...s, password: '' } : blank)
    } catch (err) {
      setMessage({ ok: '', error: err.message })
    }
  }
  useEffect(() => {
    load()
  }, [])

  // No encryption means no login: the user name and password aren't sent.
  const payload = () => (form.tls_mode === 'none' ? { ...form, username: '', password: '' } : form)
  const set = (k) => (e) => setForm({ ...form, [k]: k === 'port' ? Number(e.target.value) : e.target.value })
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
  const save = (e) => {
    e.preventDefault()
    run('save', async () => {
      await api.saveSMTP(payload())
      await load()
      setMessage({ ok: 'Saved.', error: '' })
    })
  }
  const test = () =>
    run('test', async () => {
      const res = await api.testSMTP(payload())
      setMessage({ ok: `Sent a test email to ${res.sent_to}.`, error: '' })
    })
  const remove = () => {
    if (!confirm('Stop sending email from Keel? Alerts will no longer be sent.')) return
    run('remove', async () => {
      await api.deleteSMTP()
      await load()
    })
  }

  return (
    <Card>
      <div className="border-b border-slate-100 px-5 py-4">
        <h2 className="font-medium">Email</h2>
        <p className="mt-1 text-sm text-slate-500">
          The SMTP server Keel sends alerts through, such as your mail provider's or a service like Postmark, Mailgun or Amazon SES. The password is
          stored encrypted.
        </p>
      </div>
      {saved === undefined ? (
        <div className="px-5 py-6">
          <Spinner />
        </div>
      ) : (
        <form onSubmit={save} className="space-y-4 px-5 py-4">
          <div className="grid gap-4 sm:grid-cols-2">
            <Field label="SMTP server" placeholder="smtp.example.com" value={form.host} onChange={set('host')} required />
            <div className="grid grid-cols-2 gap-3">
              <Field label="Port" type="number" min="1" max="65535" value={form.port} onChange={set('port')} required />
              <label className="block">
                <span className="mb-1 block text-sm font-medium text-slate-700">Encryption</span>
                <select
                  className="block w-full rounded-md border border-slate-300 bg-white px-3 py-2 text-sm shadow-sm"
                  value={form.tls_mode}
                  onChange={set('tls_mode')}
                >
                  <option value="starttls">STARTTLS (587)</option>
                  <option value="tls">TLS (465)</option>
                  <option value="none">None (no password)</option>
                </select>
              </label>
            </div>
            <Field label="User name" value={form.username} onChange={set('username')} autoComplete="off" disabled={form.tls_mode === 'none'} />
            <Field
              label="Password"
              type="password"
              placeholder={saved?.has_password ? 'Saved; leave empty to keep it' : ''}
              value={form.password}
              onChange={set('password')}
              autoComplete="new-password"
              disabled={form.tls_mode === 'none'}
            />
            <Field label="Send from" placeholder="Keel <keel@example.com>" value={form.from} onChange={set('from')} required />
            <Field label="Send alerts to (optional)" placeholder="your account's email" value={form.alert_email} onChange={set('alert_email')} />
          </div>
          <fieldset className="space-y-1.5">
            <legend className="mb-1 text-sm font-medium text-slate-700">Email me when</legend>
            {alertKinds.map(([k, label]) => (
              <label key={k} className="flex items-center gap-2 text-sm">
                <input
                  type="checkbox"
                  checked={form.alerts?.[k] ?? true}
                  onChange={(e) => setForm({ ...form, alerts: { ...form.alerts, [k]: e.target.checked } })}
                />
                {label}
              </label>
            ))}
            <p className="text-xs text-slate-500">You also get an email when it's resolved. Checked every minute.</p>
          </fieldset>
          {message.ok && <p className="text-sm text-emerald-700">{message.ok}</p>}
          <ErrorNote>{message.error}</ErrorNote>
          <div className="flex gap-2">
            <Button type="button" variant="secondary" className="px-2.5 py-1 text-xs" onClick={test} disabled={!!busy}>
              {busy === 'test' && <Spinner />}
              Send test email
            </Button>
            <Button type="submit" className="px-2.5 py-1 text-xs" disabled={!!busy}>
              {busy === 'save' && <Spinner />}
              Save
            </Button>
            {saved && (
              <Button type="button" variant="danger" className="ml-auto px-2.5 py-1 text-xs" onClick={remove} disabled={!!busy}>
                Remove
              </Button>
            )}
          </div>
        </form>
      )}
    </Card>
  )
}
