import { useEffect, useState } from 'react'
import { api } from '../api.js'
import { useAuth } from '../App.jsx'
import { Button, Card, ErrorNote, Field, Spinner } from '../components/ui.jsx'
import { getPasskey } from '../webauthn.js'

export default function AuthPage() {
  const { setUser } = useAuth()
  const [status, setStatus] = useState(null)
  const [mode, setMode] = useState('login')
  const [email, setEmail] = useState('')
  const [password, setPassword] = useState('')
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const [methods, setMethods] = useState(null) // the password was right; a second step is needed

  useEffect(() => {
    api
      .authStatus()
      .then((s) => {
        setStatus(s)
        if (s.needs_setup) setMode('signup')
        if (s.pending_2fa?.length) setMethods(s.pending_2fa)
      })
      .catch(() => setStatus({ signup_open: false, needs_setup: false }))
  }, [])

  const submit = async (e) => {
    e.preventDefault()
    setError('')
    setBusy(true)
    try {
      const res = mode === 'signup' ? await api.signup(email, password) : await api.login(email, password)
      if (res.two_factor) {
        setMethods(res.two_factor)
        setPassword('')
      } else {
        setUser(res)
      }
    } catch (err) {
      setError(err.message)
    } finally {
      setBusy(false)
    }
  }

  if (!status) {
    return (
      <div className="flex min-h-screen items-center justify-center">
        <Spinner />
      </div>
    )
  }

  if (methods) {
    return (
      <Shell>
        <SecondStep
          methods={methods}
          onDone={setUser}
          onRestart={() => {
            api.logout().catch(() => {})
            setMethods(null)
          }}
        />
      </Shell>
    )
  }

  const isSignup = mode === 'signup'
  return (
    <div className="flex min-h-screen items-center justify-center px-4">
      <div className="w-full max-w-sm">
        <div className="mb-6 flex items-center justify-center gap-2 text-xl font-semibold tracking-tight">
          <span className="flex h-9 w-9 items-center justify-center rounded-lg bg-indigo-600 text-white">K</span>
          Keel
        </div>
        <Card className="p-6">
          <h1 className="text-lg font-semibold">
            {status.needs_setup ? 'Create the owner account' : isSignup ? 'Create an account' : 'Log in'}
          </h1>
          {status.needs_setup && (
            <p className="mt-1 text-sm text-slate-500">This is a fresh panel. The first account you create becomes its owner.</p>
          )}
          <form onSubmit={submit} className="mt-5 space-y-4">
            <Field label="Email" type="email" autoComplete="email" required value={email} onChange={(e) => setEmail(e.target.value)} />
            <Field
              label="Password"
              type="password"
              autoComplete={isSignup ? 'new-password' : 'current-password'}
              minLength={isSignup ? 8 : undefined}
              required
              value={password}
              onChange={(e) => setPassword(e.target.value)}
            />
            <ErrorNote>{error}</ErrorNote>
            <Button type="submit" disabled={busy} className="w-full">
              {busy && <Spinner />}
              {isSignup ? 'Create account' : 'Log in'}
            </Button>
          </form>
        </Card>
        {status.signup_open && !status.needs_setup && (
          <p className="mt-4 text-center text-sm text-slate-500">
            {isSignup ? 'Already have an account? ' : 'New here? '}
            <button className="font-medium text-indigo-600 hover:underline" onClick={() => setMode(isSignup ? 'login' : 'signup')}>
              {isSignup ? 'Log in' : 'Create an account'}
            </button>
          </p>
        )}
      </div>
    </div>
  )
}

function Shell({ children }) {
  return (
    <div className="flex min-h-screen items-center justify-center px-4">
      <div className="w-full max-w-sm">
        <div className="mb-6 flex items-center justify-center gap-2 text-xl font-semibold tracking-tight">
          <span className="flex h-9 w-9 items-center justify-center rounded-lg bg-indigo-600 text-white">K</span>
          Keel
        </div>
        {children}
      </div>
    </div>
  )
}

