import { useCallback, useEffect, useRef, useState } from 'react'
import { api } from '../api.js'
import { Button, Card, ErrorNote, Spinner } from './ui.jsx'
import { formatBytes } from '../format.js'

// Text files up to this size open in the browser; bigger ones download.
const maxEdit = 1 << 20

let uploadSeq = 0

function joinPath(dir, name) {
  return dir === '/' ? `/${name}` : `${dir}/${name}`
}

function parentOf(p) {
  const i = p.lastIndexOf('/')
  return i <= 0 ? '/' : p.slice(0, i)
}

function baseName(p) {
  return p.slice(p.lastIndexOf('/') + 1)
}

// A new name typed by the user: a plain name stays in the folder, a path
// starting with / is taken as it is.
function targetPath(dir, typed) {
  const t = typed.trim()
  return t.startsWith('/') ? t : joinPath(dir, t)
}

function Breadcrumbs({ base, path, onOpen }) {
  const rel = path === base ? '' : path.slice(base === '/' ? 1 : base.length + 1)
  const parts = rel ? rel.split('/') : []
  return (
    <nav className="flex flex-wrap items-center gap-1 font-mono text-sm" aria-label="Folder">
      <button className="text-indigo-600 hover:underline" onClick={() => onOpen(base)}>
        {base}
      </button>
      {parts.map((part, i) => {
        const p = joinPath(base, parts.slice(0, i + 1).join('/'))
        return (
          <span key={p} className="flex items-center gap-1">
            {(i > 0 || base !== '/') && <span className="text-slate-400">/</span>}
            {i === parts.length - 1 ? (
              <span className="text-slate-900">{part}</span>
            ) : (
              <button className="text-indigo-600 hover:underline" onClick={() => onOpen(p)}>
                {part}
              </button>
            )}
          </span>
        )
      })}
    </nav>
  )
}

function Editor({ file, busy, onSave, onClose }) {
  const [text, setText] = useState(file.content)
  const changed = text !== file.content || file.isNew
  return (
    <div className="space-y-3">
      <div className="flex flex-wrap items-center gap-2">
        <code className="font-mono text-sm break-all">{file.path}</code>
        {changed && <span className="text-xs text-amber-700">{file.isNew ? 'new file' : 'unsaved changes'}</span>}
        <div className="ml-auto flex gap-2">
          <Button disabled={busy || !changed} onClick={() => onSave(text)}>
            {busy ? 'Saving…' : 'Save'}
          </Button>
          <Button
            variant="secondary"
            onClick={() => (!changed || confirm('Close without saving your changes?')) && onClose()}
          >
            Close
          </Button>
        </div>
      </div>
      <textarea
        aria-label={`Contents of ${file.path}`}
        className="block h-[32rem] w-full rounded-md border border-slate-300 bg-slate-900 px-3 py-2 font-mono text-xs text-slate-100 shadow-sm"
        spellCheck={false}
        value={text}
        onChange={(e) => setText(e.target.value)}
        onKeyDown={(e) => {
          if ((e.ctrlKey || e.metaKey) && e.key === 's') {
            e.preventDefault()
            if (changed && !busy) onSave(text)
          }
        }}
      />
    </div>
  )
}

