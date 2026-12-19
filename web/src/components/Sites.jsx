// The sites on a server: the list and the form for a new one.
import { useState } from 'react'
import { Link, useNavigate } from 'react-router-dom'
import { api } from '../api.js'
import { usePolling } from '../usePolling.js'
import { Button, Card, ErrorNote, Field, Spinner } from './ui.jsx'
import { installNames } from './Jobs.jsx'

const statusStyles = {
  creating: 'bg-indigo-50 text-indigo-700',
  updating: 'bg-indigo-50 text-indigo-700',
  deleting: 'bg-amber-50 text-amber-700',
  active: 'bg-emerald-50 text-emerald-700',
  failed: 'bg-red-50 text-red-700',
}

export const sitePending = (status) => status === 'creating' || status === 'updating' || status === 'deleting'

export function SiteStatus({ status }) {
  return (
    <span className={`inline-flex items-center gap-1.5 rounded-full px-2 py-0.5 text-xs font-medium ${statusStyles[status] || ''}`}>
      {sitePending(status) && <span className="h-1.5 w-1.5 animate-pulse rounded-full bg-current" />}
      {status}
    </span>
  )
}

// The kinds of site, as protocol.SiteTypes. An app is a process of the site's
// user that Nginx passes requests to.
export const siteTypes = [
  { id: 'php', label: 'PHP', hint: 'The site gets its own system user, a PHP-FPM pool and an Nginx config.' },
  { id: 'static', label: 'Static', hint: 'Files only, served by Nginx: plain HTML, or the build of a front-end app.' },
  { id: 'node', label: 'Node.js', hint: 'Nginx passes requests to your app, which listens on a port Keel picks for it.' },
  { id: 'python', label: 'Python', hint: 'Nginx passes requests to your app, which listens on a port Keel picks for it.' },
]
// What each one-click install needs and does, shown under the form.
const installNotes = {
  wordpress: {
    database: true,
    text: 'Keel downloads the latest WordPress from wordpress.org, makes a database and a database user for it, and writes wp-config.php. When the site is ready, open it right away to pick the language and make the admin account: until you do, anyone who finds the site can.',
  },
  laravel: {
    database: true,
    composer: true,
    text: 'Keel runs composer create-project laravel/laravel, makes a database and a database user, points .env at them with APP_ENV=production, and runs the migrations. This takes a few minutes.',
  },
  symfony: {
    composer: true,
    text: 'Keel runs composer create-project symfony/skeleton and sets APP_ENV=prod in .env.local. This takes a few minutes. A new Symfony project has no pages, so the site answers 404 until you add a route.',
  },
  codeigniter: {
    composer: true,
    text: 'Keel runs composer create-project codeigniter4/appstarter and writes .env for production with the site address. This takes a few minutes.',
  },
  nextjs: {
    type: 'node',
    supervisor: true,
    text: 'Keel runs create-next-app with its defaults, builds the project and starts it. This takes a few minutes.',
  },
  nestjs: {
    type: 'node',
    supervisor: true,
    text: 'Keel runs the Nest CLI to make a new project, installs its packages, builds it and starts it. This takes a few minutes.',
  },
  nuxt: {
    type: 'node',
    supervisor: true,
    text: "Keel makes a project from Nuxt's minimal template, builds it and starts it. This takes a few minutes.",
  },
  django: {
    type: 'python',
    supervisor: true,
    text: "Keel installs Django and gunicorn into the site's environment, makes a project named config with DEBUG off and this domain allowed, runs the migrations (SQLite) and collects static files into public/static, which Nginx serves.",
  },
  flask: {
    type: 'python',
    supervisor: true,
    text: "Keel writes a small app.py and requirements.txt, installs Flask and gunicorn into the site's environment and starts the app.",
  },
  fastapi: {
    type: 'python',
    supervisor: true,
    text: "Keel writes a small main.py and requirements.txt, installs FastAPI and uvicorn into the site's environment and starts the app.",
  },
  html: { type: 'static', text: 'Keel writes index.html, 404.html and style.css to start from.' },
}
const installsFor = (type) => Object.keys(installNotes).filter((id) => (installNotes[id].type ?? 'php') === type)

