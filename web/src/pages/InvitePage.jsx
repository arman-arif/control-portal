import { useEffect, useState } from 'react'
import { useNavigate, useParams } from 'react-router-dom'
import { api } from '../api.js'
import { useAuth } from '../App.jsx'
import { Button, Card, ErrorNote, Field, Spinner } from '../components/ui.jsx'
import { roleHelp } from '../components/Team.jsx'

// InvitePage lets an invited person set their password and join the team.
export default function InvitePage() {
  const { token } = useParams()
  const { user, setUser } = useAuth()
  const navigate = useNavigate()
  const [invite, setInvite] = useState(null)
  const [error, setError] = useState('')
  const [password, setPassword] = useState('')
  const [busy, setBusy] = useState(false)

  useEffect(() => {
    api.invite(token).then(setInvite, (err) => setError(err.message))
  }, [token])

  const accept = async (e) => {
    e.preventDefault()
    setError('')
    setBusy(true)
    try {
      await api.acceptInvite(token, password)
      setUser(await api.me())
      navigate('/servers', { replace: true })
    } catch (err) {
      setError(err.message)
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="flex min-h-screen items-center justify-center px-4">
      <div className="w-full max-w-sm">
        <div className="mb-6 flex items-center justify-center gap-2 text-xl font-semibold tracking-tight">
          <span className="flex h-9 w-9 items-center justify-center rounded-lg bg-indigo-600 text-white">K</span>
          Keel
        </div>
        <Card className="p-6">
          {!invite && !error && <Spinner />}
          {!invite && error && (
            <>
              <h1 className="text-lg font-semibold">Invite not found</h1>
              <ErrorNote>{error}</ErrorNote>
            </>
          )}
          {invite && user && (
            <>
              <h1 className="text-lg font-semibold">You're logged in</h1>
              <p className="mt-2 text-sm text-slate-600">
                This invite is for {invite.email}. Log out of {user.email} first, then open the link again.
              </p>
            </>
          )}
          {invite && !user && (
            <>
              <h1 className="text-lg font-semibold">Join {invite.team}'s team</h1>
              <p className="mt-1 text-sm text-slate-500">
                As <span className="font-medium text-slate-700">{invite.role}</span>: {roleHelp[invite.role]}
              </p>
              <form onSubmit={accept} className="mt-5 space-y-4">
                <Field label="Email" type="email" value={invite.email} readOnly disabled />
                <Field
                  label="Choose a password"
                  type="password"
                  autoComplete="new-password"
                  minLength={8}
                  maxLength={72}
                  required
                  autoFocus
                  value={password}
                  onChange={(e) => setPassword(e.target.value)}
                />
                <ErrorNote>{error}</ErrorNote>
                <Button type="submit" disabled={busy} className="w-full">
                  {busy && <Spinner />}
                  Join the team
                </Button>
              </form>
            </>
          )}
        </Card>
      </div>
    </div>
  )
}
