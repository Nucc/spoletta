import { useEffect, useRef, useState, type FormEvent, type KeyboardEvent } from 'react'
import { getRecordReferences, type ReferringGroup, type SharedRecord } from './api'
import { useConfirm } from './Confirm'
import { MarkdownText } from './Data'
import { RecordHistory } from './RecordHistory'
import { RecordReferences, referencesTabLabel } from './RecordReferences'

// A record of a shared struct written by hand: a new one, or one a flow
// wrote corrected, its state and each of its fields, those the struct has
// and any other, which can be added and taken out. Text stays text; a
// number, a yes or no, a list or anything with fields is written as JSON.
// A record there is has its history beside, in a tab of its own; one that
// isn't fields, which the form would write over, shows its history alone.
// Records of other structs referring to it have a tab too; see
// RecordReferences.tsx. A field typed Markdown (attribute_types.go) shows
// rendered until Edit opens its text, and is written as text, like any.

export type RecordTab = 'fields' | 'history' | 'references'
type Tab = RecordTab

type Field = {
  key: number
  name: string
  text: string
  json: boolean
  own: boolean
  // Typed Markdown, and whether it shows rendered rather than to edit.
  markdown: boolean
  rendered: boolean
}

let nextKey = 0

function draftOf(fields: string[], record: SharedRecord | null, markdown: ReadonlySet<string>): Field[] {
  const content =
    record && typeof record.content === 'object' && record.content !== null && !Array.isArray(record.content)
      ? (record.content as Record<string, unknown>)
      : {}
  const names = [...fields, ...Object.keys(content).filter((f) => !fields.includes(f))]
  return names.map((name) => {
    const v = content[name]
    const json = v !== undefined && v !== null && typeof v !== 'string'
    const typed = !json && fields.includes(name) && markdown.has(name)
    return {
      key: nextKey++,
      name,
      text: v === undefined || v === null ? '' : json ? JSON.stringify(v, null, 2) : (v as string),
      json,
      own: fields.includes(name),
      markdown: typed,
      rendered: typed && typeof v === 'string' && v.trim() !== '',
    }
  })
}

const isFields = (v: unknown) => v !== null && typeof v === 'object' && !Array.isArray(v)

