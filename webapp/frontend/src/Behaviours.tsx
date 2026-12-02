import { Fragment, useCallback, useEffect, useRef, useState } from 'react'
import {
  addBehaviour,
  deleteBehaviour,
  getBehaviours,
  runBehaviours,
  updateBehaviour,
  type Behaviour,
  type BehaviourFields,
  type BehaviourFiring,
  type Behaviours,
  type BoardBehaviour,
} from './api'
import { pageHash } from './address'
import { useConfirm } from './Confirm'
import { useHelp } from './Hints'
import { RUN_LABELS, formatTime } from './Runs'
import TabLink from './TabLink'
import { TrashIcon } from './icons'

// A shared struct's behaviours, in its object's panel: each runs a flow on a
// record whenever it enters one of the states named, or one of the fields
// named changes, or, naming neither, on any change, to tell another system
// the struct mirrors, such as moving the Jira issue a ticket stands for to
// In Progress. Its flow is handed the record as the change left it and may
// change nothing here. Each says what fires it, the flow, whose its runs
// are, why it wouldn't run now if so, and how it last went; those who may
// change the struct add, change, turn off and remove them. A copy's panel
// lists them read-only (CopyBehaviours), so a flow moving records shows
// what moving them sets off, and a flow a behaviour runs says so beside its
// name on its board (BehaviourOf). The Records page runs them by hand on the
// records ticked (RunBehavioursDialog), to bring the other system up to
// date. See behaviours.go.

// What fires a behaviour, as a phrase following "When".
export function trigger(b: { states: string[]; fields: string[] }): string {
  const parts: string[] = []
  if (b.states.length) parts.push(`it enters ${b.states.join(' or ')}`)
  if (b.fields.length) parts.push(`its ${b.fields.join(' or ')} change${b.fields.length === 1 ? 's' : ''}`)
  return parts.length ? parts.join(', or ') : 'anything about it changes'
}

const flowLabel = (b: { flowName: string; hidden?: boolean }) => (b.flowName ? b.flowName : 'a flow you don’t see')

// Who ran a firing by hand, as a phrase following "run": "by hand", with
// "by" whoever did when known.
export const byHandPhrase = (firedBy?: string) => `by hand${firedBy ? ` by ${firedBy}` : ''}`

// How a firing went: waiting, its run and how it stands, or why it was
// skipped.
export function FiringLine({ f, onNavigate }: { f: BehaviourFiring; onNavigate?: () => void }) {
  if (f.status === 'pending') return <>waiting to run</>
  if (f.status === 'skipped') return <>didn’t run: {f.reason}</>
  if (f.run === null) return <>started</>
  const label = f.runStatus ? RUN_LABELS[f.runStatus].toLowerCase() : ''
  return (
    <>
      {f.flow !== null ? (
        <a href={pageHash(`#/flows/${f.flow}/runs/${f.run}`)} onClick={onNavigate} title="Open the run on its flow's board">
          run #{f.run}
        </a>
      ) : (
        <>run #{f.run}</>
      )}
      {label && ` · ${label}`}
    </>
  )
}

// What a flow's board says beside its name while behaviours turned on run
// it: that it runs as a behaviour of each struct, linked to the struct,
// whose panel sets them, and so changes nothing here, which Run and Publish
// hold it to until the behaviour is turned off.
export function BehaviourOf({ behaviours }: { behaviours: BoardBehaviour[] }) {
  if (behaviours.length === 0) return null
  const structs = new Map<string, BoardBehaviour[]>()
  for (const b of behaviours) structs.set(b.name, [...(structs.get(b.name) ?? []), b])
  const said = [...structs].map(
    ([name, bs]) => `Runs as a behaviour of ${name} when ${bs.map(trigger).join('; or when ')}, so it changes nothing here.`,
  )
  const title = `${said.join(' ')} Run and Publish refuse the board while it would; turning the behaviour off in the struct's panel lets them.`
  return (
    <span className="behaviour-of" title={title}>
      Behaviour of{' '}
      {[...structs].map(([name, bs], i) => (
        <Fragment key={name}>
          {i > 0 && ', '}
          {bs[0].struct !== null ? (
            <TabLink hash={pageHash(`#/flows/${bs[0].struct}`)} title={`${title} Opens ${name}, whose panel sets its behaviours.`}>
              {name}
            </TabLink>
          ) : (
            name
          )}
        </Fragment>
      ))}
    </span>
  )
}

