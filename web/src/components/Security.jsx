import { useCallback, useEffect, useState } from 'react'
import { Link } from 'react-router-dom'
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
        <Field
          label="Your password"
          type="password"
          autoComplete="current-password"
          required
          autoFocus
          value={password}
          onChange={(e) => setPassword(e.target.value)}
        />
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
        Save these recovery codes somewhere safe, such as a password manager. Each one logs you in once if you can't get a code
        another way. They are shown only now.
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
          <Field
            label="Code from the app"
            inputMode="numeric"
            autoComplete="one-time-code"
            required
            value={code}
            onChange={(e) => setCode(e.target.value)}
          />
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

function EmailSetup({ sentTo, onConfirmed, onCancel }) {
  const [code, setCode] = useState('')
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
          onConfirmed((await api.confirmEmail2FA(code)).recovery_codes)
        } catch (err) {
          setError(err.message)
        } finally {
          setBusy(false)
        }
      }}
    >
      <p className="text-sm text-slate-700">We sent a code to {sentTo}. It works for 10 minutes.</p>
      <div className="max-w-xs">
        <Field
          label="Code from the email"
          inputMode="numeric"
          autoComplete="one-time-code"
          required
          autoFocus
          value={code}
          onChange={(e) => setCode(e.target.value)}
        />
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
  )
}

function Method({ title, on, children, actions }) {
  return (
    <div className="flex flex-wrap items-center gap-x-4 gap-y-2 py-3">
      <div className="min-w-0 flex-1">
        <div className="flex items-center gap-2 text-sm font-medium text-slate-900">
          {title}
          {on !== undefined && (
            <span className={`text-xs font-normal ${on ? 'text-emerald-700' : 'text-slate-500'}`}>{on ? 'On' : 'Off'}</span>
          )}
        </div>
        <div className="mt-0.5 text-sm text-slate-500">{children}</div>
      </div>
      <div className="flex gap-2">{actions}</div>
    </div>
  )
}

export function TwoFactorCard() {
  const [state, setState] = useState(null)
  // null | totp-password | totp | email-password | email | codes | new-codes | totp-off | email-off
  const [step, setStep] = useState(null)
  const [setup, setSetup] = useState(null)
  const [sentTo, setSentTo] = useState('')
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
  // A method was turned on: show the recovery codes if it was the first.
  const turnedOn = (c) => {
    load()
    if (c?.length) {
      setCodes(c)
      setStep('codes')
    } else {
      done()
    }
  }

  let body
  if (!state) {
    body = <Spinner />
  } else if (step === 'totp-password') {
    body = (
      <PasswordStep
        label="Continue"
        onCancel={done}
        onSubmit={async (password) => {
          setSetup(await api.setupTOTP(password))
          setStep('totp')
        }}
      />
    )
  } else if (step === 'totp') {
    body = <TOTPSetup setup={setup} onCancel={done} onConfirmed={turnedOn} />
  } else if (step === 'email-password') {
    body = (
      <PasswordStep
        label="Send a code"
        onCancel={done}
        onSubmit={async (password) => {
          setSentTo((await api.setupEmail2FA(password)).sent_to)
          setStep('email')
        }}
      />
    )
  } else if (step === 'email') {
    body = <EmailSetup sentTo={sentTo} onCancel={done} onConfirmed={turnedOn} />
  } else if (step === 'codes') {
    body = <RecoveryCodes codes={codes} onDone={done} />
  } else if (step === 'new-codes') {
    body = (
      <PasswordStep
        label="Make new codes"
        onCancel={done}
        onSubmit={async (password) => {
          setCodes((await api.newRecoveryCodes(password)).recovery_codes)
          setStep('codes')
        }}
      />
    )
  } else if (step === 'totp-off' || step === 'email-off') {
    const last = [state.totp, state.email].filter(Boolean).length === 1
    body = (
      <div className="space-y-3">
        <p className="text-sm text-slate-700">
          {last
            ? 'This is your only method: turning it off turns two-factor login off and deletes your recovery codes.'
            : 'Your other method and your recovery codes keep working.'}
        </p>
        <PasswordStep
          label={step === 'totp-off' ? 'Turn off the authenticator app' : 'Turn off email codes'}
          danger
          onCancel={done}
          onSubmit={async (password) => {
            await (step === 'totp-off' ? api.disableTOTP(password) : api.disableEmail2FA(password))
            done()
          }}
        />
      </div>
    )
  } else {
    body = (
      <div className="space-y-3">
        <p className="text-sm text-slate-700">
          With two-factor login, a password alone is not enough to get in: you also type a code from your phone or your email.
          Anyone who can log in to Keel can reach your servers, so turn it on. An authenticator app is the safer choice: email is
          only as safe as the mailbox.
        </p>
        <div className="divide-y divide-slate-100">
          <Method
            title="Authenticator app"
            on={state.totp}
            actions={
              state.totp ? (
                <Button variant="danger" onClick={() => setStep('totp-off')}>
                  Turn off
                </Button>
              ) : (
                <Button variant="secondary" onClick={() => setStep('totp-password')}>
                  Set up
                </Button>
              )
            }
          >
            A code from 1Password, Google Authenticator, Aegis, Authy or a similar app.
          </Method>
          <Method
            title="Email codes"
            on={state.email}
            actions={
              state.email ? (
                <Button variant="danger" onClick={() => setStep('email-off')}>
                  Turn off
                </Button>
              ) : (
                <Button variant="secondary" disabled={!state.mail_ready} onClick={() => setStep('email-password')}>
                  Turn on
                </Button>
              )
            }
          >
            {state.mail_ready || state.email ? (
              'A code sent to your login address when you log in.'
            ) : (
              <>
                A code sent to your login address. Set up{' '}
                <Link to="/settings" className="text-indigo-600 hover:underline">
                  email under General
                </Link>{' '}
                first.
              </>
            )}
          </Method>
          {state.enabled && (
            <Method
              title="Recovery codes"
              actions={
                <Button variant="secondary" onClick={() => setStep('new-codes')}>
                  New codes
                </Button>
              }
            >
              <span className={state.recovery_left <= 3 ? 'font-medium text-amber-700' : ''}>
                {state.recovery_left} of 10 left.
              </span>{' '}
              Each logs you in once if you can't use your other methods.
            </Method>
          )}
        </div>
      </div>
    )
  }

  return (
    <Card className="space-y-4 p-5">
      <div className="flex flex-wrap items-center gap-3">
        <h2 className="font-medium">Two-factor login</h2>
        {state && (
          <span
            className={`rounded-full px-2 py-0.5 text-xs font-medium ${state.enabled ? 'bg-emerald-100 text-emerald-800' : 'bg-slate-100 text-slate-600'}`}
          >
            {state.enabled ? 'On' : 'Off'}
          </span>
        )}
      </div>
      <ErrorNote>{error}</ErrorNote>
      {body}
    </Card>
  )
}