export function RecordDialog({
  title,
  struct,
  tab: initialTab = 'fields',
  fields,
  markdown = new Set(),
  states,
  record,
  state: initialState = '',
  onSave,
  onDelete,
  onClose,
}: {
  title: string
  // The struct the record is of, to show its history; none shows the form alone.
  struct?: number
  // The tab it opens on.
  tab?: Tab
  // The struct's own fields, in the board's order, and those typed Markdown.
  fields: string[]
  markdown?: ReadonlySet<string>
  states: string[]
  // The record corrected, or none for a new one.
  record: SharedRecord | null
  // The state a new one starts in, such as the one a task board's column holds.
  state?: string
  // Saves it; none for whoever may not change the struct's records, who see
  // its history alone.
  onSave?: (content: Record<string, unknown>, state: string) => Promise<void>
  onDelete?: () => Promise<void>
  onClose: () => void
}) {
  const ref = useRef<HTMLDialogElement>(null)
  // Taken once, so the records asked for again meanwhile don't undo what is typed.
  const [draft, setDraft] = useState(() => draftOf(fields, record, markdown))
  const [state, setState] = useState(record?.state ?? initialState)
  const [error, setError] = useState<string | null>(null)
  const [saving, setSaving] = useState(false)
  const [confirm, confirmDialog] = useConfirm()
  // Whether it has a history to show, and the form to correct it; the
  // history is asked for once its tab first shows, and kept.
  const history = record !== null && struct !== undefined
  const editable = !!onSave && (record === null || isFields(record.content) || !history)
  // Whoever can't correct it opens on its history, unless asked for what refers to it.
  const [tab, setTab] = useState<Tab>(editable || initialTab === 'references' ? initialTab : 'history')
  const [historySeen, setHistorySeen] = useState(tab === 'history')
  const show = (t: Tab) => {
    setTab(t)
    if (t === 'history') setHistorySeen(true)
  }
  // What refers to it, asked for once as it opens; a struct nothing refers
  // to has no tab for it.
  const [references, setReferences] = useState<ReferringGroup[]>([])
  useEffect(() => {
    if (!history) return
    let live = true
    getRecordReferences(struct, record.id).then((gs) => live && setReferences(gs), () => {})
    return () => {
      live = false
    }
  }, [history, struct, record?.id])
  const shown: [Tab, string, string][] = [
    ...(editable ? [['fields', 'Fields', 'record-fields-tab'] as [Tab, string, string]] : []),
    ['history', 'History', 'record-history'],
    ...(references.length > 0 ? [['references', referencesTabLabel(references), 'record-references'] as [Tab, string, string]] : []),
  ]
  const tabs = history && shown.length > 1
  // Left and Right go between the tabs, as tabs do.
  const tabKeys = (e: KeyboardEvent<HTMLDivElement>) => {
    if (e.key !== 'ArrowLeft' && e.key !== 'ArrowRight') return
    e.preventDefault()
    const at = shown.findIndex(([t]) => t === tab)
    const next = shown[(at + (e.key === 'ArrowRight' ? 1 : shown.length - 1)) % shown.length][0]
    show(next)
    e.currentTarget.querySelector<HTMLButtonElement>(`[data-tab="${next}"]`)?.focus()
  }

  useEffect(() => {
    const dialog = ref.current
    if (!dialog) return
    dialog.showModal()
    return () => dialog.close()
  }, [])

  const change = (key: number, patch: Partial<Field>) => setDraft((d) => d.map((f) => (f.key === key ? { ...f, ...patch } : f)))

  const run = async (what: () => Promise<void>) => {
    setSaving(true)
    setError(null)
    try {
      await what()
    } catch (err) {
      // The server's reason, without the request it answered.
      setError((err instanceof Error ? err.message : String(err)).replace(/^\w+ \S+: \d+ /, '').trim())
      setSaving(false)
    }
  }

  const save = (e: FormEvent) => {
    e.preventDefault()
    const content: Record<string, unknown> = {}
    for (const f of draft) {
      const name = f.name.trim()
      if (name === '') continue
      if (name in content) return setError(`There are two fields named ${name}.`)
      if (f.json) {
        if (f.text.trim() === '') continue
        try {
          content[name] = JSON.parse(f.text)
        } catch {
          return setError(`${name} isn't JSON; untick JSON to keep it as text.`)
        }
      } else if (f.text !== '') {
        content[name] = f.text
      }
    }
    if (onSave) run(() => onSave(content, state))
  }

  // Deleting it, under its form, or its history when it shows that alone.
  const deleteButton = onDelete && (
    <button
      type="button"
      className="record-delete"
      disabled={saving}
      onClick={async () => {
        const yes = await confirm({
          title: 'Delete this record?',
          message: <p>Flows using the struct no longer find it. This can't be undone.</p>,
          confirm: 'Delete',
        })
        if (yes) run(onDelete)
      }}
    >
      Delete
    </button>
  )

  return (
    <dialog ref={ref} className="review-dialog record-dialog" aria-label={title} onClose={onClose} onKeyDown={(e) => e.stopPropagation()}>
      <header className="panel-header">
        <h2>{title}</h2>
        <button className="panel-close" onClick={onClose} aria-label="Close">
          ×
        </button>
      </header>
      {tabs && (
        <div className="record-tabs segmented" role="tablist" aria-label="The record" onKeyDown={tabKeys}>
          {shown.map(([t, label, panel]) => (
            <button
              key={t}
              type="button"
              role="tab"
              data-tab={t}
              aria-selected={tab === t}
              aria-controls={panel}
              tabIndex={tab === t ? 0 : -1}
              className={tab === t ? 'selected' : ''}
              onClick={() => show(t)}
            >
              {label}
            </button>
          ))}
        </div>
      )}
      {history && historySeen && (
        <RecordHistory struct={struct} record={record.id} state={record.state} hidden={tab !== 'history'} onNavigate={onClose} />
      )}
      {history && references.length > 0 && <RecordReferences groups={references} hidden={tab !== 'references'} onNavigate={onClose} />}
      {editable && (
        <form
          id="record-fields-tab"
          className="record-form"
          onSubmit={save}
          hidden={tab !== 'fields'}
          role={tabs ? 'tabpanel' : undefined}
        >
          <label className="panel-field">
            State
            <select value={state} onChange={(e) => setState(e.target.value)}>
              <option value="">No state</option>
              {states.map((s) => (
                <option key={s} value={s}>
                  {s}
                </option>
              ))}
              {state !== '' && !states.includes(state) && <option value={state}>{state}</option>}
            </select>
          </label>
          <div className="record-fields">
            {draft.map((f) => (
              <div key={f.key} className="record-field">
                <div className="record-field-head">
                  {f.own ? (
                    <span className="record-field-name">{f.name}</span>
                  ) : (
                    <input
                      className="record-field-name"
                      value={f.name}
                      placeholder="Field name"
                      aria-label="Field name"
                      autoFocus={f.name === ''}
                      onChange={(e) => change(f.key, { name: e.target.value })}
                    />
                  )}
                  {f.markdown && !f.json && f.text.trim() !== '' && (
                    <button
                      type="button"
                      className="link-button"
                      title={f.rendered ? 'Edit its Markdown' : 'Show it as it reads'}
                      onClick={() => change(f.key, { rendered: !f.rendered })}
                    >
                      {f.rendered ? 'Edit' : 'Preview'}
                    </button>
                  )}
                  <label className="record-field-json" title="Write the value as JSON: a number, true or false, a list or fields">
                    <input type="checkbox" checked={f.json} onChange={(e) => change(f.key, { json: e.target.checked })} /> JSON
                  </label>
                  <button
                    type="button"
                    className="link-button danger"
                    title={f.own ? 'Leave this field empty' : 'Take this field out of the record'}
                    onClick={() => (f.own ? change(f.key, { text: '' }) : setDraft((d) => d.filter((x) => x.key !== f.key)))}
                  >
                    {f.own ? 'Clear' : 'Remove'}
                  </button>
                </div>
                {f.markdown && f.rendered && !f.json && f.text.trim() !== '' ? (
                  <div className="record-field-rendered" aria-label={f.name}>
                    <MarkdownText text={f.text} />
                  </div>
                ) : (
                  <textarea
                    value={f.text}
                    rows={Math.min(f.markdown ? 14 : 8, Math.max(1, f.text.split('\n').length))}
                    spellCheck={f.markdown}
                    aria-label={f.name || 'Field value'}
                    onChange={(e) => change(f.key, { text: e.target.value })}
                  />
                )}
              </div>
            ))}
          </div>
          <button
            type="button"
            className="link-button record-add-field"
            onClick={() => setDraft((d) => [...d, { key: nextKey++, name: '', text: '', json: false, own: false, markdown: false, rendered: false }])}
          >
            + Add a field
          </button>
          {error && <p className="panel-warning">{error}</p>}
          <div className="review-actions">
            {deleteButton}
            <button type="button" onClick={onClose}>
              Cancel
            </button>
            <button type="submit" disabled={saving}>
              {record ? 'Save' : 'Add'}
            </button>
          </div>
        </form>
      )}
      {!editable && deleteButton && (
        <>
          {error && <p className="panel-warning">{error}</p>}
          <div className="review-actions">{deleteButton}</div>
        </>
      )}
      {confirmDialog}
    </dialog>
  )
}