export const isApp = (type) => type === 'node' || type === 'python'
export const siteTypeLabel = (site) =>
  site.type === 'php' ? `PHP ${site.php_version}` : (siteTypes.find((t) => t.id === site.type)?.label ?? site.type)

// Splits what a person typed into separate names, like protocol.ParseAliases.
export const parseNames = (text) => [...new Set(text.toLowerCase().split(/[\s,]+/).filter(Boolean))]

export function SitesCard({ serverId, online, inventory }) {
  const { data: sites, error, refresh } = usePolling(() => api.sites(serverId), 3000, serverId)
  const [adding, setAdding] = useState(false)

  return (
    <div className="space-y-4">
      <Card>
        <div className="flex items-center border-b border-slate-100 px-5 py-3">
          <h2 className="font-medium">Sites</h2>
          {!adding && (
            <Button className="ml-auto px-2.5 py-1 text-xs" onClick={() => setAdding(true)}>
              New site
            </Button>
          )}
        </div>
        {adding && <NewSiteForm serverId={serverId} online={online} inventory={inventory} onCancel={() => setAdding(false)} onCreated={refresh} />}
        {error && (
          <div className="px-5 pt-3">
            <ErrorNote>{error.message}</ErrorNote>
          </div>
        )}
        {!sites ? (
          <div className="px-5 py-6">
            <Spinner />
          </div>
        ) : sites.length === 0 ? (
          <p className="px-5 py-6 text-sm text-slate-500">No sites on this server yet.</p>
        ) : (
          <ul className="divide-y divide-slate-100">
            {sites.map((s) => (
              <li key={s.id}>
                <Link to={`/sites/${s.id}`} className="flex flex-wrap items-center gap-x-4 gap-y-1 px-5 py-3 hover:bg-slate-50">
                  <span className="font-medium">{s.domain}</span>
                  {s.aliases.length > 0 && <span className="text-xs text-slate-500">+{s.aliases.length} more</span>}
                  <span className="text-sm text-slate-500">{siteTypeLabel(s)}</span>
                  {s.ssl && <span className="text-xs font-medium text-emerald-700">HTTPS</span>}
                  <span className="ml-auto">
                    <SiteStatus status={s.status} />
                  </span>
                </Link>
              </li>
            ))}
          </ul>
        )}
      </Card>
    </div>
  )
}

