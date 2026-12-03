// The records an agent looks up as it works: its memory. Beside the records
// its queries hand it as its step starts, an agent process may pick shared
// structs whose records it searches, reads and follows through its own
// tools while it works (the server's records_lookup.go): what was seen,
// decided or noted before. It only reads them; what a flow should remember
// it writes as records of a shared struct, as any process yields them.

import type { LookupStruct } from './api'
import { useHelp } from './Hints'

export function LookupPicker({
  structs,
  selected,
  onChange,
}: {
  // The shared structs the flow may look records up of, or null while they load.
  structs: LookupStruct[] | null
  selected: number[]
  onChange: (ids: number[]) => void
}) {
  const help = useHelp()
  // Picked ones since deleted, shared no more, or no longer the flow's to
  // use, stay listed so they can be dropped.
  const missing = structs ? selected.filter((id) => !structs.some((s) => s.id === id)) : []
  return (
    <fieldset className="panel-field mcp-picker">
      <legend>
        Records it looks up {help.button('lookup', 'the records it looks up')}
      </legend>
      {help.note(
        'lookup',
        <>
          The agent gets tools to search these structs’ records, find those like a text, and read one, its history and
          what refers to it, whenever it needs to as it works: whether something was seen before, what was decided last
          time. It changes none; to have a flow remember something, let a process generate a record of a shared struct.
        </>,
      )}
      {structs?.length === 0 && (
        <p className="panel-note">No shared struct this flow may use keeps records yet: share a struct’s object to keep them.</p>
      )}
      {structs?.map((s) => (
        <div key={s.id} className="mcp-pick">
          <label className="panel-check">
            <input
              type="checkbox"
              checked={selected.includes(s.id)}
              onChange={(e) => onChange(e.target.checked ? [...selected, s.id] : selected.filter((id) => id !== s.id))}
            />
            <span>{s.name}</span>
          </label>
        </div>
      ))}
      {missing.length > 0 && (
        <div className="mcp-pick">
          <small className="panel-warning">
            {missing.length === 1
              ? 'A struct it picked was deleted, keeps no records any more or isn’t this flow’s to use.'
              : `${missing.length} structs it picked were deleted, keep no records any more or aren’t this flow’s to use.`}
          </small>
          <button className="link-button" onClick={() => onChange(selected.filter((id) => !missing.includes(id)))}>
            Drop
          </button>
        </div>
      )}
    </fieldset>
  )
}
