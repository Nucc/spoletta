import { Fragment, useEffect, useId, useLayoutEffect, useMemo, useRef, useState, type ReactNode, type RefObject } from 'react'
import {
  DEFAULT_LOOPS,
  DEFAULT_ROUNDS,
  MAX_LOOPS,
  MAX_RETRIES,
  MAX_ROUNDS,
  MAX_TIMEOUT,
  MAX_WAIT,
  THINKING_LEVELS,
  inProject,
  listObjects,
  updateProcess,
  type CredentialChoice,
  type LookupStruct,
  type Entries,
  type EntryValue,
  type Flow,
  type MCPServer,
  type Skill,
  type Repository,
  type Models,
  type ProcessKind,
  type ProcessSettings,
  type ReviewComment,
  type RunInput,
  type ThinkingLevel,
  type LinkQuery,
} from './api'
import { Data } from './Data'
import { formatTime } from './Runs'
import { quantityWords, type Quantity } from './quantity'
import { fieldsOf, holdsFile, shapeOf, type Field } from './structure'
import { MCPServerPicker } from './MCPSettings'
import { PromptEditor, SkillPicker } from './Skills'
import { CredentialPicker } from './Credentials'
import { LookupPicker } from './Lookup'
import { ConnectorFields } from './ConnectorFields'
import { Hint, useHelp } from './Hints'
import { RepositoryPicker } from './FlowSettings'
import { agentRows, atDefault, canUseRows, canUseSummary, changedSummary, durationText, limitRows, waitRows, type SettingNames } from './stepSettings'
import { ModelPicker, modelText } from './ModelPicker'
import { CLAUDE_EFFORTS, claudeEffort, harnessName, harnessOf, offersClaude, switchHarness } from './harness'
import type { RunStatus } from './ProcessNode'
import { currentProject } from './address'
import QueryDialog from './QueryDialog'

type Fields = {
  name: string
  kind: ProcessKind
  prompt: string
  script: string
  model: string
  thinking: ThinkingLevel | ''
  recording: boolean
  settings: ProcessSettings
}

const SAVE_DELAY_MS = 500

const SCRIPT_PLACEHOLDER = `# e.g. the open bugs in Jira, through a credential the process picks:
curl -sf -H "Authorization: Bearer $CREDENTIALS_TOKEN" \\
  "$CREDENTIAL_JIRA_URL/rest/api/2/search?jql=type=Bug+AND+status=Open" |
  jq '[.issues[] | {key, summary: .fields.summary}]'`

// The coding agents an agent process runs with; see harness.ts.
const HARNESSES: ('' | 'claude')[] = ['', 'claude']

const KINDS: { value: ProcessKind; label: string }[] = [
  { value: 'agent', label: 'Agent' },
  { value: 'script', label: 'Script' },
  { value: 'human', label: 'Human' },
  { value: 'flow', label: 'Flow' },
  { value: 'subflow', label: 'Procedure' },
  { value: 'connector', label: 'Connector' },
]

// What each kind of process is, as its panel says above what it edits.
const KIND_HELP: Record<ProcessKind, string> = {
  agent: 'An AI agent does what the prompt says with what the process takes; its inputs and what to hand in are added for it.',
  script: 'A bash script: what the process takes is in $INPUTS, and what it prints is its output.',
  human: 'A person reviews what it takes, deciding the states its links list, or fills in what it generates.',
  flow: 'A board of its own, opened with its magnifier; taking a list, it runs once per item.',
  subflow: 'Runs a procedure, a flow reused in others, giving it the objects named as those this process takes.',
  connector: 'Carries out one operation of an installed connector, such as posting to Slack.',
}

// An object a human process generates without deciding on its states, which
// the person carrying it out fills in.
export type EntryObject = Quantity & {
  id: number
  name: string
  // The fields the person fills in, nested as the objects it is made of are.
  fields: Field[]
}

// A human process waiting for its decision during a run.
export type Review = {
  inputs: RunInput[]
  // The states the process's output links name, which it decides between.
  options: { state: number; object: string; name: string }[]
  // The objects the person fills in.
  entries: EntryObject[]
  // The roles that decide it, none when anyone does, and whether the person
  // looking may.
  handledBy: string[]
  canDecide: boolean
  // Null when there are no states to set, which ends the branch, unless
  // there are objects filled in. Resolves to whether the server took it.
  onDecide: (state: number | null, instructions: string, entries?: Entries) => Promise<boolean>
  // For a process going round a loop: what it asks, whether the process
  // goes on, instead of states to set; see loops.go.
  loop?: { question: string; onAnswer: (goOn: boolean) => Promise<boolean> }
  // What people said of it, and saying something, for those who may decide
  // it or edit the flow; see comments.go.
  comments?: { list: ReviewComment[]; canComment: boolean; onComment: (text: string) => Promise<ReviewComment[]> }
}