// The form adding or changing a behaviour: the flow it runs, the states
// and fields firing it.
function BehaviourForm({
  data,
  states,
  fields,
  initial,
  onSave,
  onCancel,
}: {
  data: Behaviours
  states: string[]
  fields: string[]
  initial?: Behaviour
  onSave: (f: BehaviourFields) => Promise<void>
  onCancel: () => void
}) {
  const [flow, setFlow] = useState<number | ''>(initial?.flow ?? '')
  const [picked, setPicked] = useState<string[]>(initial?.states ?? [])
  const [changed, setChanged] = useState<string[]>(initial?.fields ?? [])
  const [saving, setSaving] = useState(false)
  const chosen = data.flows.find((f) => f.id === flow)
  const toggle = (list: string[], set: (l: string[]) => void, name: string, on: boolean) =>
    set(on ? [...list, name] : list.filter((n) => n !== name))
  const save = async () => {
    if (flow === '') return
    setSaving(true)
    try {
      await onSave({ flow, states: picked, fields: changed, enabled: initial?.enabled ?? true })
    } finally {
      setSaving(false)
    }
  }
  return (
    <div className="behaviour-form">
      <label className="panel-field">
        <span>Run the flow</span>
        <select value={flow} onChange={(e) => setFlow(e.target.value === '' ? '' : Number(e.target.value))}>
          <option value="">Pick a flow…</option>
          {data.flows.map((f) => (
            <option key={f.id} value={f.id}>
              {f.name}
              {f.problem ? ' (can’t be one yet)' : ''}
            </option>
          ))}
          {initial && !data.flows.some((f) => f.id === initial.flow) && <option value={initial.flow}>{flowLabel(initial)}</option>}
        </select>
      </label>
      {chosen?.problem && <small className="panel-warning">{chosen.problem}</small>}
      {data.flows.length === 0 && (
        <small className="panel-note">
          No flow you may run has a copy of the struct on its top board. Make one that takes the record, as an instrument, and
          tells the other system.
        </small>
      )}
      {states.length > 0 && (
        <fieldset className="pick-states">
          <legend>When a record enters</legend>
          {states.map((s) => (
            <label key={s}>
              <input type="checkbox" checked={picked.includes(s)} onChange={(e) => toggle(picked, setPicked, s, e.target.checked)} />
              {s}
            </label>
          ))}
        </fieldset>
      )}
      {fields.length > 0 && (
        <fieldset className="pick-states">
          <legend>Or when one of these changes</legend>
          {fields.map((f) => (
            <label key={f}>
              <input type="checkbox" checked={changed.includes(f)} onChange={(e) => toggle(changed, setChanged, f, e.target.checked)} />
              {f}
            </label>
          ))}
        </fieldset>
      )}
      <small className="panel-note">When {trigger({ states: picked, fields: changed })}.</small>
      <div className="panel-row">
        <button className="panel-button" disabled={flow === '' || saving} onClick={save}>
          {initial ? 'Save' : 'Add'}
        </button>
        <button className="panel-button" onClick={onCancel}>
          Cancel
        </button>
      </div>
    </div>
  )
}

