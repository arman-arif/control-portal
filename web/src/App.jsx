import { createContext, useContext, useEffect, useState } from 'react'
import { Navigate, Route, Routes } from 'react-router-dom'
import { api } from './api.js'
import Layout from './components/Layout.jsx'
import { Spinner } from './components/ui.jsx'
import AuthPage from './pages/AuthPage.jsx'
import Servers from './pages/Servers.jsx'
import AddServer from './pages/AddServer.jsx'
import ServerDetail from './pages/ServerDetail.jsx'
import SiteDetail from './pages/SiteDetail.jsx'
import DatabaseBrowser from './pages/DatabaseBrowser.jsx'
import Settings from './pages/Settings.jsx'
import InvitePage from './pages/InvitePage.jsx'
import SetupTwoFactor from './pages/SetupTwoFactor.jsx'

const AuthContext = createContext(null)
export const useAuth = () => useContext(AuthContext)

// Roles, each able to do what the ones before it can.
const roleRank = { viewer: 0, developer: 1, admin: 2, owner: 3 }
// can reports whether the user's role is at least role.
export const can = (user, role) => (roleRank[user?.role] ?? -1) >= roleRank[role]

export default function App() {
  const [user, setUser] = useState(undefined) // undefined while loading, null when logged out

  useEffect(() => {
    api.me().then(setUser).catch(() => setUser(null))
    const onLoggedOut = () => setUser(null)
    window.addEventListener('keel:logged-out', onLoggedOut)
    return () => window.removeEventListener('keel:logged-out', onLoggedOut)
  }, [])

  if (user === undefined) {
    return (
      <div className="flex min-h-screen items-center justify-center">
        <Spinner />
      </div>
    )
  }

  return (
    <AuthContext.Provider value={{ user, setUser }}>
      <Routes>
        <Route path="/invite/:token" element={<InvitePage />} />
        {user?.must_2fa ? (
          <Route path="*" element={<SetupTwoFactor />} />
        ) : user ? (
          <Route element={<Layout />}>
            <Route path="/" element={<Navigate to="/servers" replace />} />
            <Route path="/servers" element={<Servers />} />
            <Route path="/servers/new" element={<AddServer />} />
            <Route path="/servers/:id" element={<ServerDetail />} />
            <Route path="/sites/:id" element={<SiteDetail />} />
            <Route path="/databases/:id" element={<DatabaseBrowser />} />
            <Route path="/settings" element={<Settings />} />
            <Route path="*" element={<Navigate to="/servers" replace />} />
          </Route>
        ) : (
          <Route path="*" element={<AuthPage />} />
        )}
      </Routes>
    </AuthContext.Provider>
  )
}