// Edits one process; mount with key={id} so switching processes resets the form.
export default function ProcessPanel({
  id,
  trashedFlow,
  initial,
  models,
  usedModels,
  mcpServers,
  skills,
  commands,
  credentials,
  lookupStructs,
  readOnly = false,
  readOnlyWhy,
  run,
  review,
  onChange,
  onZoomIn,
  flows,
  onFlowSaved,
  takes,
  generates,
  queries,
  onQuery,
  keeps,
  onKeepStored,
  shapes,
  onOpenMCPSettings,
  repositories,
  onOpenFlowSettings,
  onTry,
  onKindChange,
  onClose,
  onError,
}: {
  id: number
  // For a subflow process, the procedure it runs if that is in the trash.
  trashedFlow?: string
  initial: Fields
  // Models pi offers, or null while they load, and those the flow's other
  // agents use, which its picker lists first.
  models: Models | null
  usedModels: string[]
  // The MCP servers agents can use, or null while they load.
  mcpServers: MCPServer[] | null
  // The skills its agent may be given and the commands its prompt may name,
  // those its flow may use, or null while they load.
  skills: Skill[] | null
  commands: Skill[] | null
  // The credentials its agent or script may call services with, those its
  // flow may use, or null while they load.
  credentials: CredentialChoice[] | null
  // The shared structs whose records its agent may look up as it works,
  // those its flow may use, or null while they load.
  lookupStructs: LookupStruct[] | null
  // Shows the process without letting it change, such as as a past run's version has it,
  // and says why, and how to change it, if it can be.
  readOnly?: boolean
  readOnlyWhy?: string
  // How this process did in the run the board shows, if it ran there.
  run?: { id?: number; status?: RunStatus; output?: string; error?: string }
  review?: Review
  onChange: (fields: Fields) => void
  // Shows a flow process's board, or the flow a subflow process runs.
  onZoomIn: () => void
  // The flows a subflow process can run, null while they load, and the
  // names of the objects it takes and generates.
  flows: Flow[] | null
  // A subflow process's flow was saved, which brings its outcomes onto the board.
  onFlowSaved: () => void
  takes: string[]
  generates: string[]
  // Its input links an agent or script can take as queries of stored records.
  queries: QueryLink[]
  onQuery: (link: number, query: LinkQuery | null) => void
  // Its output links to shared objects it generates alone, which may leave
  // the records already stored as they are.
  keeps: KeepLink[]
  onKeepStored: (link: number, keep: boolean) => void
  // The shape of what each of those objects holds, by name; see shapeOf.
  shapes: Record<string, string>
  onOpenMCPSettings: () => void
  // The flow's repositories, which agents and scripts pick from.
  repositories: Repository[]
  onOpenFlowSettings: () => void
  // Opens the dialog trying an agent, script or connector process on its
  // own; see TrialDialog.
  onTry?: () => void
  // Whether switching it to another kind may go ahead, asked before it
  // switches, as that can delete its links; see mayChangeKind in Board.
  onKindChange?: (to: ProcessKind) => Promise<boolean>
  onClose: () => void
  onError: (err: unknown) => void
}) {
  const [name, setName] = useState(initial.name)
  const [kind, setKind] = useState(initial.kind)
  const [prompt, setPrompt] = useState(initial.prompt)
  const [script, setScript] = useState(initial.script)
  const [model, setModel] = useState(initial.model)
  const [thinking, setThinking] = useState(initial.thinking)
  const [recording, setRecording] = useState(initial.recording)
  const [settings, setSettings] = useState(initial.settings)
  const saved = useRef(initial)
  const pending = useRef<Partial<Fields> | null>(null)
  const timer = useRef<number>(undefined)
  const bodyRef = useRef<HTMLTextAreaElement>(null)

  const flush = () => {
    window.clearTimeout(timer.current)
    const patch = pending.current
    pending.current = null
    if (!patch) return
    const kindNow = saved.current.kind
    updateProcess(id, patch)
      .then(() => {
        if (kindNow === 'subflow' && (patch.kind !== undefined || patch.settings !== undefined)) onFlowSaved()
      })
      .catch(onError)
  }

  // Autosave shortly after typing stops, and flush whatever is left when the panel closes.
  useEffect(() => {
    const trimmed = name.trim()
    const patch: Partial<Fields> = {}
    if (trimmed !== '' && trimmed !== saved.current.name) patch.name = trimmed
    if (kind !== saved.current.kind) patch.kind = kind
    if (prompt !== saved.current.prompt) patch.prompt = prompt
    if (script !== saved.current.script) patch.script = script
    if (model !== saved.current.model) patch.model = model
    if (thinking !== saved.current.thinking) patch.thinking = thinking
    if (recording !== saved.current.recording) patch.recording = recording
    if (JSON.stringify(settings) !== JSON.stringify(saved.current.settings)) patch.settings = settings
    if (Object.keys(patch).length === 0) return

    saved.current = { ...saved.current, ...patch }
    pending.current = { ...pending.current, ...patch }
    onChange(saved.current)
    window.clearTimeout(timer.current)
    // A switch of kind, a click rather than typing, goes at once.
    if (patch.kind !== undefined) flush()
    else timer.current = window.setTimeout(flush, SAVE_DELAY_MS)
  }, [name, kind, prompt, script, model, thinking, recording, settings])

  // What is left goes to the panel's project, as the tab may show another
  // by the time it closes (inProject in api.ts).
  useEffect(() => {
    const project = currentProject()
    return () => inProject(project, flush)
  }, [])

  // What was typed is saved first, so undoing the switch keeps it. Only an
  // agent runs with Claude Code, so another kind goes back to pi with it.
  const switchKind = async (to: ProcessKind) => {
    if (to === kind) return
    flush()
    if (onKindChange && !(await onKindChange(to))) return
    setKind(to)
    if (to !== 'agent') setSettings(({ harness: _, ...rest }) => rest)
  }

  // The coding agent an agent runs with, offered while the worker has both
  // or the process is set to one it hasn't, so it can be switched back.
  // Switching to Claude Code drops a model it can't use and thinks at the
  // effort it would run at, as one change; see switchHarness.
  const harness = harnessOf(settings.harness)
  const claude = kind === 'agent' && harness === 'claude'
  const showsHarness = kind === 'agent' && (offersClaude(models) || claude)
  const pickHarness = (to: '' | 'claude') => {
    if (to === harness) return
    const next = switchHarness(to, { settings, model, thinking }, models)
    setSettings(next.settings)
    setModel(next.model)
    setThinking(next.thinking)
  }
  const help = useHelp()

  // Absent means every repository, so unpicking the last one keeps [].
  const repositoryPicker = (
    <RepositoryPicker
      repositories={repositories}
      selected={settings.repositories}
      readOnly={readOnly}
      onChange={(names) =>
        setSettings(({ repositories: _, ...rest }) => (names === undefined ? rest : { ...rest, repositories: names }))
      }
      onOpenSettings={onOpenFlowSettings}
    />
  )

  const credentialPicker = (
    <CredentialPicker
      credentials={credentials}
      selected={settings.credentials ?? []}
      readOnly={readOnly}
      onChange={(ids) => setSettings(({ credentials: _, ...rest }) => (ids.length > 0 ? { ...rest, credentials: ids } : rest))}
    />
  )

  // Both bodies are kept, so switching type back and forth loses nothing.
  // Settings that can't be changed take no focus, which would show them as
  // being edited.
  useEffect(() => {
    if (!readOnly) bodyRef.current?.focus()
  }, [kind, readOnly])
  useGrowing(bodyRef, kind === 'script' ? script : prompt, kind, readOnly)

  // What the settings pick by id, by name, for the lines of a group folded
  // or of settings that can't be changed.
  const names: SettingNames = useMemo(
    () => ({
      skills: skills && new Map(skills.map((s) => [s.id, s.name])),
      credentials: credentials && new Map(credentials.map((c) => [c.id, c.name])),
      mcpServers: mcpServers && new Map(mcpServers.map((s) => [s.id, s.name])),
      lookup: lookupStructs && new Map(lookupStructs.map((s) => [s.id, s.name])),
    }),
    [skills, credentials, mcpServers, lookupStructs],
  )
  const limits = limitRows(kind, settings, { rounds: DEFAULT_ROUNDS, loops: DEFAULT_LOOPS })
  const waits = waitRows(kind, settings)
  const tries = onTry !== undefined && !readOnly && (kind === 'agent' || kind === 'script' || kind === 'connector')

  return (
    <aside className="panel" onKeyDown={(e) => e.key === 'Escape' && onClose()}>
      <header className="panel-header">
        <h2>Process{readOnly && <span className="run-badge">read-only</span>}</h2>
        <div className="panel-header-actions">
          {tries && (
            <button
              className="panel-header-button"
              // What is typed goes first, so the trial runs it.
              onClick={() => {
                flush()
                onTry?.()
              }}
              title="Run only this process, on inputs you give it, without running the flow before or after it"
            >
              Try this process…
            </button>
          )}
          <button className="panel-close" onClick={onClose} aria-label="Close panel">
            ×
          </button>
        </div>
      </header>
      {readOnly && readOnlyWhy && <p className="panel-note panel-read-only">{readOnlyWhy}</p>}
      {!readOnly && (
        <Hint id={`panel-process-${kind}`} className="panel-hint">
          {KIND_HELP[kind]}
        </Hint>
      )}
      {readOnly ? (
        <SettingLines
          rows={[
            ['Name', name],
            ['Type', KINDS.find((k) => k.value === kind)?.label ?? kind],
            ...(kind === 'agent' ? agentRows(claude, modelText(models, model, harness), claude ? claudeEffort(thinking) : thinking) : []),
          ]}
        />
      ) : (
        <>
          <label className="panel-field">
            <span>Name</span>
            <input value={name} onChange={(e) => setName(e.target.value)} />
            {name.trim() === '' && <small className="panel-warning">Name can't be empty.</small>}
          </label>
          <div className="panel-field" role="radiogroup" aria-label="Type">
            <span>Type</span>
            <div className="segmented process-kinds">
              {KINDS.map((k) => (
                <button
                  key={k.value}
                  role="radio"
                  aria-checked={kind === k.value}
                  className={kind === k.value ? 'selected' : ''}
                  onClick={() => void switchKind(k.value)}
                >
                  {k.label}
                </button>
              ))}
            </div>
          </div>
          {showsHarness && (
            <>
              <div className="panel-field">
                <span className="help-head">
                  <span id="process-harness">Runs with</span>
                  {help.button('harness', 'Runs with')}
                </span>
                <div className="segmented" role="radiogroup" aria-labelledby="process-harness">
                  {HARNESSES.map((h) => (
                    <button
                      key={h}
                      role="radio"
                      aria-checked={harness === h}
                      className={harness === h ? 'selected' : ''}
                      onClick={() => pickHarness(h)}
                    >
                      {harnessName(h)}
                    </button>
                  ))}
                </div>
                {claude && models !== null && !offersClaude(models) && (
                  <small className="panel-warning">The worker doesn't offer Claude Code, so this process fails until it runs with pi.</small>
                )}
              </div>
              {help.note(
                'harness',
                <>
                  The coding agent that carries the process out. pi runs any model offered here. Claude Code takes only
                  models of providers speaking Anthropic's API and Claude's models on Bedrock, and an effort level rather
                  than thinking; switching to it drops a model it can't use, for the default, Claude Code's own if an admin picked one in
                  Settings, under Model providers. It has no web search here. Both get the same prompt,
                  inputs, repositories, skills, MCP servers and credentials, hand in what the process generates the
                  same way, and show what they did in the step's Terminal.
                </>,
              )}
            </>
          )}
          {kind === 'agent' && (
            <div className="panel-row">
              <div className="panel-field">
                <span id="process-model">Model</span>
                <ModelPicker models={models} value={model} used={usedModels} harness={harness} labelledBy="process-model" onChange={setModel} />
              </div>
              <label className="panel-field">
                <span>{claude ? 'Effort' : 'Thinking'}</span>
                <select value={thinking} onChange={(e) => setThinking(e.target.value as ThinkingLevel | '')}>
                  <option value="">Default</option>
                  {/* A level Claude Code doesn't take, such as one imported, shows as it runs it. */}
                  {claude && thinking !== '' && !CLAUDE_EFFORTS.includes(thinking) && (
                    <option value={thinking}>
                      {thinking}, run as {claudeEffort(thinking)}
                    </option>
                  )}
                  {(claude ? CLAUDE_EFFORTS : THINKING_LEVELS).map((t) => (
                    <option key={t} value={t}>
                      {t}
                    </option>
                  ))}
                </select>
              </label>
            </div>
          )}
        </>
      )}
      {kind === 'connector' ? (
        <ConnectorFields
          key="connector"
          servers={mcpServers}
          settings={settings.connector}
          takes={takes}
          readOnly={readOnly}
          onChange={(connector) =>
            setSettings(({ connector: _, ...rest }) => (connector === undefined ? rest : { ...rest, connector }))
          }
          onError={onError}
        />
      ) : kind === 'flow' ? (
        <div key="flow" className="panel-field">
          <p className="panel-note">
            Made of processes on a board of its own. The objects it takes show at the board's start, the ones it
            generates at its end.
          </p>
          {readOnly ? (
            <SettingLines rows={[['Each time it runs', recording ? 'recorded as a run of its own' : 'part of the run it is in']]} />
          ) : (
            <label className="panel-check">
              <input type="checkbox" checked={recording} onChange={(e) => setRecording(e.target.checked)} />
              <span>Record each time it runs as a run of its own</span>
            </label>
          )}
          <button className="panel-button" onClick={onZoomIn}>
            Open its board
          </button>
        </div>
      ) : kind === 'subflow' ? (
        <SubflowFields
          key="subflow"
          flows={flows}
          flow={settings.flow}
          trashed={trashedFlow !== undefined && settings.flow === initial.settings.flow ? trashedFlow : undefined}
          takes={takes}
          generates={generates}
          shapes={shapes}
          readOnly={readOnly}
          onChange={(flow) => setSettings(({ flow: _, ...rest }) => (flow === undefined ? rest : { ...rest, flow }))}
          onOpen={onZoomIn}
          onError={onError}
        />
      ) : kind === 'agent' ? (
        readOnly ? (
          <BodyText key="agent" label="Prompt" text={prompt} />
        ) : (
          <label key="agent" className="panel-field panel-body">
            <span>Prompt</span>
            <PromptEditor
              textareaRef={bodyRef}
              readOnly={false}
              value={prompt}
              commands={commands}
              placeholder={commands?.length ? 'Describe what this process should do… Type / for a command.' : 'Describe what this process should do…'}
              onChange={setPrompt}
            />
          </label>
        )
      ) : kind === 'human' ? (
        // The prompt doubles as the person's instructions; switching kinds keeps it.
        readOnly ? (
          <BodyText key="human" label="Instructions for the person" text={prompt} />
        ) : (
          <label key="human" className="panel-field panel-body">
            <span>Instructions for the person</span>
            <textarea
              ref={bodyRef}
              value={prompt}
              placeholder="What should the person check before deciding, or fill in?"
              onChange={(e) => setPrompt(e.target.value)}
            />
          </label>
        )
      ) : readOnly ? (
        <BodyText key="script" label="Script" text={script} code />
      ) : (
        <label key="script" className="panel-field panel-body">
          <span>Script</span>
          <textarea
            ref={bodyRef}
            value={script}
            placeholder={SCRIPT_PLACEHOLDER}
            spellCheck={false}
            onChange={(e) => setScript(e.target.value)}
          />
        </label>
      )}
      {(kind === 'agent' || kind === 'script') && <TakesLine kind={kind} takes={takes} generates={generates} />}
      {kind === 'script' && !readOnly && (
        <small className="panel-note">
          Runs with bash, curl and jq. Each object it takes is a file in <code>$INPUTS</code>, named after the object
          with spaces as underscores. What it prints is its output; a list of items is a JSON array. A non-zero exit
          fails it. With repositories, it runs in their workspace, <code>$WORKSPACE</code>, on the branch{' '}
          <code>$BRANCH</code>. In a scheduled run, <code>$SINCE</code> (or <code>$LAST_RUN</code>) is when the
          schedule's last run that got through started, as a Unix timestamp, empty if none did. Each credential it
          picks is at <code>$CREDENTIAL_NAME_URL</code>, called with{' '}
          <code>Authorization: Bearer $CREDENTIALS_TOKEN</code>.
        </small>
      )}
      {kind === 'agent' && !readOnly && (
        <small className="panel-note">
          In a scheduled run, <code>$SINCE</code> (or <code>$LAST_RUN</code>) in the prompt is filled in with when the
          schedule's last run that got through started, as a Unix timestamp, as a script gets it; empty if none did.
        </small>
      )}
      {(kind === 'agent' || kind === 'script') && (
        <SettingsGroup key={`uses-${kind}`} title="Can use" summary={canUseSummary(kind, settings, names, repositories.length)}>
          {readOnly ? (
            <SettingLines rows={canUseRows(kind, settings, names, repositories.length)} />
          ) : (
            <>
              {kind === 'agent' && (
                <SkillPicker
                  skills={skills}
                  selected={settings.skills ?? []}
                  readOnly={false}
                  onChange={(ids) => setSettings(({ skills: _, ...rest }) => (ids.length > 0 ? { ...rest, skills: ids } : rest))}
                />
              )}
              {credentialPicker}
              {kind === 'agent' && (
                <MCPServerPicker
                  servers={mcpServers}
                  selected={settings.mcpServers ?? []}
                  tools={settings.mcpTools ?? {}}
                  readOnly={false}
                  onChange={(ids) =>
                    setSettings(({ mcpServers: _, ...rest }) => (ids.length > 0 ? { ...rest, mcpServers: ids } : rest))
                  }
                  onToolsChange={(tools) =>
                    setSettings(({ mcpTools: _, ...rest }) => (Object.keys(tools).length > 0 ? { ...rest, mcpTools: tools } : rest))
                  }
                  onOpenSettings={onOpenMCPSettings}
                />
              )}
              {kind === 'agent' && (
                <LookupPicker
                  structs={lookupStructs}
                  selected={settings.lookup ?? []}
                  onChange={(ids) => setSettings(({ lookup: _, ...rest }) => (ids.length > 0 ? { ...rest, lookup: ids } : rest))}
                />
              )}
              {repositoryPicker}
              {kind === 'agent' && (
                <label
                  className="panel-check"
                  title="Its prompt then holds the flow written out as sentences (OPL), so the agent knows where its work comes from and where it goes"
                >
                  <input
                    type="checkbox"
                    checked={Boolean(settings.describeFlow)}
                    onChange={(e) =>
                      setSettings(({ describeFlow: _, ...rest }) => (e.target.checked ? { ...rest, describeFlow: true } : rest))
                    }
                  />
                  <span>Describe the whole flow in its prompt</span>
                </label>
              )}
            </>
          )}
        </SettingsGroup>
      )}
      {(((kind === 'agent' || kind === 'script') && queries.length > 0) || keeps.length > 0) &&
        (readOnly ? (
          <div className="panel-queries">
            <span className="panel-label">Stored records</span>
            <SettingLines
              rows={[
                ...(kind === 'agent' || kind === 'script' ? queries.map((q): [string, string] => [q.object, queryText(q)]) : []),
                ...keeps.map((k): [string, string] => [`Writes ${k.object}`, keepText(k)]),
              ]}
            />
          </div>
        ) : (
          <div className="panel-queries">
            <span className="panel-label">Stored records</span>
            {(kind === 'agent' || kind === 'script') &&
              queries.map((q) => <QueryLinkFields key={q.link} q={q} process={name} readOnly={false} onQuery={onQuery} />)}
            {keeps.map((k) => (
              <KeepStoredField key={k.link} k={k} onKeepStored={onKeepStored} />
            ))}
          </div>
        ))}
      {kind === 'human' && (
        <SettingsGroup
          key="waits"
          title="While it waits"
          summary={changedSummary(waits, 'no reminders, time limit or handing on')}
        >
          {readOnly ? (
            <SettingLines rows={waits} />
          ) : (
            <div className="panel-row panel-durations">
              <DurationSetting
                label="Remind every"
                title="How often whoever may decide it is reminded while it waits, such as 4h or 1d, but never once it fails; never when empty"
                value={settings.remindAfter}
                readOnly={false}
                onChange={(remindAfter) =>
                  setSettings(({ remindAfter: _, ...rest }) => (remindAfter === undefined ? rest : { ...rest, remindAfter }))
                }
              />
              <DurationSetting
                label="Fail after"
                title="The longest it waits with nobody deciding before it fails, such as 2d; never when empty. Drag from this process onto another to run that one when it fails."
                value={settings.waitAtMost}
                readOnly={false}
                onChange={(waitAtMost) =>
                  setSettings(({ waitAtMost: _, ...rest }) => (waitAtMost === undefined ? rest : { ...rest, waitAtMost }))
                }
              />
              <DurationSetting
                label="Hand on after"
                title="How long it waits with nobody deciding before the roles below may decide it too, and are told so, such as 1d; never when empty"
                value={settings.escalateAfter}
                readOnly={false}
                onChange={(escalateAfter) =>
                  setSettings(({ escalateAfter: _, ...rest }) => (escalateAfter === undefined ? rest : { ...rest, escalateAfter }))
                }
              />
              <RolesSetting
                label="Hand on to"
                title="The roles that may decide it too once it has waited that long, such as Lead, Finance; those who decide it now still may"
                value={settings.escalateTo}
                readOnly={false}
                onChange={(escalateTo) =>
                  setSettings(({ escalateTo: _, ...rest }) => (escalateTo === undefined ? rest : { ...rest, escalateTo }))
                }
              />
            </div>
          )}
        </SettingsGroup>
      )}
      {kind !== 'human' && (
        <SettingsGroup
          key={`limits-${kind}`}
          title="Limits"
          summary={changedSummary(limits, 'all at their defaults')}
        >
          {readOnly ? (
            <SettingLines rows={limits} />
          ) : (
            <div className="panel-limits">
              {kind === 'agent' && (
                <NumberSetting
                  label="Rounds"
                  title="When this agent decides states of what it reviews: how many times it runs in a run before sending the work back fails it"
                  value={settings.rounds}
                  fallback={DEFAULT_ROUNDS}
                  min={1}
                  max={MAX_ROUNDS}
                  readOnly={false}
                  onChange={(rounds) => setSettings(({ rounds: _, ...rest }) => (rounds === undefined ? rest : { ...rest, rounds }))}
                />
              )}
              {(kind === 'agent' || kind === 'script' || kind === 'connector') && (
                <>
                  <NumberSetting
                    label="Loops"
                    title="How many times it may run round a loop with no person deciding in between, such as a failure connection leading back to it, before someone is asked whether it goes on"
                    value={settings.loops}
                    fallback={DEFAULT_LOOPS}
                    min={1}
                    max={MAX_LOOPS}
                    readOnly={false}
                    onChange={(loops) => setSettings(({ loops: _, ...rest }) => (loops === undefined ? rest : { ...rest, loops }))}
                  />
                  <NumberSetting
                    label="Timeout (s)"
                    title="How long a step may take before it fails, in seconds; the worker's own limit when empty"
                    value={settings.timeout}
                    fallback="the worker's"
                    min={1}
                    max={MAX_TIMEOUT}
                    readOnly={false}
                    onChange={(timeout) => setSettings(({ timeout: _, ...rest }) => (timeout === undefined ? rest : { ...rest, timeout }))}
                  />
                  <NumberSetting
                    label="Retries"
                    title="How many more times a failed step is tried before it fails for good; a stopped step isn't. Drag from this process onto another to run that one when it fails."
                    value={settings.retries}
                    fallback={0}
                    min={0}
                    max={MAX_RETRIES}
                    readOnly={false}
                    onChange={(retries) => setSettings(({ retries: _, ...rest }) => (retries === undefined ? rest : { ...rest, retries }))}
                  />
                </>
              )}
              <NumberSetting
                label="Needs"
                title="How many of the objects it takes without waiting for a state must come, holding their conditions, before it runs; all of them when empty. The rest that come later are left."
                value={settings.quorum}
                fallback="all inputs"
                min={1}
                max={99}
                readOnly={false}
                onChange={(quorum) => setSettings(({ quorum: _, ...rest }) => (quorum === undefined ? rest : { ...rest, quorum }))}
              />
            </div>
          )}
        </SettingsGroup>
      )}
      {review && <ReviewForm review={review} />}
      {run?.status === 'active' && <p className="panel-note">{run.id === undefined ? 'Running…' : `Running in run #${run.id}; its step there says for how long.`}</p>}
      {run?.error &&
        (run.status === 'duplicate' ? (
          <div className="panel-run">
            <span>Already processed; the run was terminated</span>
            <pre>{run.error}</pre>
          </div>
        ) : run.status === 'skipped' ? (
          <div className="panel-run">
            <span>Skipped</span>
            <pre>{run.error}</pre>
          </div>
        ) : (
          <div className="panel-run">
            <span>{run.id === undefined ? 'Last run failed' : `Failed in run #${run.id}`}</span>
            <pre className="failed">{run.error}</pre>
          </div>
        ))}
      {run?.output && (
        <div className="panel-run">
          <Data
            label={
              run.id === undefined
                ? kind === 'human'
                  ? 'Last decision'
                  : 'Last run output'
                : `${kind === 'human' ? 'Decision' : 'Output'} in run #${run.id}`
            }
            text={run.output}
          />
        </div>
      )}
    </aside>
  )
}

// Grows the process's prompt, script or instructions with their text, from
// the few lines its CSS gives it at least to the most it allows, past which
// it scrolls; again as the panel is made wider or narrower.
function useGrowing(ref: RefObject<HTMLTextAreaElement | null>, text: string, kind: ProcessKind, readOnly: boolean) {
  useLayoutEffect(() => {
    const el = ref.current
    if (!el) return
    let width = -1
    const fit = () => {
      // Shrinking it first would scroll the panel back up when it is short.
      const panel = el.closest('.panel')
      const top = panel?.scrollTop ?? 0
      el.style.height = 'auto'
      el.style.height = `${el.scrollHeight + el.offsetHeight - el.clientHeight}px`
      if (panel) panel.scrollTop = top
    }
    const observer = new ResizeObserver(() => {
      if (el.clientWidth === width) return
      width = el.clientWidth
      fit()
    })
    width = el.clientWidth
    fit()
    observer.observe(el)
    return () => observer.disconnect()
  }, [text, kind, readOnly])
}

// Settings as names and values, where they can't be changed.
function SettingLines({ rows }: { rows: [string, string][] }) {
  return (
    <dl className="data-fields panel-lines">
      {rows.map(([name, value]) => (
        <div key={name} className={atDefault(value) ? 'at-default' : undefined}>
          <dt>{name}</dt>
          <dd>{value}</dd>
        </div>
      ))}
    </dl>
  )
}

// A process's prompt, script or instructions where they can't be changed: a
// text to read, not a box to type in.
function BodyText({ label, text, code = false }: { label: string; text: string; code?: boolean }) {
  return (
    <div className="panel-field">
      <span>{label}</span>
      {text.trim() === '' ? <p className="panel-note">None written.</p> : <pre className={`panel-text${code ? ' code' : ''}`}>{text}</pre>}
    </div>
  )
}

// What an agent or script gets and what it must hand back, as the board's
// links draw them, so its prompt or script can be written to them.
function TakesLine({ kind, takes, generates }: { kind: 'agent' | 'script'; takes: string[]; generates: string[] }) {
  const list = (names: string[]) =>
    names.map((n, i) => (
      <Fragment key={i}>
        {i > 0 && ', '}
        <strong>{n}</strong>
      </Fragment>
    ))
  return (
    <p className="panel-io">
      {takes.length === 0 ? (
        'Takes nothing'
      ) : (
        <>
          Takes {list(takes)}
          {kind === 'script' && (
            <>
              {' '}
              in <code>$INPUTS</code>
            </>
          )}
        </>
      )}
      {' · '}
      {generates.length === 0 ? (
        'hands in nothing; link it to an object for it to generate'
      ) : (
        <>
          {kind === 'script' ? 'prints' : 'hands in'} {list(generates)}
        </>
      )}
    </p>
  )
}

// A group of settings under a heading, open at first so what can be set
// shows; folded, its line says what is set, so nothing picked is out of
// sight. Mount with a key per kind, as what it holds changes with it.
function SettingsGroup({ title, summary, children }: { title: string; summary: string; children: ReactNode }) {
  const [open, setOpen] = useState(true)
  return (
    <details className="settings-group" open={open} onToggle={(e) => setOpen(e.currentTarget.open)}>
      <summary>
        <span className="settings-group-title">{title}</span>
        {!open && <span className="settings-group-summary">{summary}</span>}
      </summary>
      <div className="settings-group-body">{children}</div>
    </details>
  )
}

// What a link taking stored records takes, said in a line.
function queryText(q: QueryLink): string {
  if (q.query === null) return 'the object in the run'
  const parts = [`stored records${q.query.where ? ` where ${q.query.where}` : ''}`]
  if (q.query.search) parts.push(`found by ${q.query.search}`)
  parts.push(q.query.state ? `in ${q.query.state}` : 'in any state')
  parts.push(q.query.like?.trim() ? `most like ${q.query.like} first` : q.query.oldest ? 'oldest first' : 'newest first')
  parts.push(`at most ${q.query.limit ?? 20}`)
  return parts.join(', ')
}

// An input link to a persistent or shared object, which can take the object's stored
// records instead of the object in the run; see queries.go.
export type QueryLink = {
  link: number
  object: string
  // The object's states, by name, to pick which records by.
  states: string[]
  // Whether it is a shared struct's copy, whose records a search finds,
  // and the struct, whose fields the search suggests.
  shared: boolean
  struct: number | null
  query: LinkQuery | null
}

// An output link to a shared object the process generates alone, which may
// leave the records already stored as they are; see shared.go.
export type KeepLink = {
  link: number
  object: string
  keepStored: boolean
}

// What a process generating a shared object does with the records already
// stored, said in a line.
function keepText(k: KeepLink): string {
  return k.keepStored ? 'adds new records only, leaving those already stored as they are' : 'adds new records and refreshes those already stored'
}

// Whether a process generating a shared object leaves the records already
// stored as they are, with what that means behind a ? beside it.
function KeepStoredField({ k, onKeepStored }: { k: KeepLink; onKeepStored: (link: number, keep: boolean) => void }) {
  const help = useHelp()
  return (
    <div className="query-link">
      <div className="help-head">
        <label className="panel-check">
          <input type="checkbox" checked={k.keepStored} onChange={(e) => onKeepStored(k.link, e.target.checked)} />
          <span>Leave {k.object} records already stored as they are</span>
        </label>
        {help.button('keep', 'leaving stored records as they are')}
      </div>
      {help.note(
        'keep',
        <>
          {k.object} records are told apart by their unique attributes. When this process generates one holding a unique value a stored record
          holds already, it refreshes that record&apos;s fields, keeping its state, so a flow syncing tickets keeps them up to date. Ticked, it
          adds only the records that are new and leaves the others as they were: their fields, state, history and when they were last written,
          as an import fetching the same tickets again should. Each process writing {k.object} says so for itself, so an import can leave
          records be while another flow refreshes them.
        </>,
      )}
    </div>
  )
}

// A query's text setting, saved as it loses the focus if it changed; empty
// leaves it out. Its name has a ? beside it unfolding how to write it. With
// onOpen, it is written in the query's dialog instead, which a click or
// Enter opens.
function QueryTextField({
  label,
  placeholder,
  value,
  readOnly,
  onSave,
  onOpen,
  help,
  helpKey,
  helpText,
}: {
  label: string
  placeholder: string
  value: string | undefined
  readOnly: boolean
  onSave: (v: string | undefined) => void
  onOpen?: () => void
  help: ReturnType<typeof useHelp>
  helpKey: string
  helpText: ReactNode
}) {
  const id = useId()
  const [text, setText] = useState(value ?? '')
  useEffect(() => setText(value ?? ''), [value])
  return (
    <>
      <div className="panel-field">
        <span className="help-head">
          <label htmlFor={id}>{label}</label>
          {help.button(helpKey, label)}
        </span>
        <input
          id={id}
          type="text"
          className={onOpen ? 'query-open-field' : undefined}
          value={text}
          placeholder={placeholder}
          readOnly={readOnly || onOpen !== undefined}
          title={onOpen && 'Write it beside the records it finds'}
          onClick={onOpen}
          onKeyDown={(e) => onOpen && e.key === 'Enter' && (e.preventDefault(), onOpen())}
          onChange={(e) => setText(e.target.value)}
          onBlur={() => !onOpen && text.trim() !== (value ?? '') && onSave(text.trim() || undefined)}
        />
      </div>
      {help.note(helpKey, helpText)}
    </>
  )
}

function QueryLinkFields({
  q,
  process,
  readOnly,
  onQuery,
}: {
  q: QueryLink
  // The process querying, by name.
  process: string
  readOnly: boolean
  onQuery: (link: number, query: LinkQuery | null) => void
}) {
  const query = q.query
  const help = useHelp()
  // Whether the query is being written beside the records it selects.
  const [trying, setTrying] = useState(false)
  const tryIt = readOnly ? undefined : () => setTrying(true)
  const set = (patch: LinkQuery) => onQuery(q.link, { ...query, ...patch })
  const ranked = Boolean(query?.like?.trim())
  return (
    <div className="query-link">
      <label
        className="panel-check"
        title="Rather than wait for the object in this run, take what runs that ended done stored of it, as a list"
      >
        <input type="checkbox" checked={query !== null} disabled={readOnly} onChange={(e) => onQuery(q.link, e.target.checked ? {} : null)} />
        <span>Look up stored {q.object}</span>
      </label>
      {query && (
        <>
          <QueryTextField
            label="Where"
            placeholder='score >= 4 and kind == "bug"'
            value={query.where}
            readOnly={readOnly}
            onSave={(where) => set({ where })}
            help={help}
            helpKey="where"
            helpText={
              <>
                A rule the records&apos; fields must hold, written as a state&apos;s: comparisons joined by <code>and</code>, such as{' '}
                <code>score &gt;= 4 and kind == &quot;bug&quot;</code>. The operators are <code>==</code>, <code>!=</code>,{' '}
                <code>&lt;</code>, <code>&lt;=</code>, <code>&gt;</code>, <code>&gt;=</code> and <code>contains</code>, which finds text
                in text or an item in a list. A field of a part is <code>part.field</code>, and a value that isn&apos;t JSON is text.
                Empty takes them all.
              </>
            }
          />
          {q.shared && (
            <QueryTextField
              label="Search"
              placeholder="state:open @created:>now-7d"
              value={query.search}
              readOnly={readOnly}
              onSave={(search) => set({ search })}
              onOpen={tryIt}
              help={help}
              helpKey="search"
              helpText={
                <>
                  Written as on {q.object}&apos;s Records page; clicking it opens it beside the records it finds, what the page lists
                  being what the query reads.
                  A word finds the records holding it in any field, <code>&quot;a phrase&quot;</code> too; <code>@summary:login</code>{' '}
                  matches a field&apos;s value, ignoring case, with <code>*</code> for any text; <code>-@priority:low</code> (or{' '}
                  <code>NOT</code>) leaves out what matches; <code>state:(new OR open)</code> takes either, as <code>OR</code> and
                  brackets do; <code>@points:&gt;3</code> and <code>@points:[1 TO 5]</code> compare; <code>@created:&gt;now-7d</code>{' '}
                  is a time, minutes, hours, days or weeks ago (<code>m</code>, <code>h</code>, <code>d</code>, <code>w</code>), for{' '}
                  <code>updated</code> and fields typed Date and time; <code>@owner:*</code> has any value; and{' '}
                  <code>@ticket.state:open</code> reaches through a reference. <code>{'{@Incoming.component}'}</code> puts in a value of
                  what the process takes, quoted for you, so don&apos;t quote it. Its <code>state:</code> terms tell a task board which
                  states this flow takes.
                </>
              }
            />
          )}
          <QueryTextField
            label="Most like"
            placeholder="{@Incoming.summary} {@Incoming.description}"
            value={query.like}
            readOnly={readOnly}
            onSave={(like) => set({ like })}
            help={help}
            helpKey="like"
            helpText={
              <>
                Ranks the records it selects by the words they share with this, rarer words counting more, and hands in the most like
                first; a record sharing no word with it isn&apos;t taken. Name the text fields of what the process takes, such as{' '}
                <code>{'{@Incoming.summary} {@Incoming.description}'}</code>, rather than <code>{'{@Incoming}'}</code> whole, whose
                dates and numbers nearly every record shares; plain words work too. It matches words alone, so sign-in isn&apos;t
                login: have the agent judge what it gets, and raise At most to give it more. It leaves out the record this run works
                on, and when At most cuts what it selected, the step is told how many it selected.
              </>
            }
          />
          <div className="panel-row">
            <select aria-label="In which state" value={query.state ?? ''} disabled={readOnly} onChange={(e) => set({ state: e.target.value || undefined })}>
              <option value="">In any state</option>
              {q.states.map((s) => (
                <option key={s} value={s}>
                  In {s}
                </option>
              ))}
            </select>
            {!ranked && (
              <select
                aria-label="Which first"
                value={query.oldest ? 'oldest' : 'newest'}
                disabled={readOnly}
                onChange={(e) => set({ oldest: e.target.value === 'oldest' || undefined })}
              >
                <option value="newest">Newest first</option>
                <option value="oldest">Oldest first</option>
              </select>
            )}
            <NumberSetting
              label="At most"
              title="How many records it takes"
              value={query.limit}
              fallback={20}
              min={1}
              max={100}
              readOnly={readOnly}
              onChange={(limit) => set({ limit })}
            />
          </div>
          {tryIt && (
            <button className="link-button query-try" onClick={tryIt} title="See the records the query hands in, as you write it">
              Try it on the stored records…
            </button>
          )}
          {trying && query && (
            <QueryDialog q={q} process={process} onSave={(saved) => onQuery(q.link, saved)} onClose={() => setTrying(false)} />
          )}
        </>
      )}
    </div>
  )
}

// A whole number a process's settings may hold, from min to max; empty
// leaves it out, which means fallback, as its placeholder says. What is typed
// shows as it is, and only a number in range is saved.
function NumberSetting({
  label,
  title,
  value,
  fallback,
  min,
  max,
  readOnly,
  onChange,
}: {
  label: string
  title: string
  value: number | undefined
  fallback: number | string
  min: number
  max: number
  readOnly: boolean
  onChange: (n: number | undefined) => void
}) {
  const [text, setText] = useState(value === undefined ? '' : String(value))
  useEffect(() => {
    setText((t) => (Number(t) === value || (t === '' && value === undefined) ? t : value === undefined ? '' : String(value)))
  }, [value])
  return (
    <label className="panel-field" title={title}>
      <span>
        {label}{' '}
        <span className="panel-help" aria-hidden="true">
          ?
        </span>
      </span>
      <input
        type="number"
        min={min}
        max={max}
        value={text}
        placeholder={`${fallback} (default)`}
        readOnly={readOnly}
        onChange={(e) => {
          setText(e.target.value)
          if (e.target.value === '') return onChange(undefined)
          const n = Number(e.target.value)
          if (Number.isInteger(n) && n >= min && n <= max) onChange(n)
        }}
      />
    </label>
  )
}

// A duration as written: days, hours, minutes and seconds, such as 4h or
// 1d 12h, or seconds alone; null if it isn't one.
function parseDuration(text: string): number | null {
  const t = text.trim().toLowerCase()
  if (/^\d+$/.test(t)) return Number(t)
  if (!/^(\d+\s*[dhms]\s*)+$/.test(t)) return null
  const size: Record<string, number> = { d: 86400, h: 3600, m: 60, s: 1 }
  let total = 0
  for (const [, n, unit] of t.matchAll(/(\d+)\s*([dhms])/g)) total += Number(n) * size[unit]
  return total
}

// The durations a setting offers to pick, in seconds, and what each is called.
const DURATION_CHOICES: [number, string][] = [
  [15 * 60, '15 minutes'],
  [30 * 60, '30 minutes'],
  [60 * 60, '1 hour'],
  [4 * 3600, '4 hours'],
  [8 * 3600, '8 hours'],
  [86400, '1 day'],
  [2 * 86400, '2 days'],
  [7 * 86400, '1 week'],
]

// How a duration of one's own is written.
const DURATION_HELP = 'Days, hours, minutes and seconds, such as 90m, 4h or 1d 12h: d for days, h hours, m minutes, s seconds.'

// A setting holding a duration in seconds, none for never: one of the
// usual ones picked, or Other to write one's own as parseDuration takes it,
// which, emptied, gives way to the picker again.
function DurationSetting({
  label,
  title,
  value,
  readOnly,
  onChange,
}: {
  label: string
  title: string
  value: number | undefined
  readOnly: boolean
  onChange: (seconds: number | undefined) => void
}) {
  const offered = (v: number | undefined) => v === undefined || DURATION_CHOICES.some(([s]) => s === v)
  const [own, setOwn] = useState(!offered(value))
  const [text, setText] = useState(value === undefined ? '' : durationText(value))
  useEffect(() => {
    if (!offered(value)) setOwn(true)
    setText((t) =>
      parseDuration(t) === (value ?? null) || (t.trim() === '' && value === undefined)
        ? t
        : value === undefined
          ? ''
          : durationText(value),
    )
  }, [value])
  const seconds = parseDuration(text)
  const invalid = own && text.trim() !== '' && (seconds === null || seconds < 1 || seconds > MAX_WAIT)
  return (
    <div className="panel-field duration-setting">
      <span title={title}>
        {label}{' '}
        <span className="panel-help" title={`${title}. ${DURATION_HELP}`} aria-label={`${title}. ${DURATION_HELP}`}>
          ?
        </span>
      </span>
      <select
        aria-label={label}
        title={title}
        value={own ? 'own' : String(value ?? '')}
        disabled={readOnly}
        onChange={(e) => {
          if (e.target.value === 'own') {
            setOwn(true)
            return
          }
          setOwn(false)
          onChange(e.target.value === '' ? undefined : Number(e.target.value))
        }}
      >
        <option value="">Never</option>
        {DURATION_CHOICES.map(([s, name]) => (
          <option key={s} value={s}>
            {name}
          </option>
        ))}
        <option value="own">Other…</option>
      </select>
      {own && (
        <>
          <input
            type="text"
            aria-label={`${label}, written out`}
            value={text}
            placeholder="Such as 90m, 4h or 1d 12h"
            readOnly={readOnly}
            autoFocus={!readOnly && value === undefined}
            aria-invalid={invalid || undefined}
            onChange={(e) => {
              setText(e.target.value)
              if (e.target.value.trim() === '') return onChange(undefined)
              const n = parseDuration(e.target.value)
              if (n !== null && n >= 1 && n <= MAX_WAIT) onChange(n)
            }}
            onBlur={() => {
              // Emptied, it is never again, picked from the list.
              if (text.trim() === '') setOwn(false)
            }}
          />
          <small className={invalid ? 'panel-warning' : 'panel-note'}>
            {invalid ? `Not a duration from 1 second to a year. ${DURATION_HELP}` : DURATION_HELP}
          </small>
        </>
      )}
    </div>
  )
}

// Roles typed as a list separated by commas; none when empty.
function RolesSetting({
  label,
  title,
  value,
  readOnly,
  onChange,
}: {
  label: string
  title: string
  value: string[] | undefined
  readOnly: boolean
  onChange: (roles: string[] | undefined) => void
}) {
  const parse = (t: string) => {
    const roles = t
      .split(',')
      .map((r) => r.trim())
      .filter(Boolean)
    return roles.length > 0 ? roles : undefined
  }
  const [text, setText] = useState((value ?? []).join(', '))
  useEffect(() => {
    setText((t) => ((parse(t) ?? []).join(',') === (value ?? []).join(',') ? t : (value ?? []).join(', ')))
  }, [value])
  return (
    <label className="panel-field" title={title}>
      <span>
        {label}{' '}
        <span className="panel-help" title={`${title}. Roles separated by commas.`} aria-hidden="true">
          ?
        </span>
      </span>
      <input
        type="text"
        value={text}
        placeholder="Roles such as Lead"
        readOnly={readOnly}
        onChange={(e) => {
          setText(e.target.value)
          onChange(parse(e.target.value))
        }}
      />
    </label>
  )
}

// What the person typed for one object: the text of an object without
// fields, or its fields, each the text typed for it (a number for a number,
// true or false for a yes or no), the fields of an object it is made of, or
// for a list one such value per item. It is sent as it is.
type Draft = EntryValue

// One item of a field: its fields, or the text typed for it.
const emptyOne = (fields: Field[]): Draft => (fields.length === 0 ? '' : Object.fromEntries(fields.map((f) => [f.name, emptyValue(f)])))
// A list starts with as many items as it holds at least, and one if it may
// have none; a yes or no starts as no.
const emptyValue = (f: Pick<Field, 'fields' | 'many' | 'min' | 'attribute'>): Draft =>
  f.many
    ? Array.from({ length: Math.max(f.min, 1) }, () => emptyOne(f.fields))
    : f.fields.length === 0 && f.attribute?.type === 'boolean'
      ? false
      : emptyOne(f.fields)
const emptyDraft = (o: EntryObject): Draft => (o.fields.length === 0 ? '' : emptyValue(o))

// Every field is needed: the objects are what the run goes on from. A list
// may have no items, unless it holds at least some; the form keeps it within
// how many it holds.
const filled = (d: Draft): boolean =>
  typeof d === 'string'
    ? d.trim() !== ''
    : typeof d === 'number' || typeof d === 'boolean'
      ? true
      : Array.isArray(d)
        ? d.every(filled)
        : Object.values(d).every(filled)

export function ReviewForm({ review }: { review: Review }) {
  if (review.loop) return <LoopForm review={review} loop={review.loop} />
  return <DecisionForm review={review} />
}

// Asks whether a process going round a loop goes on, beside what it would take.
function LoopForm({ review, loop }: { review: Review; loop: NonNullable<Review['loop']> }) {
  const [sending, setSending] = useState(false)
  const answer = async (goOn: boolean) => {
    setSending(true)
    await loop.onAnswer(goOn)
    setSending(false)
  }
  return (
    <section className="review" aria-label="Loop">
      <span className="review-title">Going round a loop</span>
      <div className="review-body">
        {review.inputs.length > 0 && (
          <div className="review-inputs">
            {review.inputs.map((input, i) => (
              <div key={i} className="panel-run">
                <Data label={input.state ? `${input.name} (${input.state})` : input.name} text={input.content} />
              </div>
            ))}
          </div>
        )}
        <div className="review-form">
          <p>{loop.question}</p>
          <small className="panel-note">
            Going on lets it run as many more times round the loop, and on what it took before. Stopping ends its
            branch and fails the run.
          </small>
          {!review.canDecide && <small className="panel-note">Only those who may edit this flow answer this.</small>}
          <div className="review-actions">
            <button disabled={!review.canDecide || sending} onClick={() => answer(true)}>
              Go on
            </button>
            <button disabled={!review.canDecide || sending} onClick={() => answer(false)}>
              Stop
            </button>
          </div>
        </div>
      </div>
    </section>
  )
}

function DecisionForm({ review }: { review: Review }) {
  const [instructions, setInstructions] = useState('')
  const [drafts, setDrafts] = useState<Record<number, Draft>>(() =>
    Object.fromEntries(review.entries.map((o) => [o.id, emptyDraft(o)])),
  )
  const [sending, setSending] = useState(false)
  // Name the object only when the decision is about more than one.
  const objects = new Set(review.options.map((o) => o.object))
  const entering = review.entries.length > 0
  const files = review.entries.flatMap((o) => o.fields.filter(holdsFile).map((f) => `${o.name}: ${f.name}`))
  const ready = !sending && files.length === 0 && review.entries.every((o) => drafts[o.id] !== undefined && filled(drafts[o.id]))
  const handlers = review.handledBy.join(' or ')

  const decide = async (state: number | null) => {
    if (!entering) {
      void review.onDecide(state, instructions.trim())
      return
    }
    const entries: Entries = Object.fromEntries(review.entries.map((o) => [String(o.id), drafts[o.id]]))
    setSending(true)
    // Kept as typed when the server turns it down, to fix and send again.
    await review.onDecide(state, instructions.trim(), entries)
    setSending(false)
  }

  return (
    <section className="review" aria-label={entering ? 'Input' : 'Review'}>
      <span className="review-title">
        {!review.canDecide ? `Waiting for ${handlers}` : entering ? 'Waiting for your input' : 'Waiting for your review'}
      </span>
      {/* What the process takes, to read before deciding, beside the form when there's room. */}
      <div className="review-body">
        {review.inputs.length > 0 && (
          <div className="review-inputs">
            {review.inputs.map((input, i) => (
              <div key={i} className="panel-run">
                <Data label={input.state ? `${input.name} (${input.state})` : input.name} text={input.content} />
              </div>
            ))}
          </div>
        )}
        <div className="review-form">
          {review.inputs.length === 0 && !entering && (
            <p className="panel-note">This process has no generated inputs to review.</p>
          )}
          {review.entries.map((o) => (
            <EntryFields
              key={o.id}
              object={o}
              draft={drafts[o.id] ?? emptyDraft(o)}
              onChange={(d) => setDrafts((ds) => ({ ...ds, [o.id]: d }))}
            />
          ))}
          {files.length > 0 && (
            <small className="panel-note">
              Files can't be filled in by hand, so this can't be sent: {files.join(', ')}. Turn those attributes into text.
            </small>
          )}
          {(!entering || review.options.length > 0) && (
            <label className="panel-field">
              <span>Instructions</span>
              <textarea
                rows={3}
                value={instructions}
                placeholder="Optional. Passed with the object to the processes that take it in the state you set."
                onChange={(e) => setInstructions(e.target.value)}
              />
            </label>
          )}
          {review.options.length === 0 ? (
            !entering && (
              <small className="panel-note">
                Link this process to an object and pick, on the link, the states it decides between. Without any, the branch
                ends here.
              </small>
            )
          ) : (
            <span className="panel-note">Set to:</span>
          )}
          {!review.canDecide && (
            <small className="panel-note">Only {handlers} decides this. Ask an admin for the role to decide it yourself.</small>
          )}
          <div className="review-actions">
            {review.options.length === 0 && (
              <button disabled={!review.canDecide || (entering && !ready)} onClick={() => decide(null)}>
                {entering ? 'Submit' : 'Done'}
              </button>
            )}
            {review.options.map((o) => (
              <button key={o.state} disabled={!review.canDecide || (entering && !ready)} onClick={() => decide(o.state)}>
                {objects.size > 1 && `${o.object}: `}
                {o.name}
              </button>
            ))}
          </div>
          {review.comments && <ReviewComments comments={review.comments} />}
        </div>
      </div>
    </section>
  )
}

// What people said of a review, and a box to say something, sent with
// Enter and Cmd or Ctrl; what is typed stays if it can't be sent.
function ReviewComments({ comments }: { comments: NonNullable<Review['comments']> }) {
  const [list, setList] = useState(comments.list)
  const [text, setText] = useState('')
  const [sending, setSending] = useState(false)
  const [error, setError] = useState('')
  // The run's detail, read again, brings others' comments.
  useEffect(() => setList((l) => (comments.list.length >= l.length ? comments.list : l)), [comments.list])
  const send = async () => {
    if (!text.trim() || sending) return
    setSending(true)
    setError('')
    try {
      setList(await comments.onComment(text.trim()))
      setText('')
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setSending(false)
    }
  }
  if (list.length === 0 && !comments.canComment) return null
  return (
    <div className="review-comments" aria-label="Comments">
      <span className="panel-note">Comments</span>
      {list.map((c) => (
        <div key={c.id} className="review-comment">
          <span className="review-comment-head">
            {c.author || 'Someone'} · {formatTime(c.at)}
          </span>
          <span className="review-comment-text">{c.text}</span>
        </div>
      ))}
      {comments.canComment && (
        <div className="review-comment-new">
          <textarea
            rows={2}
            value={text}
            aria-label="Comment"
            placeholder="Say something to the others deciding it; nobody is told"
            onChange={(e) => setText(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === 'Enter' && (e.metaKey || e.ctrlKey)) {
                e.preventDefault()
                void send()
              }
            }}
          />
          <div className="review-actions">
            <button onClick={send} disabled={sending || !text.trim()}>
              Comment
            </button>
          </div>
        </div>
      )}
      {error && <small className="panel-warning">{error}</small>}
    </div>
  )
}