// FileManager browses one scope: a site's home as its user ({ siteId }) or
// the whole server as root ({ root: true }).
export function FileManager({ serverId, scope, online }) {
  const query = scope.siteId ? `site_id=${scope.siteId}` : 'root=1'
  const [listing, setListing] = useState(null)
  const [path, setPath] = useState(null)
  const [error, setError] = useState('')
  const [loading, setLoading] = useState(false)
  const [busy, setBusy] = useState(false)
  const [editing, setEditing] = useState(null)
  const [uploads, setUploads] = useState([])
  const fileInput = useRef(null)

  const load = useCallback(
    async (p) => {
      setLoading(true)
      setError('')
      try {
        const res = await api.listFiles(serverId, query, p)
        setListing(res)
        setPath(res.path)
        return true
      } catch (err) {
        setError(err.message)
        return false
      } finally {
        setLoading(false)
      }
    },
    [serverId, query],
  )

  useEffect(() => {
    setListing(null)
    setEditing(null)
    if (online) load(null)
  }, [load, online])

  // run carries out a change and reloads the folder.
  const run = async (fn) => {
    setBusy(true)
    setError('')
    try {
      await fn()
      return true
    } catch (err) {
      setError(err.message)
      return false
    } finally {
      setBusy(false)
      if (path) load(path)
    }
  }

  const openFile = async (p, size) => {
    if (size > maxEdit) {
      window.location.href = api.downloadURL(serverId, query, p)
      return
    }
    setError('')
    try {
      const res = await api.readFile(serverId, query, p)
      setEditing({ path: p, content: res.content })
    } catch (err) {
      setError(err.message)
    }
  }

  const openEntry = async (e) => {
    const p = joinPath(path, e.name)
    if (e.type === 'dir') return load(p)
    if (e.type === 'link') {
      // A link may point at a folder or a file: try the folder first.
      try {
        const res = await api.listFiles(serverId, query, p)
        setListing(res)
        setPath(res.path)
        return
      } catch {
        return openFile(p, 0)
      }
    }
    if (e.type === 'file') return openFile(p, e.size)
  }

  const save = async (text) => {
    setBusy(true)
    setError('')
    try {
      await api.saveFile(serverId, query, editing.path, text, !!editing.isNew)
      setEditing({ path: editing.path, content: text })
    } catch (err) {
      setError(err.message)
    } finally {
      setBusy(false)
    }
  }

  const upload = async (files) => {
    for (const file of files) {
      const target = joinPath(path, file.name)
      const id = ++uploadSeq
      setUploads((u) => [...u, { id, name: file.name, loaded: 0, total: file.size, error: '' }])
      const update = (patch) => setUploads((u) => u.map((x) => (x.id === id ? { ...x, ...patch } : x)))
      const send = (overwrite) =>
        api.uploadFile(serverId, query, target, file, overwrite, (loaded) => update({ loaded }))
      try {
        try {
          await send(false)
        } catch (err) {
          if (err.status === 422 && /already exists/.test(err.message) && confirm(`${file.name} already exists here. Replace it?`)) {
            await send(true)
          } else {
            throw err
          }
        }
        setUploads((u) => u.filter((x) => x.id !== id))
      } catch (err) {
        update({ error: err.message })
      }
    }
    load(path)
  }

  if (!online) return <p className="text-sm text-slate-500">The server is offline.</p>
  if (editing) {
    return (
      <Card className="space-y-3 p-5">
        <ErrorNote>{error}</ErrorNote>
        <Editor key={editing.path} file={editing} busy={busy} onSave={save}
          onClose={() => {
            setEditing(null)
            load(path)
          }}
        />
      </Card>
    )
  }
  if (!listing) return error ? <ErrorNote>{error}</ErrorNote> : <Spinner />

  const entries = listing.entries ?? []
  return (
    <Card className="space-y-4 p-5">
      <div className="flex flex-wrap items-center gap-2">
        <Breadcrumbs base={listing.base} path={path} onOpen={load} />
        <div className="ml-auto flex flex-wrap gap-2">
          <Button
            variant="secondary"
            disabled={busy}
            onClick={() => {
              const name = prompt('New folder name')
              if (name?.trim()) run(() => api.fileOp(serverId, query, { op: 'mkdir', path: targetPath(path, name) }))
            }}
          >
            New folder
          </Button>
          <Button
            variant="secondary"
            disabled={busy}
            onClick={() => {
              const name = prompt('New file name')
              if (name?.trim()) setEditing({ path: targetPath(path, name), content: '', isNew: true })
            }}
          >
            New file
          </Button>
          <Button variant="secondary" disabled={busy} onClick={() => fileInput.current?.click()}>
            Upload
          </Button>
          <input
            ref={fileInput}
            type="file"
            multiple
            className="hidden"
            onChange={(e) => {
              const files = [...e.target.files]
              e.target.value = ''
              upload(files)
            }}
          />
          <Button variant="secondary" disabled={loading} onClick={() => load(path)}>
            {loading ? 'Loading…' : 'Reload'}
          </Button>
        </div>
      </div>
      <ErrorNote>{error}</ErrorNote>
      {uploads.length > 0 && (
        <ul className="space-y-1 text-sm">
          {uploads.map((u) => (
            <li key={u.id} className="flex items-center gap-3">
              <span className="font-mono">{u.name}</span>
              {u.error ? (
                <>
                  <span className="text-red-600">{u.error}</span>
                  <button className="text-slate-500 hover:underline" onClick={() => setUploads((x) => x.filter((y) => y.id !== u.id))}>
                    dismiss
                  </button>
                </>
              ) : (
                <span className="text-slate-500">
                  {formatBytes(u.loaded)} of {formatBytes(u.total)}
                </span>
              )}
            </li>
          ))}
        </ul>
      )}
      {listing.truncated && <p className="text-sm text-amber-700">This folder has more than 5000 entries; only the first 5000 are shown.</p>}
      <div className="overflow-x-auto">
        <table className="w-full text-sm">
          <thead className="text-left text-xs text-slate-500">
            <tr>
              <th className="py-2 pr-3 font-medium">Name</th>
              <th className="py-2 pr-3 text-right font-medium">Size</th>
              <th className="py-2 pr-3 font-medium">Mode</th>
              <th className="py-2 pr-3 font-medium">Owner</th>
              <th className="py-2 pr-3 font-medium">Modified</th>
              <th />
            </tr>
          </thead>
          <tbody className="divide-y divide-slate-100">
            {path !== listing.base && (
              <tr>
                <td className="py-1.5 pr-3" colSpan={6}>
                  <button className="font-mono text-indigo-600 hover:underline" onClick={() => load(parentOf(path))}>
                    ..
                  </button>
                </td>
              </tr>
            )}
            {entries.length === 0 && (
              <tr>
                <td className="py-3 text-slate-500" colSpan={6}>
                  This folder is empty.
                </td>
              </tr>
            )}
            {entries.map((e) => {
              const p = joinPath(path, e.name)
              return (
                <tr key={e.name} className="align-middle">
                  <td className="py-1.5 pr-3">
                    {e.type === 'other' ? (
                      <span className="font-mono text-slate-500">{e.name}</span>
                    ) : (
                      <button
                        className={`text-left font-mono hover:underline ${e.type === 'dir' ? 'font-medium text-indigo-700' : 'text-slate-900'}`}
                        onClick={() => openEntry(e)}
                      >
                        {e.name}
                        {e.type === 'dir' && '/'}
                      </button>
                    )}
                    {e.type === 'link' && <span className="ml-1 font-mono text-xs text-slate-500">→ {e.target}</span>}
                  </td>
                  <td className="py-1.5 pr-3 text-right whitespace-nowrap text-slate-600">{e.type === 'file' ? formatBytes(e.size) : ''}</td>
                  <td className="py-1.5 pr-3 font-mono text-xs text-slate-600">{e.mode}</td>
                  <td className="py-1.5 pr-3 text-slate-600">{e.owner}</td>
                  <td className="py-1.5 pr-3 whitespace-nowrap text-slate-600">{new Date(e.mtime * 1000).toLocaleString()}</td>
                  <td className="py-1.5 text-right whitespace-nowrap">
                    <span className="inline-flex gap-3 text-xs">
                      {e.type === 'file' && (
                        <a className="text-indigo-600 hover:underline" href={api.downloadURL(serverId, query, p)} download>
                          Download
                        </a>
                      )}
                      <button
                        className="text-indigo-600 hover:underline disabled:text-slate-400"
                        disabled={busy}
                        onClick={() => {
                          const to = prompt(`Rename or move ${e.name} to`, e.name)
                          if (to?.trim() && to.trim() !== e.name) run(() => api.fileOp(serverId, query, { op: 'rename', path: p, to: targetPath(path, to) }))
                        }}
                      >
                        Rename
                      </button>
                      {e.type !== 'link' && (
                        <button
                          className="text-indigo-600 hover:underline disabled:text-slate-400"
                          disabled={busy}
                          onClick={() => {
                            const mode = prompt(`Permissions for ${e.name} (octal, such as 644 or 755)`, e.mode.replace(/^0(?=\d{3})/, ''))
                            if (mode?.trim()) run(() => api.fileOp(serverId, query, { op: 'chmod', path: p, mode: mode.trim() }))
                          }}
                        >
                          Permissions
                        </button>
                      )}
                      <button
                        className="text-red-600 hover:underline disabled:text-red-300"
                        disabled={busy}
                        onClick={() =>
                          confirm(e.type === 'dir' ? `Delete the folder ${e.name} and everything in it?` : `Delete ${e.name}?`) &&
                          run(() => api.fileOp(serverId, query, { op: 'delete', path: p }))
                        }
                      >
                        Delete
                      </button>
                    </span>
                  </td>
                </tr>
              )
            })}
          </tbody>
        </table>
      </div>
    </Card>
  )
}

