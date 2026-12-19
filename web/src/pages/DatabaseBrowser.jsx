import { useCallback, useEffect, useState } from 'react'
import { Link, useParams, useSearchParams } from 'react-router-dom'
import { api } from '../api.js'
import { Button, Card, ErrorNote, Spinner } from '../components/ui.jsx'
import { formatBytes } from '../format.js'

function Value({ value, clipped }) {
  if (value === null) return <span className="text-slate-400 italic">NULL</span>
  const short = value.length > 120 ? `${value.slice(0, 120)}…` : value
  return (
    <span className="whitespace-pre" title={value.length > 120 || clipped ? value : undefined}>
      {short.replace(/\n/g, '↵')}
      {clipped && <span className="ml-1 text-xs text-amber-700">(cut)</span>}
    </span>
  )
}

// ResultTable shows rows with their column names; actions adds a last cell.
function ResultTable({ columns, rows, clipped = [], onSort, sort, actions }) {
  const isClipped = (r, c) => clipped.some(([cr, cc]) => cr === r && cc === c)
  return (
    <div className="overflow-x-auto rounded-md border border-slate-200">
      <table className="min-w-full font-mono text-xs">
        <thead className="bg-slate-50 text-left text-slate-600">
          <tr>
            {columns.map((c) => (
              <th key={c} className="border-b border-slate-200 px-2 py-1.5 font-medium whitespace-nowrap">
                {onSort ? (
                  <button className="hover:text-slate-900" onClick={() => onSort(c)}>
                    {c}
                    {sort?.order === c && (sort.desc ? ' ↓' : ' ↑')}
                  </button>
                ) : (
                  c
                )}
              </th>
            ))}
            {actions && <th className="border-b border-slate-200" />}
          </tr>
        </thead>
        <tbody className="divide-y divide-slate-100">
          {rows.length === 0 && (
            <tr>
              <td className="px-2 py-3 font-sans text-slate-500" colSpan={columns.length + 1}>
                No rows.
              </td>
            </tr>
          )}
          {rows.map((row, r) => (
            <tr key={r} className="hover:bg-slate-50">
              {row.map((v, c) => (
                <td key={c} className="max-w-xs overflow-hidden px-2 py-1 text-ellipsis">
                  <Value value={v} clipped={isClipped(r, c)} />
                </td>
              ))}
              {actions && <td className="px-2 py-1 text-right font-sans whitespace-nowrap">{actions(row, r)}</td>}
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  )
}

// RowEditor edits one row: its current values, or empty ones for a new row.
// Only fields that changed are sent.
function RowEditor({ columns, row, onSave, onCancel, busy }) {
  const initial = Object.fromEntries(columns.map((c, i) => [c.name, row ? row[i] : null]))
  const [values, setValues] = useState(initial)
  const [touched, setTouched] = useState({})
  const set = (name, v) => {
    setValues((x) => ({ ...x, [name]: v }))
    setTouched((x) => ({ ...x, [name]: true }))
  }
  const changes = Object.fromEntries(
    columns.filter((c) => c.editable && touched[c.name] && values[c.name] !== initial[c.name]).map((c) => [c.name, values[c.name]]),
  )
  return (
    <form
      className="space-y-3 rounded-md border border-indigo-200 bg-indigo-50/40 p-4"
      onSubmit={(e) => {
        e.preventDefault()
        onSave(changes)
      }}
    >
      <h3 className="text-sm font-medium">{row ? 'Edit row' : 'New row'}</h3>
      <div className="grid gap-3 sm:grid-cols-2">
        {columns.map((c) => {
          const v = values[c.name]
          const id = `col-${c.name}`
          return (
            <div key={c.name} className="space-y-1">
              <label htmlFor={id} className="flex flex-wrap items-baseline gap-2 text-sm">
                <span className="font-mono font-medium">{c.name}</span>
                <span className="font-mono text-xs text-slate-500">
                  {c.type}
                  {c.key === 'PRI' && ' · primary key'}
                  {c.extra && ` · ${c.extra}`}
                </span>
              </label>
              {c.editable ? (
                <div className="flex items-start gap-2">
                  <textarea
                    id={id}
                    rows={v && (v.length > 60 || v.includes('\n')) ? 4 : 1}
                    className="block w-full rounded-md border border-slate-300 px-2 py-1.5 font-mono text-xs shadow-sm disabled:bg-slate-100"
                    disabled={v === null}
                    placeholder={v === null ? 'NULL' : c.binary ? '0x…' : row ? '' : c.default != null ? `default: ${c.default}` : ''}
                    value={v ?? ''}
                    onChange={(e) => set(c.name, e.target.value)}
                  />
                  {c.nullable && (
                    <label className="flex items-center gap-1 pt-1.5 text-xs text-slate-600">
                      <input type="checkbox" checked={v === null} onChange={(e) => set(c.name, e.target.checked ? null : '')} />
                      NULL
                    </label>
                  )}
                </div>
              ) : (
                <p className="text-xs text-slate-500">Not editable here (generated or spatial).</p>
              )}
            </div>
          )
        })}
      </div>
      <p className="text-xs text-slate-500">
        {row ? 'Only the fields you change are saved.' : 'Fields you leave untouched get their default.'} Binary columns take 0x followed by hex digits.
      </p>
      <div className="flex gap-2">
        <Button type="submit" disabled={busy || (row && Object.keys(changes).length === 0)}>
          {busy ? 'Saving…' : row ? 'Save row' : 'Insert row'}
        </Button>
        <Button type="button" variant="secondary" onClick={onCancel}>
          Cancel
        </Button>
      </div>
    </form>
  )
}

function TableView({ databaseId, table }) {
  const [page, setPage] = useState(null)
  const [offset, setOffset] = useState(0)
  const [sort, setSort] = useState({ order: '', desc: false })
  const [error, setError] = useState('')
  const [editing, setEditing] = useState(null) // { row, index } or { row: null } for a new one
  const [busy, setBusy] = useState(false)

  const load = useCallback(async () => {
    setError('')
    try {
      setPage(await api.dbRows(databaseId, table, { offset, ...sort }))
    } catch (err) {
      setError(err.message)
    }
  }, [databaseId, table, offset, sort])
  useEffect(() => {
    load()
  }, [load])

  if (!page) return error ? <ErrorNote>{error}</ErrorNote> : <Spinner />
  const pk = page.primary_key ?? []
  const keyOf = (row) => Object.fromEntries(pk.map((name) => [name, row[page.columns.findIndex((c) => c.name === name)]]))
  const rowClipped = (r) => (page.clipped ?? []).some(([cr]) => cr === r)

  const change = async (body) => {
    setBusy(true)
    setError('')
    try {
      await api.dbChangeRow(databaseId, table, body)
      setEditing(null)
      await load()
    } catch (err) {
      setError(err.message)
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="space-y-3">
      <div className="flex flex-wrap items-center gap-2">
        <h2 className="font-mono font-medium">{table}</h2>
        <span className="text-xs text-slate-500">
          {pk.length ? `primary key: ${pk.join(', ')}` : 'no primary key: rows can only be changed with SQL'}
        </span>
        <div className="ml-auto flex gap-2">
          <Button variant="secondary" disabled={busy} onClick={() => setEditing({ row: null })}>
            Insert row
          </Button>
          <Button variant="secondary" onClick={load}>
            Reload
          </Button>
        </div>
      </div>
      <ErrorNote>{error}</ErrorNote>
      {editing && (
        <RowEditor
          key={editing.index ?? 'new'}
          columns={page.columns}
          row={editing.row}
          busy={busy}
          onCancel={() => setEditing(null)}
          onSave={(values) =>
            change(editing.row ? { op: 'update', key: keyOf(editing.row), values } : { op: 'insert', values })
          }
        />
      )}
      <ResultTable
        columns={page.columns.map((c) => c.name)}
        rows={page.rows}
        clipped={page.clipped ?? []}
        sort={sort}
        onSort={(c) => {
          setOffset(0)
          setSort((s) => ({ order: c, desc: s.order === c ? !s.desc : false }))
        }}
        actions={
          pk.length
            ? (row, r) => (
                <span className="inline-flex gap-3">
                  <button
                    className="text-indigo-600 hover:underline disabled:text-slate-400"
                    disabled={busy || rowClipped(r)}
                    title={rowClipped(r) ? 'A value is too long to edit here; use SQL' : undefined}
                    onClick={() => setEditing({ row, index: offset + r })}
                  >
                    Edit
                  </button>
                  <button
                    className="text-red-600 hover:underline disabled:text-red-300"
                    disabled={busy}
                    onClick={() => confirm('Delete this row?') && change({ op: 'delete', key: keyOf(row) })}
                  >
                    Delete
                  </button>
                </span>
              )
            : null
        }
      />
      <div className="flex items-center gap-3 text-sm">
        <Button variant="secondary" disabled={offset === 0} onClick={() => setOffset(Math.max(0, offset - page.page_size))}>
          Previous
        </Button>
        <span className="text-slate-500">
          Rows {page.rows.length ? offset + 1 : 0}–{offset + page.rows.length}
        </span>
        <Button variant="secondary" disabled={!page.more} onClick={() => setOffset(offset + page.page_size)}>
          Next
        </Button>
      </div>
      <details className="text-sm">
        <summary className="cursor-pointer text-slate-600">Structure</summary>
        <ResultTable
          columns={['column', 'type', 'null', 'key', 'default', 'extra']}
          rows={page.columns.map((c) => [c.name, c.type, c.nullable ? 'YES' : 'NO', c.key, c.default, c.extra])}
        />
      </details>
    </div>
  )
}

function SQLBox({ databaseId, database }) {
  const [sql, setSQL] = useState('')
  const [result, setResult] = useState(null)
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const run = async () => {
    if (!sql.trim() || busy) return
    setBusy(true)
    setError('')
    try {
      setResult(await api.dbRunSQL(databaseId, sql))
    } catch (err) {
      setResult(null)
      setError(err.message)
    } finally {
      setBusy(false)
    }
  }
  return (
    <div className="space-y-3">
      <p className="text-sm text-slate-500">
        Runs in <span className="font-mono">{database}</span> as the database server's root user, so it can change any database on
        this server. Statements run in order until one fails; each runs for at most 30 seconds, and results show at most 1000 rows.
      </p>
      <textarea
        aria-label="SQL"
        className="block h-40 w-full rounded-md border border-slate-300 bg-slate-900 px-3 py-2 font-mono text-xs text-slate-100 shadow-sm"
        spellCheck={false}
        placeholder="SELECT * FROM users LIMIT 10;"
        value={sql}
        onChange={(e) => setSQL(e.target.value)}
        onKeyDown={(e) => {
          if ((e.ctrlKey || e.metaKey) && e.key === 'Enter') {
            e.preventDefault()
            run()
          }
        }}
      />
      <div className="flex items-center gap-3">
        <Button disabled={busy || !sql.trim()} onClick={run}>
          {busy ? 'Running…' : 'Run'}
        </Button>
        <span className="text-xs text-slate-500">Ctrl+Enter</span>
      </div>
      <ErrorNote>{error}</ErrorNote>
      {result && (
        <div className="space-y-4">
          {result.sets.length === 0 && !result.error && <p className="text-sm text-emerald-700">Done. No statement returned rows.</p>}
          {result.sets.map((s, i) => (
            <div key={i} className="space-y-1">
              <p className="truncate font-mono text-xs text-slate-500" title={s.statement}>
                {s.statement}
              </p>
              <ResultTable columns={s.columns} rows={s.rows} clipped={s.clipped ?? []} />
              {s.truncated && <p className="text-xs text-amber-700">More rows were returned than are shown here.</p>}
            </div>
          ))}
          {result.truncated && <p className="text-sm text-amber-700">The output was cut at its size limit.</p>}
          {result.error && <pre className="rounded-md bg-red-50 px-3 py-2 text-xs whitespace-pre-wrap text-red-700">{result.error}</pre>}
        </div>
      )}
    </div>
  )
}

export default function DatabaseBrowser() {
  const { id } = useParams()
  const [searchParams, setSearchParams] = useSearchParams()
  const [info, setInfo] = useState(null)
  const [server, setServer] = useState(null)
  const [error, setError] = useState('')
  const table = searchParams.get('table')
  const tab = searchParams.get('tab') === 'sql' ? 'sql' : 'tables'

  const load = useCallback(async () => {
    setError('')
    try {
      const res = await api.dbTables(id)
      setInfo(res)
      api.server(res.server_id).then(setServer, () => {})
    } catch (err) {
      setError(err.message)
    }
  }, [id])
  useEffect(() => {
    load()
  }, [load])

  if (!info) return error ? <ErrorNote>{error}</ErrorNote> : <Spinner />
  const go = (params) => setSearchParams(params, { replace: true })

  return (
    <div className="space-y-6">
      <div>
        <Link to={`/servers/${info.server_id}?tab=databases`} className="text-sm text-slate-500 hover:text-slate-900">
          ← {server?.name ?? 'Server'}
        </Link>
        <h1 className="mt-2 font-mono text-2xl font-semibold tracking-tight">{info.database}</h1>
      </div>
      <div className="flex gap-1 border-b border-slate-200" role="tablist">
        {[
          ['tables', 'Tables'],
          ['sql', 'SQL'],
        ].map(([t, label]) => (
          <button
            key={t}
            role="tab"
            aria-selected={tab === t}
            className={`-mb-px border-b-2 px-3 py-2 text-sm font-medium ${
              tab === t ? 'border-indigo-600 text-indigo-700' : 'border-transparent text-slate-500 hover:text-slate-900'
            }`}
            onClick={() => go(t === 'sql' ? { tab: 'sql' } : table ? { table } : {})}
          >
            {label}
          </button>
        ))}
      </div>
      {tab === 'sql' ? (
        <Card className="p-5">
          <SQLBox databaseId={id} database={info.database} />
        </Card>
      ) : (
        <div className="grid gap-6 lg:grid-cols-[16rem_1fr]">
          <Card className="self-start">
            <div className="flex items-center border-b border-slate-100 px-4 py-2">
              <h2 className="text-sm font-medium">Tables</h2>
              <button className="ml-auto text-xs text-indigo-600 hover:underline" onClick={load}>
                Reload
              </button>
            </div>
            {info.tables.length === 0 ? (
              <p className="px-4 py-3 text-sm text-slate-500">No tables yet.</p>
            ) : (
              <ul className="max-h-[70vh] overflow-y-auto py-1">
                {info.tables.map((t) => (
                  <li key={t.name}>
                    <button
                      className={`flex w-full items-baseline gap-2 px-4 py-1.5 text-left text-sm hover:bg-slate-50 ${
                        t.name === table ? 'bg-indigo-50 text-indigo-700' : ''
                      }`}
                      onClick={() => go({ table: t.name })}
                    >
                      <span className="truncate font-mono">{t.name}</span>
                      <span className="ml-auto shrink-0 text-xs text-slate-500">
                        {t.view ? 'view' : `~${t.rows} · ${formatBytes(t.size)}`}
                      </span>
                    </button>
                  </li>
                ))}
              </ul>
            )}
          </Card>
          <Card className="min-w-0 p-5">
            {table ? (
              <TableView key={table} databaseId={id} table={table} />
            ) : (
              <p className="text-sm text-slate-500">Pick a table.</p>
            )}
          </Card>
        </div>
      )}
    </div>
  )
}
