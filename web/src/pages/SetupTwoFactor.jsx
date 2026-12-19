import { useState } from 'react'
import { api } from '../api.js'
import { useAuth } from '../App.jsx'
import { Button, ErrorNote } from '../components/ui.jsx'
import { TwoFactorCard } from '../components/Security.jsx'

// SetupTwoFactor is all a person sees while their team requires two-factor
// login and they have none.
export default function SetupTwoFactor() {
  const { user, setUser } = useAuth()
  const [error, setError] = useState('')

  const proceed = async () => {
    setError('')
    try {
      const me = await api.me()
      if (me.must_2fa) setError('Two-factor login is not on yet. Finish setting up one of the methods above.')
      else setUser(me)
    } catch (err) {
      setError(err.message)
    }
  }
  const logout = async () => {
    await api.logout().catch(() => {})
    setUser(null)
  }

  return (
    <div className="mx-auto max-w-3xl space-y-5 px-4 py-10">
      <div className="flex items-center gap-2 text-xl font-semibold tracking-tight">
        <span className="flex h-9 w-9 items-center justify-center rounded-lg bg-indigo-600 text-white">K</span>
        Keel
        <button onClick={logout} className="ml-auto rounded-md px-2 py-1 text-sm font-normal text-slate-600 hover:bg-slate-100">
          Log out
        </button>
      </div>
      <div>
        <h1 className="text-2xl font-semibold tracking-tight">Set up two-factor login</h1>
        <p className="mt-1 text-sm text-slate-600">
          {user.team ? `${user.team}'s team` : 'Your team'} requires two-factor login. Turn on one method below, save your
          recovery codes, then continue.
        </p>
      </div>
      <TwoFactorCard />
      <ErrorNote>{error}</ErrorNote>
      <Button onClick={proceed}>Continue to Keel</Button>
    </div>
  )
}
