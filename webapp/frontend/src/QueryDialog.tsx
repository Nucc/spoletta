import { useEffect, useMemo, useRef, useState } from 'react'
import { listSharedRecords, previewQuery, type LinkQuery, type QueryPreview } from './api'
import { currentProject, projectKey } from './address'
import { cellText } from './FlowData'
import type { QueryLink } from './ProcessPanel'
import { indexFacets } from './query'
import { QueryBar } from './Search'

// Writing a query link's query beside the records it selects
// (query_preview.go): as the search, Most like, rule, state, order or limit
// change, the dialog asks the server what a step starting now would be
// handed, read by the code a step reads them with, and shows those records
// in that order, with how many the query selected and, when it ranks them,
// the words each shares with Most like. A value it names of what the
// process takes ({@Incoming.summary}) gets a sample to try it with, kept in
// the browser for the next time. Save writes the whole query to the link;
// Cancel leaves it as it was.

const isFields = (v: unknown): v is Record<string, unknown> => typeof v === 'object' && v !== null && !Array.isArray(v)

// A field's value as a cell shows it, on a line.
function cell(v: unknown): string {
  if (v === undefined || v === null) return ''
  if (typeof v === 'string') return cellText(v, false)
  if (Array.isArray(v)) return `${v.length} ${v.length === 1 ? 'item' : 'items'}`
  return JSON.stringify(v)
}

function savedSamples(key: string): Record<string, string> {
  try {
    const v = JSON.parse(localStorage.getItem(key) ?? 'null') as unknown
    return isFields(v) ? Object.fromEntries(Object.entries(v).filter((e): e is [string, string] => typeof e[1] === 'string')) : {}
  } catch {
    return {}
  }
}

// The query as saved: what is empty left out.
function cleaned(q: LinkQuery): LinkQuery {
  const out: LinkQuery = {}
  for (const k of ['where', 'search', 'like'] as const) if (q[k]?.trim()) out[k] = q[k]!.trim()
  if (q.state) out.state = q.state
  if (q.limit !== undefined) out.limit = q.limit
  if (q.oldest) out.oldest = true
  return out
}