// The struct's behaviours, to add, change, turn off and remove, for its
// own object's panel.
export function StructBehaviours({
  struct,
  name,
  states,
  fields,
  editable,
}: {
  struct: number
  name: string
  states: string[]
  fields: string[]
  editable: boolean
}) {
  const help = useHelp()
  const [confirm, confirmDialog] = useConfirm()
  const [data, setData] = useState<Behaviours | null>(null)
  const [error, setError] = useState<string | null>(null)
  // The behaviour being changed, 0 for one being added, null for none.
  const [editing, setEditing] = useState<number | null>(null)
  // With flows, the flows one may pick too, which takes reading each
  // flow's board; asking again for how they went, the behaviours alone.
  const load = useCallback(
    (flows = true) => {
      getBehaviours(struct, flows)
        .then((d) => {
          setData((was) => (flows || !was ? d : { ...d, flows: was.flows }))
          setError(null)
        })
        .catch((err) => setError(err instanceof Error ? err.message : String(err)))
    },
    [struct],
  )
  useEffect(() => load(), [load])
  // Firings go on while the panel shows, so it asks again now and then.
  useEffect(() => {
    const t = window.setInterval(() => load(false), 10000)
    return () => window.clearInterval(t)
  }, [load])

  const act = async (fn: () => Promise<unknown>) => {
    try {
      await fn()
      setEditing(null)
      setError(null)
      load()
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    }
  }
  const remove = async (b: Behaviour) => {
    const yes = await confirm({
      title: 'Remove the behaviour?',
      message: (
        <>
          When {trigger(b)}, {flowLabel(b)} no longer runs on the record. Its runs going on go on; what it fired and hasn’t
          started yet is dropped.
        </>
      ),
      confirm: 'Remove',
    })
    if (yes) await act(() => deleteBehaviour(struct, b.id))
  }

  return (
    <div className="behaviours">
      <div className="help-head">
        <span className="panel-field-label">Behaviours</span>
        {help.button('behaviours', 'behaviours')}
      </div>
      {help.note(
        'behaviours',
        <>
          What happens whenever one of its records changes, whatever changed it: a flow’s run, a person’s decision or a hand
          edit. Each runs a flow on the record to tell another system {name} mirrors, such as moving the Jira issue a ticket
          stands for to In Progress once the ticket enters in progress. The flow is handed the record as the change left it,
          in its copy of {name} on its top board, in its state, so a process with an event link from that state runs. It may
          change nothing here: it takes the record rather than yield it, stores nothing, and picks no record, so a behaviour
          never sets off another. Adding a record fires none. Changes to one record run one at a time, in order. Its runs
          are whoever added it’s, on the version the flow published, which it needs, so editing the flow’s board changes
          nothing it does. While it is on, the flow’s board says it runs as one, Run and Publish refuse a board of it that
          would change something here, and the flow keeps a version published; turn it off to change that. Name the fields
          to push, not one the other system sets on every update, such as its updated time, if a webhook brings it back
          here: each push would bring a new one back and fire it again. To bring the other system up to date with records it
          missed, tick them on the Records page and press Run behaviours.
        </>,
      )}
      {error && <small className="panel-warning">{error}</small>}
      {data?.problem && <small className="panel-note">{data.problem}</small>}
      {data && data.behaviours.length === 0 && editing === null && !data.problem && (
        <p className="panel-note">Nothing happens when its records change but what the flows changing them do.</p>
      )}
      {data && (
        <ul className="behaviour-list">
          {data.behaviours.map((b) =>
            editing === b.id ? (
              <li key={b.id}>
                <BehaviourForm
                  data={data}
                  states={states}
                  fields={fields}
                  initial={b}
                  onSave={(f) => act(() => updateBehaviour(struct, b.id, f))}
                  onCancel={() => setEditing(null)}
                />
              </li>
            ) : (
              <li key={b.id} className={b.enabled ? '' : 'off'}>
                <div className="behaviour-head">
                  <span>
                    When {trigger(b)}, run <strong>{flowLabel(b)}</strong>
                  </span>
                  {editable && (
                    <button className="icon-button" aria-label="Remove the behaviour" title="Remove the behaviour" onClick={() => remove(b)}>
                      <TrashIcon />
                    </button>
                  )}
                </div>
                {b.by && <small className="panel-note">Its runs are {b.by}’s.</small>}
                {b.problem && <small className="panel-warning">{b.problem}</small>}
                {b.latest[0] && (
                  <small className="panel-note">
                    {b.latest[0].byHand
                      ? `Last run ${byHandPhrase(b.latest[0].firedBy)} on record #${b.latest[0].record} ${formatTime(b.latest[0].at)}`
                      : `Last fired ${formatTime(b.latest[0].at)} by record #${b.latest[0].record}`}
                    : <FiringLine f={b.latest[0]} />
                  </small>
                )}
                {editable && (
                  <div className="panel-row">
                    <label className="panel-check">
                      <input
                        type="checkbox"
                        checked={b.enabled}
                        onChange={(e) => act(() => updateBehaviour(struct, b.id, { enabled: e.target.checked }))}
                      />
                      <span>On</span>
                    </label>
                    {!b.hidden && (
                      <button className="link-button" onClick={() => setEditing(b.id)}>
                        Change
                      </button>
                    )}
                  </div>
                )}
              </li>
            ),
          )}
        </ul>
      )}
      {data && editable && !data.problem && editing === 0 && (
        <BehaviourForm
          data={data}
          states={states}
          fields={fields}
          onSave={(f) => act(() => addBehaviour(struct, f))}
          onCancel={() => setEditing(null)}
        />
      )}
      {data && editable && !data.problem && editing === null && (
        <button className="panel-button" onClick={() => setEditing(0)}>
          Add a behaviour
        </button>
      )}
      {confirmDialog}
    </div>
  )
}

// The behaviours of a copy's struct, read-only, for the copy's panel: what
// changing its records sets off.
export function CopyBehaviours({ struct, structName }: { struct: number; structName: string }) {
  const [data, setData] = useState<Behaviours | null>(null)
  useEffect(() => {
    let live = true
    getBehaviours(struct, false).then(
      (d) => live && setData(d),
      () => {},
    )
    return () => {
      live = false
    }
  }, [struct])
  const on = data?.behaviours.filter((b) => b.enabled) ?? []
  if (on.length === 0) return null
  return (
    <div className="panel-note behaviours">
      Behaviours of {structName}, which run on a record whatever changed it:
      <ul className="behaviour-list">
        {on.map((b) => (
          <li key={b.id}>
            When {trigger(b)}, {flowLabel(b)} runs, changing nothing here.
          </li>
        ))}
      </ul>
    </div>
  )
}