// ServerFilesCard picks what to browse on a server: one of its sites, as
// the site's user, or the whole server as root when root tools are on.
export function ServerFilesCard({ server }) {
  const [sites, setSites] = useState(null)
  const [choice, setChoice] = useState('')
  useEffect(() => {
    api
      .sites(server.id)
      .then((list) => setSites(list.filter((s) => s.status !== 'deleting' && s.status !== 'creating')))
      .catch(() => setSites([]))
  }, [server.id])
  useEffect(() => {
    if (choice || !sites) return
    if (sites.length > 0) setChoice(`site:${sites[0].id}`)
    else if (server.root_tools) setChoice('root')
  }, [sites, choice, server.root_tools])

  if (!sites) return <Spinner />
  const scope = choice === 'root' ? { root: true } : choice ? { siteId: Number(choice.slice(5)) } : null
  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-center gap-3">
        <label className="text-sm font-medium text-slate-700" htmlFor="files-scope">
          Browse
        </label>
        <select
          id="files-scope"
          className="rounded-md border border-slate-300 px-3 py-2 text-sm shadow-sm"
          value={choice}
          onChange={(e) => setChoice(e.target.value)}
        >
          {!choice && <option value="">Choose…</option>}
          {sites.map((s) => (
            <option key={s.id} value={`site:${s.id}`}>
              {s.domain} (as {s.system_user})
            </option>
          ))}
          <option value="root" disabled={!server.root_tools}>
            Whole server (as root){server.root_tools ? '' : ': needs root tools'}
          </option>
        </select>
      </div>
      <p className="text-sm text-slate-500">
        A site's files are reached as the site's own user, inside its home folder. The whole server, as root, needs root tools,
        turned on in the Overview.
      </p>
      {scope ? (
        <FileManager key={choice} serverId={server.id} scope={scope} online={server.online} />
      ) : (
        <p className="text-sm text-slate-500">This server has no sites yet.</p>
      )}
    </div>
  )
}