// The fields of one object the person fills in: one per field, nested for
// the objects it is made of, for each item of a list, or a single text
// without fields.
function EntryFields({ object, draft, onChange }: { object: EntryObject; draft: Draft; onChange: (d: Draft) => void }) {
  if (typeof draft === 'string')
    return (
      <label className="panel-field">
        <span>{object.name}</span>
        <textarea rows={3} value={draft} onChange={(e) => onChange(e.target.value)} />
      </label>
    )
  return (
    <fieldset className="entry">
      <legend>{object.name}</legend>
      <EntryValueFields fields={object.fields} quantity={object} value={draft} onChange={onChange} />
    </fieldset>
  )
}

// A value with fields, or for a list its items, each with a header to remove
// it, as many as the list holds.
function EntryValueFields({
  fields,
  quantity,
  value,
  onChange,
}: {
  fields: Field[]
  quantity: Quantity
  value: Draft
  onChange: (d: Draft) => void
}) {
  if (!quantity.many) return <EntryItem fields={fields} value={value} onChange={onChange} />
  const items = Array.isArray(value) ? value : []
  const words = quantityWords(quantity)
  const fewest = items.length <= quantity.min
  const most = quantity.max !== null && items.length >= quantity.max
  return (
    <>
      {words && <small className="panel-note">Holds {words} items.</small>}
      {items.map((item, i) => (
        <div key={i} className="entry-item">
          <div className="entry-item-header">
            <span>Item {i + 1}</span>
            <button
              aria-label={`Remove item ${i + 1}`}
              title={fewest ? `It holds ${words} items` : 'Remove item'}
              disabled={fewest}
              onClick={() => onChange(items.filter((_, j) => j !== i))}
            >
              ×
            </button>
          </div>
          <EntryItem fields={fields} value={item} onChange={(d) => onChange(items.map((it, j) => (j === i ? d : it)))} />
        </div>
      ))}
      <button
        className="entry-add"
        disabled={most}
        title={most ? `It holds ${words} items` : undefined}
        onClick={() => onChange([...items, emptyOne(fields)])}
      >
        Add item
      </button>
    </>
  )
}