// Runs behaviours of a struct by hand on records of it ticked on the Records
// page, whatever fires them, to bring the other system up to date with
// records it missed or got wrong: each behaviour ticked runs its flow on
// each record as the record stands when the run starts, in its state, after
// the runs already waiting on it. Only behaviours turned on that could run
// now are offered, all ticked; the runs are each behaviour's, as a change
// firing it would start them. See fireByHand in behaviours.go.
export function RunBehavioursDialog({
  struct,
  name,
  records,
  onClose,
}: {
  struct: number
  // The struct's name.
  name: string
  // The records ticked, by id.
  records: number[]
  onClose: () => void
}) {
  const ref = useRef<HTMLDialogElement>(null)
  const [data, setData] = useState<Behaviours | null>(null)
  const [picked, setPicked] = useState<number[]>([])
  const [noted, setNoted] = useState<{ records: number; runs: number } | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)

  useEffect(() => {
    const dialog = ref.current
    if (!dialog) return
    dialog.showModal()
    return () => dialog.close()
  }, [])

  useEffect(() => {
    getBehaviours(struct, false)
      .then((d) => {
        setData(d)
        setPicked(d.behaviours.filter((b) => b.enabled && !b.problem).map((b) => b.id))
      })
      .catch((err) => setError(err instanceof Error ? err.message : String(err)))
  }, [struct])

  const run = async () => {
    setBusy(true)
    setError(null)
    try {
      setNoted(await runBehaviours(struct, records, picked))
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    }
    setBusy(false)
  }

  const one = records.length === 1
  const title = `Run behaviours on ${one ? `record ${records[0]}` : `${records.length} records`} of ${name}`
  const on = data?.behaviours.filter((b) => b.enabled) ?? []
  const off = (data?.behaviours.length ?? 0) - on.length
  const runs = records.length * picked.length
  return (
    <dialog ref={ref} className="review-dialog record-run-dialog" aria-label={title} onClose={onClose} onKeyDown={(e) => e.stopPropagation()}>
      <header className="panel-header">
        <h2>{title}</h2>
        <button className="panel-close" onClick={onClose} aria-label="Close">
          ×
        </button>
      </header>
      {noted ? (
        <div className="record-form">
          <p>
            {noted.runs === 0
              ? `None of the ${one ? 'record' : 'records'} is there any more, so nothing runs.`
              : `${noted.runs} ${noted.runs === 1 ? 'run starts' : 'runs start'} in a moment, on ${noted.records} ${noted.records === 1 ? 'record' : 'records'}, each once the runs already waiting on its record are through. A record's History tab shows how its runs went, and the run list's A behaviour filter lists them.`}
          </p>
          <div className="review-actions">
            <button type="button" onClick={onClose}>
              Close
            </button>
          </div>
        </div>
      ) : (
        <div className="record-form">
          {data === null ? (
            !error && <p className="panel-note">Loading…</p>
          ) : on.length === 0 ? (
            <p className="panel-note">
              {name} has no behaviour turned on. Add one, or turn one on, in its object’s panel on its board.
            </p>
          ) : (
            <>
              <p className="panel-note">
                Each behaviour ticked runs its flow on {one ? 'the record' : 'each record'} as it stands when the run starts, in its
                state, whatever usually fires it, to bring the other system up to date. Runs on one record go one at a time, after
                those already waiting on it, and store nothing here.
              </p>
              <fieldset className="record-run-flows">
                <legend>Behaviours</legend>
                {on.map((b) => (
                  <label key={b.id} className="run-behaviour">
                    <input
                      type="checkbox"
                      checked={picked.includes(b.id)}
                      disabled={!!b.problem}
                      onChange={(e) => setPicked((p) => (e.target.checked ? [...p, b.id] : p.filter((x) => x !== b.id)))}
                    />
                    <span>
                      Run <strong>{flowLabel(b)}</strong>, which runs when {trigger(b)}
                      {b.by && <small className="panel-note">Its runs are {b.by}’s.</small>}
                      {b.problem && <small className="panel-warning">It can’t run: {b.problem}</small>}
                    </span>
                  </label>
                ))}
              </fieldset>
              {off > 0 && (
                <p className="panel-note">
                  {off === 1 ? 'A behaviour turned off isn’t' : `${off} behaviours turned off aren’t`} offered; turn{' '}
                  {off === 1 ? 'it' : 'them'} on in the struct’s panel to run {off === 1 ? 'it' : 'them'}.
                </p>
              )}
            </>
          )}
          {error && <p className="panel-warning">{error}</p>}
          <div className="review-actions">
            <button type="button" onClick={onClose}>
              Cancel
            </button>
            <button type="button" disabled={picked.length === 0 || busy} onClick={run}>
              {runs <= 1 ? 'Run' : `Start ${runs} runs`}
            </button>
          </div>
        </div>
      )}
    </dialog>
  )
}
