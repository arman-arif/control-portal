import { useCallback, useEffect, useState } from 'react'
import { api } from '../api.js'
import { Button, Card, CopyBox, ErrorNote, Field, Spinner } from './ui.jsx'

// PasswordStep asks for the password again before a security change.
function PasswordStep({ label, onSubmit, onCancel, danger }) {
  const [password, setPassword] = useState('')
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  return (
    <form
      className="space-y-3"
      onSubmit={async (e) => {
        e.preventDefault()
        setError('')
        setBusy(true)
        try {
          await onSubmit(password)
        } catch (err) {
          setError(err.message)
        } finally {
          setBusy(false)
        }
      }}
    >
      <div className="max-w-xs">
        <Field label="Your password" type="password" autoComplete="current-password" required autoFocus value={password} onChange={(e) => setPassword(e.target.value)} />
      </div>
      <ErrorNote>{error}</ErrorNote>
      <div className="flex gap-2">
        <Button type="submit" variant={danger ? 'danger' : 'primary'} disabled={busy}>
          {busy && <Spinner />}
          {label}
        </Button>
        <Button type="button" variant="secondary" onClick={onCancel}>
          Cancel
        </Button>
      </div>
    </form>
  )
}

function RecoveryCodes({ codes, onDone }) {
  const text = codes.join('\n')
  const download = () => {
    const url = URL.createObjectURL(new Blob([`Keel recovery codes (each works once)\n\n${text}\n`], { type: 'text/plain' }))
    const a = document.createElement('a')
    a.href = url
    a.download = 'keel-recovery-codes.txt'
    a.click()
    URL.revokeObjectURL(url)
  }
  return (
    <div className="space-y-3">
      <p className="text-sm text-slate-700">
        Save these recovery codes somewhere safe, such as a password manager. Each one logs you in once if you lose your phone. They
        are shown only now.
      </p>
      <ul className="grid max-w-sm grid-cols-2 gap-x-6 gap-y-1 rounded-md bg-slate-50 px-4 py-3 font-mono text-sm">
        {codes.map((c) => (
          <li key={c}>{c}</li>
        ))}
      </ul>
      <div className="flex flex-wrap gap-2">
        <Button variant="secondary" onClick={() => navigator.clipboard.writeText(text)}>
          Copy
        </Button>
        <Button variant="secondary" onClick={download}>
          Download
        </Button>
        <Button onClick={onDone}>I have saved them</Button>
      </div>
    </div>
  )
}

function TOTPSetup({ setup, onConfirmed, onCancel }) {
  const [code, setCode] = useState('')
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  return (
    <div className="space-y-4">
      <p className="text-sm text-slate-700">
        Scan this with an authenticator app (1Password, Google Authenticator, Aegis, Authy…), then type the code it shows.
      </p>
      <div className="flex flex-wrap items-start gap-6">
        <img
          src={`data:image/svg+xml;charset=utf-8,${encodeURIComponent(setup.qr_svg)}`}
          alt="QR code for your authenticator app"
          className="h-48 w-48 rounded-md border border-slate-200"
        />
        <div className="min-w-0 flex-1 space-y-2">
          <p className="text-sm text-slate-500">Can't scan it? Enter this key by hand:</p>
          <CopyBox text={setup.secret} />
        </div>
      </div>
      <form
        className="space-y-3"
        onSubmit={async (e) => {
          e.preventDefault()
          setError('')
          setBusy(true)
          try {
            const res = await api.confirmTOTP(code)
            onConfirmed(res.recovery_codes)
          } catch (err) {
            setError(err.message)
          } finally {
            setBusy(false)
          }
        }}
      >
        <div className="max-w-xs">
          <Field label="Code from the app" inputMode="numeric" autoComplete="one-time-code" required value={code} onChange={(e) => setCode(e.target.value)} />
        </div>
        <ErrorNote>{error}</ErrorNote>
        <div className="flex gap-2">
          <Button type="submit" disabled={busy}>
            {busy && <Spinner />}
            Turn on
          </Button>
          <Button type="button" variant="secondary" onClick={onCancel}>
            Cancel
          </Button>
        </div>
      </form>
    </div>
  )
}

export function TwoFactorCard() {
  const [state, setState] = useState(null)
  const [step, setStep] = useState(null) // setup-password | setup | codes | new-codes | disable
  const [setup, setSetup] = useState(null)
  const [codes, setCodes] = useState(null)
  const [error, setError] = useState('')

  const load = useCallback(() => {
    api.twoFactor().then(setState, (err) => setError(err.message))
  }, [])
  useEffect(load, [load])

  const done = () => {
    setStep(null)
    setSetup(null)
    setCodes(null)
    load()
  }

  return (
    <Card className="space-y-4 p-5">
      <div className="flex flex-wrap items-center gap-3">
        <h2 className="font-medium">Two-factor login</h2>
        {state && (
          <span
            className={`rounded-full px-2 py-0.5 text-xs font-medium ${state.totp ? 'bg-emerald-100 text-emerald-800' : 'bg-slate-100 text-slate-600'}`}
          >
            {state.totp ? 'On' : 'Off'}
          </span>
        )}
      </div>
      <ErrorNote>{error}</ErrorNote>
      {!state ? (
        <Spinner />
      ) : step === 'setup-password' ? (
        <PasswordStep
          label="Continue"
          onCancel={() => setStep(null)}
          onSubmit={async (password) => {
            setSetup(await api.setupTOTP(password))
            setStep('setup')
          }}
        />
      ) : step === 'setup' ? (
        <TOTPSetup
          setup={setup}
          onCancel={done}
          onConfirmed={(c) => {
            setCodes(c)
            setStep('codes')
            load()
          }}
        />
      ) : step === 'codes' ? (
        <RecoveryCodes codes={codes} onDone={done} />
      ) : step === 'new-codes' ? (
        <PasswordStep
          label="Make new codes"
          onCancel={() => setStep(null)}
          onSubmit={async (password) => {
            setCodes((await api.newRecoveryCodes(password)).recovery_codes)
            setStep('codes')
          }}
        />
      ) : step === 'disable' ? (
        <PasswordStep
          label="Turn off two-factor login"
          danger
          onCancel={() => setStep(null)}
          onSubmit={async (password) => {
            await api.disableTOTP(password)
            done()
          }}
        />
      ) : state.totp ? (
        <div className="space-y-3">
          <p className="text-sm text-slate-700">
            Logging in asks for a code from your authenticator app after your password.{' '}
            <span className={state.recovery_left <= 3 ? 'font-medium text-amber-700' : ''}>
              {state.recovery_left} of 10 recovery codes left.
            </span>
          </p>
          <div className="flex flex-wrap gap-2">
            <Button variant="secondary" onClick={() => setStep('new-codes')}>
              New recovery codes
            </Button>
            <Button variant="danger" onClick={() => setStep('disable')}>
              Turn off
            </Button>
          </div>
        </div>
      ) : (
        <div className="space-y-3">
          <p className="text-sm text-slate-700">
            With two-factor login, a password alone is not enough to get in: you also type a code from an app on your phone.
            Anyone who can log in to Keel can reach your servers, so turn it on.
          </p>
          <Button onClick={() => setStep('setup-password')}>Set up an authenticator app</Button>
        </div>
      )}
    </Card>
  )
}