// One item: a field per field, an object it is made of in a box of its own.
function EntryItem({ fields, value, onChange }: { fields: Field[]; value: Draft; onChange: (d: Draft) => void }) {
  if (fields.length === 0) {
    return <input value={typeof value === 'string' ? value : ''} onChange={(e) => onChange(e.target.value)} />
  }
  const item = typeof value === 'object' && !Array.isArray(value) ? value : {}
  const set = (name: string, v: Draft) => onChange({ ...item, [name]: v })
  return (
    <>
      {fields.map((f) =>
        f.fields.length > 0 || f.many ? (
          <fieldset key={f.name} className="entry entry-nested">
            <legend>{f.name}</legend>
            <EntryValueFields fields={f.fields} quantity={f} value={item[f.name] ?? emptyValue(f)} onChange={(v) => set(f.name, v)} />
          </fieldset>
        ) : (
          <EntryInput key={f.name} field={f} value={item[f.name]} onChange={(v) => set(f.name, v)} />
        ),
      )}
    </>
  )
}

// One field the person types, as its type has it: a number in a number box,
// a yes or no a checkbox, Markdown in a box of lines, a date and time or a
// text matching a pattern as text, the pattern or the form a date takes
// showing until something is.
function EntryInput({ field: f, value, onChange }: { field: Field; value: Draft | undefined; onChange: (v: Draft) => void }) {
  const type = f.attribute?.type
  if (type === 'boolean')
    return (
      <label className="panel-check" title={f.definition || undefined}>
        <input type="checkbox" checked={value === true} onChange={(e) => onChange(e.target.checked)} />
        <span>{f.name}</span>
      </label>
    )
  if (type === 'markdown')
    return (
      <label className="panel-field">
        <span>{f.name}</span>
        <textarea
          rows={6}
          value={typeof value === 'string' ? value : ''}
          placeholder={f.definition || 'In Markdown'}
          title={[f.definition, 'In Markdown'].filter(Boolean).join('. ')}
          onChange={(e) => onChange(e.target.value)}
        />
      </label>
    )
  const number = type === 'integer' || type === 'number'
  const shown = typeof value === 'string' || typeof value === 'number' ? value : ''
  const hint =
    type === 'datetime'
      ? '2026-11-03, or 2026-11-03T09:00:00Z'
      : type === 'text' && f.attribute?.pattern
        ? `Matching ${f.attribute.pattern}`
        : undefined
  return (
    <label className="panel-field">
      <span>{f.name}</span>
      <input
        type={number ? 'number' : 'text'}
        step={type === 'integer' ? 1 : number ? 'any' : undefined}
        value={shown}
        disabled={f.file}
        placeholder={f.file ? "A file; can't be filled in by hand" : f.definition || hint}
        title={[f.definition, hint].filter(Boolean).join('. ') || undefined}
        // A number is sent as one, and nothing typed as nothing.
        onChange={(e) => onChange(number && e.target.value !== '' ? Number(e.target.value) : e.target.value)}
      />
    </label>
  )
}