export default function QueryDialog({
  q,
  process,
  onSave,
  onClose,
}: {
  q: QueryLink
  // The process querying, as its panel names it.
  process: string
  onSave: (query: LinkQuery) => void
  onClose: () => void
}) {
  const ref = useRef<HTMLDialogElement>(null)
  // The query as the dialog opened on it, so Save writes only what it
  // changed over the query as it is by then, which an edit in the panel
  // saving as the dialog opened may have changed.
  const opened = useRef(cleaned(q.query ?? {}))
  const [draft, setDraft] = useState<LinkQuery>(q.query ?? {})
  const [limitText, setLimitText] = useState(q.query?.limit === undefined ? '' : String(q.query.limit))
  const samplesKey = projectKey(`query-samples-${q.link}`, currentProject())
  const [samples, setSamples] = useState<Record<string, string>>(() => savedSamples(samplesKey))
  const [preview, setPreview] = useState<QueryPreview | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [facetsFrom, setFacetsFrom] = useState<Parameters<typeof indexFacets>[0]>([])
  const asked = useRef(0)

  useEffect(() => {
    const dialog = ref.current
    if (!dialog) return
    dialog.showModal()
    // Opened from the search, it is written there first.
    dialog.querySelector<HTMLInputElement>('.query-input')?.focus()
    return () => dialog.close()
  }, [])

  // What the search bar suggests: the struct's fields and their values, as
  // its Records page has them.
  useEffect(() => {
    if (!q.shared || q.struct === null) return
    let current = true
    listSharedRecords(q.struct).then(
      (r) => current && setFacetsFrom(r.facets),
      () => {},
    )
    return () => {
      current = false
    }
  }, [q.shared, q.struct])
  const facets = useMemo(() => indexFacets(facetsFrom), [facetsFrom])

  // Asked again once typing stops for a moment; only the latest answer shows.
  const query = useMemo(() => cleaned(draft), [draft])
  useEffect(() => {
    const n = ++asked.current
    const t = window.setTimeout(() => {
      previewQuery(q.link, query, samples).then(
        (p) => n === asked.current && (setPreview(p), setError(null)),
        (err) => n === asked.current && setError(err instanceof Error ? err.message : String(err)),
      )
    }, 250)
    return () => window.clearTimeout(t)
  }, [q.link, query, samples])

  const setSample = (key: string, value: string) =>
    setSamples((s) => {
      const next = { ...s, [key]: value }
      try {
        localStorage.setItem(samplesKey, JSON.stringify(next))
      } catch {
        // The samples start empty next time.
      }
      return next
    })

  const set = (patch: LinkQuery) => setDraft((d) => ({ ...d, ...patch }))
  const ranked = Boolean(draft.like?.trim())

  // Every field the records hold: the object's in the board's order, then
  // any others they hold.
  const fields = useMemo(() => {
    const out = [...(preview?.fields ?? [])]
    for (const r of preview?.records ?? []) if (isFields(r.content)) for (const f of Object.keys(r.content)) if (!out.includes(f)) out.push(f)
    return out
  }, [preview])
  const records = preview?.records ?? []
  const ids = records.some((r) => r.id !== undefined)

  const summary = (() => {
    if (!preview) return error ? null : 'Reading the records…'
    if (preview.problem) return null
    if (preview.noWords) return 'Most like has no word to rank the records by yet: give its values a sample to see which records it would hand in.'
    if (preview.matched === 0) return 'No record matches, so the step would be handed none.'
    const many = `${preview.matched}${preview.more ? ' or more' : ''} ${preview.matched === 1 && !preview.more ? 'record matches' : 'records match'}`
    const order = ranked ? ', the most like first' : draft.oldest ? ', the oldest first' : ', the newest first'
    if (preview.matched > records.length || preview.more)
      return `${many}; the step gets the first ${records.length}${order}, and is told how many matched.`
    return `${many}; the step gets ${preview.matched === 1 ? 'it' : `all ${preview.matched}`}${preview.matched === 1 ? '' : order}.`
  })()

  return (
    <dialog
      ref={ref}
      className="review-dialog query-dialog"
      aria-label={`Query of ${q.object}`}
      onClose={onClose}
      // Escape closes the dialog, not the panel it opened from.
      onKeyDown={(e) => e.stopPropagation()}
    >
      <header className="panel-header">
        <h2>
          {process} looks up stored {q.object}
        </h2>
        <button className="panel-close" onClick={onClose} aria-label="Close">
          ×
        </button>
      </header>
      <div className="query-dialog-fields">
        {q.shared && (
          <div className="query-dialog-search">
            <span>Search</span>
            <QueryBar
              facets={facets}
              query={draft.search ?? ''}
              onChange={(search) => set({ search })}
              placeholder="Every record, or such as state:open @summary:{@Incoming.component}"
            />
            <span className="panel-note">
              Written as on {q.object}&apos;s Records page: <code>state:open</code>, <code>@field:value</code>, words anywhere.{' '}
              <code>{'{@Incoming.summary}'}</code> puts in a value of what {process} takes, quoted for you.
            </span>
          </div>
        )}
        <div className="panel-row">
          <label className="panel-field">
            Most like
            <input
              type="text"
              value={draft.like ?? ''}
              placeholder="{@Incoming.summary} {@Incoming.description}"
              spellCheck={false}
              onChange={(e) => set({ like: e.target.value })}
            />
          </label>
          <label className="panel-field">
            Where
            <input
              type="text"
              value={draft.where ?? ''}
              placeholder='score >= 4 and kind == "bug"'
              spellCheck={false}
              onChange={(e) => set({ where: e.target.value })}
            />
          </label>
        </div>
        <div className="panel-row query-dialog-choices">
          <select aria-label="In which state" value={draft.state ?? ''} onChange={(e) => set({ state: e.target.value || undefined })}>
            <option value="">In any state</option>
            {q.states.map((s) => (
              <option key={s} value={s}>
                In {s}
              </option>
            ))}
          </select>
          {!ranked && (
            <select aria-label="Which first" value={draft.oldest ? 'oldest' : 'newest'} onChange={(e) => set({ oldest: e.target.value === 'oldest' || undefined })}>
              <option value="newest">Newest first</option>
              <option value="oldest">Oldest first</option>
            </select>
          )}
          <label className="query-dialog-limit">
            At most
            <input
              type="number"
              min={1}
              max={100}
              value={limitText}
              placeholder="20"
              onChange={(e) => {
                setLimitText(e.target.value)
                if (e.target.value === '') return set({ limit: undefined })
                const n = Number(e.target.value)
                if (Number.isInteger(n) && n >= 1 && n <= 100) set({ limit: n })
              }}
            />
          </label>
        </div>
        {preview && (preview.values ?? []).length > 0 && (
          <fieldset className="query-samples">
            <legend>Samples</legend>
            <p className="panel-note">
              A run fills these in from what {process} takes; try the query with values it might take. Without a sample, a value matches any
              record in the search and gives Most like no word.
            </p>
            {(preview.values ?? []).map((v) => (
              <label key={v.key} className="query-sample">
                <code>{v.name}</code>
                <input type="text" value={samples[v.key] ?? ''} placeholder="Such as what a run would take" onChange={(e) => setSample(v.key, e.target.value)} />
              </label>
            ))}
          </fieldset>
        )}
      </div>
      <div className="query-dialog-records">
        {error && <p className="panel-warning">{error}</p>}
        {preview?.problem && <p className="panel-warning">{preview.problem}</p>}
        {summary && <p className="panel-note">{summary}</p>}
        {records.length > 0 && !preview?.problem && (
          <div className="data-table-scroll">
            <table className="data-table">
              <thead>
                <tr>
                  <th>#</th>
                  {ids && <th>Record</th>}
                  <th>State</th>
                  {ranked && <th>Shares</th>}
                  {fields.map((f) => (
                    <th key={f}>{f}</th>
                  ))}
                </tr>
              </thead>
              <tbody>
                {records.map((r, i) => (
                  <tr key={r.id ?? `#${i}`}>
                    <td className="data-started">{i + 1}</td>
                    {ids && <td>{r.id}</td>}
                    <td>{r.state || <span className="data-started">no state</span>}</td>
                    {ranked && <td className="query-dialog-words">{r.words?.join(' ')}</td>}
                    {fields.map((f) => {
                      const v = isFields(r.content) ? r.content[f] : undefined
                      const text = typeof v === 'string' ? v : v === undefined ? '' : JSON.stringify(v, null, 2)
                      return (
                        <td key={f} className="data-cell query-dialog-cell" title={text}>
                          {cell(v)}
                        </td>
                      )
                    })}
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
        {records.length > 0 && (ranked || preview?.more) && (
          <p className="panel-note">
            {ranked &&
              'Ranked by the words each shares with Most like as filled in, rarer words counting more. A run also leaves out the records it holds itself. '}
            {preview?.more && 'A query reads only the latest 20,000 records.'}
          </p>
        )}
      </div>
      <div className="review-actions">
        <button onClick={onClose}>Cancel</button>
        <button
          onClick={() => {
            const now = cleaned(q.query ?? {})
            const keys = new Set([...Object.keys(query), ...Object.keys(opened.current)] as (keyof LinkQuery)[])
            for (const k of keys) if (query[k] !== opened.current[k]) Object.assign(now, { [k]: query[k] })
            onSave(cleaned(now))
            onClose()
          }}
          disabled={Boolean(preview?.problem)}
        >
          Save
        </button>
      </div>
    </dialog>
  )
}