const methodText = {
  passkey: { title: 'Passkey' },
  totp: { title: 'Code from your authenticator app', label: '6-digit code', hint: '123456', mode: 'numeric' },
  email: { title: 'Code sent to your email', label: 'Code from the email', hint: '123456', mode: 'numeric' },
  recovery: { title: 'Recovery code', label: 'One of your recovery codes', hint: 'abcde-fghjk', mode: 'text' },
}

// SecondStep finishes a login with one of the user's second factors.
function SecondStep({ methods, onDone, onRestart }) {
  const [method, setMethod] = useState(methods[0])
  const [code, setCode] = useState('')
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const [sentTo, setSentTo] = useState('')
  const text = methodText[method]

  const usePasskey = async () => {
    setError('')
    setBusy(true)
    try {
      const options = await api.beginPasskeyLogin()
      onDone(await api.secondFactor('passkey', '', await getPasskey(options)))
    } catch (err) {
      setError(err.message)
      if (/log in again|expired/.test(err.message)) setTimeout(onRestart, 1500)
    } finally {
      setBusy(false)
    }
  }

  const sendEmail = async () => {
    setError('')
    setBusy(true)
    try {
      setSentTo((await api.sendLoginEmail()).sent_to)
    } catch (err) {
      setError(err.message)
      if (/log in again/.test(err.message)) setTimeout(onRestart, 1500)
    } finally {
      setBusy(false)
    }
  }

  const submit = async (e) => {
    e.preventDefault()
    setError('')
    setBusy(true)
    try {
      onDone(await api.secondFactor(method, code))
    } catch (err) {
      setError(err.message)
      setCode('')
      if (/log in again|expired/.test(err.message)) setTimeout(onRestart, 1500)
    } finally {
      setBusy(false)
    }
  }

  return (
    <Card className="p-6">
      <h1 className="text-lg font-semibold">Two-factor login</h1>
      <p className="mt-1 text-sm text-slate-500">{method === 'email' && sentTo ? `We sent a code to ${sentTo}.` : text.title}</p>
      {method === 'passkey' ? (
        <div className="mt-5 space-y-4">
          <p className="text-sm text-slate-700">Use the passkey you added to Keel: your device asks for your fingerprint, face or PIN.</p>
          <ErrorNote>{error}</ErrorNote>
          <Button onClick={usePasskey} disabled={busy} className="w-full">
            {busy && <Spinner />}
            Use a passkey
          </Button>
        </div>
      ) : method === 'email' && !sentTo ? (
        <div className="mt-5 space-y-4">
          <ErrorNote>{error}</ErrorNote>
          <Button onClick={sendEmail} disabled={busy} className="w-full">
            {busy && <Spinner />}
            Email me a code
          </Button>
        </div>
      ) : (
        <form onSubmit={submit} className="mt-5 space-y-4">
          <Field
            label={text.label}
            autoComplete="one-time-code"
            inputMode={text.mode}
            autoFocus
            required
            placeholder={text.hint}
            value={code}
            onChange={(e) => setCode(e.target.value)}
          />
          <ErrorNote>{error}</ErrorNote>
          <Button type="submit" disabled={busy} className="w-full">
            {busy && <Spinner />}
            Continue
          </Button>
          {method === 'email' && (
            <button type="button" className="block w-full text-center text-sm text-slate-500 hover:underline" onClick={sendEmail}>
              Send a new code
            </button>
          )}
        </form>
      )}
      <div className="mt-4 space-y-1 text-center text-sm">
        {methods
          .filter((m) => m !== method)
          .map((m) => (
            <button
              key={m}
              className="block w-full text-indigo-600 hover:underline"
              onClick={() => {
                setMethod(m)
                setCode('')
                setError('')
              }}
            >
              Use {m === 'passkey' ? 'a passkey' : methodText[m].title.toLowerCase()} instead
            </button>
          ))}
        <button className="block w-full text-slate-500 hover:underline" onClick={onRestart}>
          Start over
        </button>
      </div>
    </Card>
  )
}