// The flow a subflow process runs, and how its objects meet that flow's: by
// name, on that flow's top board. Names with no namesake there are marked.
function SubflowFields({
  flows,
  flow,
  trashed,
  takes,
  generates,
  shapes,
  readOnly,
  onChange,
  onOpen,
  onError,
}: {
  flows: Flow[] | null
  flow: number | undefined
  // The name of the procedure it runs, if that is in the trash, whose board
  // can't be read.
  trashed: string | undefined
  takes: string[]
  generates: string[]
  shapes: Record<string, string>
  readOnly: boolean
  onChange: (flow: number | undefined) => void
  onOpen: () => void
  onError: (err: unknown) => void
}) {
  // The shapes of what the objects on that flow's top board hold, by name,
  // once loaded.
  const [names, setNames] = useState<Map<string, string> | null>(null)
  useEffect(() => {
    setNames(null)
    if (flow === undefined || trashed !== undefined) return
    let stale = false
    listObjects(flow)
      .then(
        (os) =>
          !stale &&
          setNames(new Map(os.filter((o) => o.parent === null && o.owner === null).map((o) => [o.name, shapeOf(fieldsOf(os, o.id))]))),
      )
      .catch((err) => !stale && onError(err))
    return () => {
      stale = true
    }
  }, [flow, trashed])

  const gone = flow !== undefined && flows !== null && !flows.some((f) => f.id === flow)
  const matches = (label: string, list: string[]) =>
    list.length > 0 && (
      <div className="panel-field">
        <span>{label}</span>
        <ul className="subflow-names">
          {list.map((n) => {
            const unmatched = names !== null && !names.has(n)
            // Handed over as it is, so what doesn't fit fails there.
            const unlike = names !== null && !unmatched && shapes[n] !== undefined && names.get(n) !== shapes[n]
            return (
              <li key={n} className={unmatched || unlike ? 'unmatched' : undefined}>
                {n}
                {unmatched && <small> · no object of that name on its top board</small>}
                {unlike && <small> · its namesake there holds different fields</small>}
              </li>
            )
          })}
        </ul>
      </div>
    )

  return (
    <>
      {readOnly ? (
        <SettingLines
          rows={[
            [
              'Procedure it runs',
              flow === undefined
                ? 'none picked'
                : trashed !== undefined
                  ? `${trashed} (in the trash)`
                  : (flows?.find((f) => f.id === flow)?.name ?? (gone ? `Flow #${flow} (deleted)` : `Flow #${flow}`)),
            ],
          ]}
        />
      ) : (
        <label className="panel-field">
          <span>Procedure it runs</span>
          <select value={flow ?? ''} onChange={(e) => onChange(e.target.value === '' ? undefined : Number(e.target.value))}>
            <option value="">Pick a procedure…</option>
            {flow !== undefined && (flows === null || gone) && (
              <option value={flow}>
                {trashed !== undefined ? `${trashed} (in the trash)` : gone ? `Flow #${flow} (deleted)` : `Flow #${flow}`}
              </option>
            )}
            {flows
              ?.filter((f) => f.module || f.id === flow)
              .map((f) => (
                <option key={f.id} value={f.id}>
                  {f.name}
                </option>
              ))}
          </select>
        </label>
      )}
      {trashed !== undefined && (
        <p className="panel-warning">
          {trashed} is in the trash, so this fails to run it until someone restores it from the trash; or pick another
          procedure.
        </p>
      )}
      <p className="panel-note">
        Each time it runs is a run of that flow. The objects it takes are given to the objects of the same names on
        that flow's top board, and it generates what the run leaves of the objects named like the ones it generates.
      </p>
      {matches('Takes', takes)}
      {matches('Generates', generates)}
      {flow !== undefined && !gone && (
        <button className="panel-button" onClick={onOpen}>
          Open the flow
        </button>
      )}
    </>
  )
}