function NewSiteForm({ serverId, online, inventory, onCancel, onCreated }) {
  const navigate = useNavigate()
  const phpVersions = inventory?.php ?? []
  const [type, setType] = useState('php')
  const [install, setInstall] = useState('')
  const [domain, setDomain] = useState('')
  const [aliases, setAliases] = useState('')
  const [webDir, setWebDir] = useState('public')
  const [php, setPhp] = useState(phpVersions[phpVersions.length - 1] ?? '')
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const isPHP = type === 'php'
  const noDatabase = !!inventory && !inventory.mysql && !inventory.mariadb

  const missing = !inventory
    ? ''
    : !inventory.nginx
      ? 'Install Nginx from the Stack tab first.'
      : isPHP && phpVersions.length === 0
        ? 'Install a PHP version from the Stack tab first, or pick another type.'
        : installNotes[install]?.database && noDatabase
          ? `${installNames[install]} needs a database: install MySQL or MariaDB from the Stack tab first.`
          : installNotes[install]?.composer && !inventory.composer
            ? `${installNames[install]} is installed with Composer: install Composer from the Stack tab first.`
            : installNotes[install]?.supervisor && !inventory.supervisor
              ? 'Supervisor keeps the app running: install it from the Stack tab first.'
              : type === 'node' && !inventory.nodejs
                ? 'Install Node.js from the Stack tab first.'
                : type === 'python' && !inventory.python
                  ? 'Install Python from the Stack tab first.'
                  : ''

  // Each type starts from its usual web directory.
  const pickType = (next) => {
    setType(next)
    setInstall('')
    setWebDir(next === 'php' ? 'public' : '')
  }

  const submit = async (e) => {
    e.preventDefault()
    setError('')
    setBusy(true)
    try {
      const body = { domain: domain.trim(), type, aliases: parseNames(aliases), web_dir: webDir }
      if (isPHP) body.php_version = php
      if (install) body.install = install
      const res = await api.createSite(serverId, body)
      onCreated()
      navigate(`/sites/${res.site.id}`)
    } catch (err) {
      setError(err.message)
      setBusy(false)
    }
  }

  return (
    <form onSubmit={submit} className="space-y-4 border-b border-slate-100 px-5 py-4">
      {missing && <p className="rounded-md bg-amber-50 px-3 py-2 text-sm text-amber-800">{missing}</p>}
      <div className="grid gap-4 sm:grid-cols-2">
        <Field label="Domain" placeholder="example.com" value={domain} onChange={(e) => setDomain(e.target.value)} required autoFocus />
        <Field
          label="Aliases (optional)"
          placeholder="www.example.com"
          value={aliases}
          onChange={(e) => setAliases(e.target.value)}
        />
        <label className="block">
          <span className="mb-1 block text-sm font-medium text-slate-700">Type</span>
          <select
            className="block w-full rounded-md border border-slate-300 bg-white px-3 py-2 text-sm shadow-sm"
            value={type}
            onChange={(e) => pickType(e.target.value)}
          >
            {siteTypes.map((t) => (
              <option key={t.id} value={t.id}>
                {t.label}
              </option>
            ))}
          </select>
        </label>
        {isPHP && (
          <label className="block">
            <span className="mb-1 block text-sm font-medium text-slate-700">PHP version</span>
            <select
              className="block w-full rounded-md border border-slate-300 bg-white px-3 py-2 text-sm shadow-sm"
              value={php}
              onChange={(e) => setPhp(e.target.value)}
              required
            >
              {phpVersions.length === 0 && <option value="">None installed</option>}
              {phpVersions.map((v) => (
                <option key={v} value={v}>
                  PHP {v}
                </option>
              ))}
            </select>
          </label>
        )}
        {installsFor(type).length > 0 && (
          <label className="block">
            <span className="mb-1 block text-sm font-medium text-slate-700">Start with</span>
            <select
              className="block w-full rounded-md border border-slate-300 bg-white px-3 py-2 text-sm shadow-sm"
              value={install}
              onChange={(e) => setInstall(e.target.value)}
            >
              <option value="">An empty site</option>
              {installsFor(type).map((id) => (
                <option key={id} value={id}>
                  {installNames[id]}
                </option>
              ))}
            </select>
          </label>
        )}
        {!install && (
          <Field
            label={isApp(type) ? 'Web directory (optional)' : 'Web directory'}
            placeholder={isPHP ? 'public' : isApp(type) ? 'none' : 'the site folder'}
            value={webDir}
            onChange={(e) => setWebDir(e.target.value)}
          />
        )}
      </div>
      {install && <p className="rounded-md bg-indigo-50 px-3 py-2 text-xs text-indigo-800">{installNotes[install].text}</p>}
      <p className="text-xs text-slate-500">
        {siteTypes.find((t) => t.id === type).hint}{' '}
        {isApp(type)
          ? 'Files in the web directory, if you set one, are served by Nginx without asking the app.'
          : "The web directory is served from inside the site's folder; leave it empty to serve the folder itself."}
      </p>
      <ErrorNote>{error}</ErrorNote>
      <div className="flex gap-2">
        <Button type="submit" disabled={busy || !online || !!missing || (isPHP && !php)}>
          {busy && <Spinner />}
          Create site
        </Button>
        <Button type="button" variant="secondary" onClick={onCancel}>
          Cancel
        </Button>
        {!online && <span className="self-center text-sm text-slate-500">The server is offline.</span>}
      </div>
    </form>
  )
}
