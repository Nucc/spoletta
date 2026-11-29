import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { analyzeStep, applyStepAnalysis, getStepAnalysis, type RunStep, type StepAnalysis } from './api'
import { unified } from './compare'
import { Elapsed, formatTime } from './Runs'

// An agent step's analysis, in the middle of the screen over its terminal:
// a model read what the step did, turn by turn with how long each took,
// beside its process's prompt as the run had it, and says what made it slow,
// costly or fail that a better prompt would spare later runs, such as an MCP
// tool it searched for before calling it, each with what in the run shows
// it; and the prompt rewritten, shown line by line against the prompt on the
// board, which the person may edit and apply there. Applying is a change of
// the board like any other, which undo takes back (see step_analysis.go).
// The step's latest analysis shows when it opens, else one starts; one
// going is asked about every few seconds and goes on when this closes.
export default function AnalysisDialog({ run, step, onApplied, onClose }: { run: number; step: RunStep; onApplied: () => void; onClose: () => void }) {
  const ref = useRef<HTMLDialogElement>(null)
  const [analysis, setAnalysis] = useState<StepAnalysis | null>(null)
  const [loaded, setLoaded] = useState(false)
  const [error, setError] = useState('')
  const [starting, setStarting] = useState(false)
  const [applying, setApplying] = useState(false)
  // The rewrite as the person has it, edited or not, and whether it shows
  // as its changes or as text to edit.
  const [draft, setDraft] = useState('')
  const [editing, setEditing] = useState(false)
  const [copied, setCopied] = useState(false)
  const [applied, setApplied] = useState(false)

  useEffect(() => {
    const dialog = ref.current
    if (!dialog) return
    dialog.showModal()
    return () => dialog.close()
  }, [])

  const report = (err: unknown) => setError(err instanceof Error ? err.message : String(err))

  const start = useCallback(async () => {
    setStarting(true)
    setError('')
    setApplied(false)
    try {
      setAnalysis(await analyzeStep(run, step.id))
    } catch (err) {
      report(err)
    } finally {
      setStarting(false)
    }
  }, [run, step.id])

  // The latest analysis, or a new one when there is none.
  useEffect(() => {
    let stale = false
    getStepAnalysis(run, step.id)
      .then((a) => {
        if (stale) return
        setLoaded(true)
        if (a) setAnalysis(a)
        else void start()
      })
      .catch((err) => !stale && (setLoaded(true), report(err)))
    return () => {
      stale = true
    }
  }, [run, step.id, start])

  // Asked about again while it goes.
  const going = analysis?.status === 'active'
  useEffect(() => {
    if (!going) return
    const timer = window.setInterval(() => {
      getStepAnalysis(run, step.id)
        .then((a) => a && setAnalysis(a))
        .catch(report)
    }, ANALYSIS_REFRESH_MS)
    return () => window.clearInterval(timer)
  }, [going, run, step.id])

  // A new analysis's rewrite starts the draft afresh; the same one asked
  // about again, or applied, keeps the person's edits.
  const drafted = useRef<number | null>(null)
  useEffect(() => {
    if (analysis?.status !== 'done' || drafted.current === analysis.id) return
    drafted.current = analysis.id
    setDraft(analysis.prompt)
    setEditing(false)
  }, [analysis])

  // The rewrite is compared with the prompt on the board, which it would
  // replace, or with the run's when the board no longer has the process.
  const from = !analysis ? '' : analysis.process !== null ? analysis.boardPrompt : analysis.basedOn
  const changes = useMemo(() => unified(from, draft), [from, draft])
  const changed = draft.trim() !== '' && draft.trim() !== from.trim()

  const apply = async () => {
    if (!analysis || analysis.process === null || !changed) return
    setApplying(true)
    setError('')
    try {
      setAnalysis(await applyStepAnalysis(analysis.process, analysis.id, draft, analysis.boardPrompt))
      setApplied(true)
      onApplied()
    } catch (err) {
      report(err)
      // The prompt on the board may have changed meanwhile: compare with it.
      getStepAnalysis(run, step.id)
        .then((a) => a && setAnalysis(a))
        .catch(() => {})
    } finally {
      setApplying(false)
    }
  }

  const copy = () => {
    navigator.clipboard
      .writeText(draft)
      .then(() => {
        setCopied(true)
        window.setTimeout(() => setCopied(false), COPIED_MS)
      })
      .catch(report)
  }

  const done = analysis?.status === 'done'
  return (
    <dialog
      ref={ref}
      className="review-dialog analysis-dialog"
      aria-label={`Analysis of ${step.processName}`}
      // React hands a dialog's close up to the dialogs it was opened in,
      // the terminal here, which would close with it.
      onClose={(e) => {
        e.stopPropagation()
        onClose()
      }}
      // Escape closes this, not the terminal under it.
      onKeyDown={(e) => e.stopPropagation()}
    >
      <header className="panel-header">
        <h2>
          Analysis of {step.processName}
          <span className="run-logs-live">
            {' '}
            · run #{run}
            {analysis && ` · ${analysis.model || 'the default model'}`}
            {analysis && analysis.status !== 'active' && ` · ${formatTime(analysis.createdAt)}`}
            {analysis?.createdBy && ` by ${analysis.createdBy}`}
          </span>
        </h2>
        <button className="panel-close" onClick={onClose} aria-label="Close">
          ×
        </button>
      </header>
      <div className="analysis-body">
        {!loaded && <p className="panel-note">Loading…</p>}
        {(going || (starting && !analysis)) && (
          <div className="analysis-going" role="status">
            <p>
              <span className="term-cursor" aria-hidden="true" /> Reading what the agent did, call by call, beside the process&rsquo;s prompt
              {analysis && (
                <>
                  {' · '}
                  <Elapsed since={analysis.createdAt} />
                </>
              )}
            </p>
            <p className="panel-note">It goes on if you close this, and shows here when you open it again.</p>
          </div>
        )}
        {analysis?.status === 'error' && <p className="panel-warning">The analysis failed: {analysis.error}</p>}
        {done && analysis && (
          <>
            {analysis.summary && <p className="analysis-summary">{analysis.summary}</p>}
            {analysis.findings.length > 0 ? (
              <ol className="analysis-findings">
                {analysis.findings.map((f, i) => (
                  <li key={i}>
                    <div className="analysis-finding-head">
                      <strong>{f.title}</strong>
                      {f.gain && <span className="analysis-gain">{f.gain}</span>}
                    </div>
                    {f.evidence && (
                      <p>
                        <span className="analysis-label">In the run</span> {f.evidence}
                      </p>
                    )}
                    {f.advice && (
                      <p>
                        <span className="analysis-label">Change</span> {f.advice}
                      </p>
                    )}
                  </li>
                ))}
              </ol>
            ) : (
              <p className="panel-note">It found nothing to change.</p>
            )}
            {analysis.prompt === '' ? (
              <p className="panel-note">It suggests no change to the prompt.</p>
            ) : (
              <section className="analysis-prompt">
                <header>
                  <h3>Suggested prompt</h3>
                  <div className="analysis-modes" role="group" aria-label="Show the suggested prompt">
                    <button className={editing ? undefined : 'on'} aria-pressed={!editing} onClick={() => setEditing(false)}>
                      Changes
                    </button>
                    <button className={editing ? 'on' : undefined} aria-pressed={editing} onClick={() => setEditing(true)}>
                      Edit
                    </button>
                  </div>
                </header>
                {analysis.process === null ? (
                  <p className="panel-note">
                    The process is no longer on the board, or no longer an agent, so the suggestion is compared with the prompt the run had,
                    and can only be copied.
                  </p>
                ) : (
                  analysis.boardPrompt !== analysis.basedOn && (
                    <p className="panel-note">
                      The prompt on the board has changed since this run, so the suggestion is compared with the prompt there now, which
                      applying replaces.
                    </p>
                  )
                )}
                {analysis.dropped.length > 0 && (
                  <p className="panel-warning">
                    The suggestion lacks {analysis.dropped.join(', ')}, which the prompt has and the app fills in as each step starts; add{' '}
                    {analysis.dropped.length === 1 ? 'it' : 'them'} back before applying.
                  </p>
                )}
                {editing ? (
                  <textarea
                    className="analysis-draft"
                    aria-label="Suggested prompt"
                    value={draft}
                    onChange={(e) => setDraft(e.target.value)}
                    rows={Math.min(24, Math.max(6, draft.split('\n').length + 1))}
                  />
                ) : (
                  <pre className="analysis-diff" aria-label="The suggested prompt against the prompt on the board">
                    {changes.map((l, i) => (
                      <span key={i} className={l.mark === '+' ? 'add' : l.mark === '-' ? 'del' : undefined}>
                        <span className="analysis-mark" aria-hidden="true">
                          {l.mark}
                        </span>
                        {l.text}
                        {'\n'}
                      </span>
                    ))}
                  </pre>
                )}
                {draft !== analysis.prompt && (
                  <button className="link-button" onClick={() => setDraft(analysis.prompt)}>
                    Back to the suggestion as it was
                  </button>
                )}
                {applied ? (
                  <p className="analysis-applied" role="status">
                    Applied to the board. Undo on the board takes it back. Runs of the board take it from now on; schedules, the API, webhooks
                    and runs on records run the version the flow publishes, so publish it to give it to them.
                  </p>
                ) : (
                  analysis.appliedAt && (
                    <p className="panel-note">
                      Applied {formatTime(analysis.appliedAt)}
                      {analysis.appliedBy && ` by ${analysis.appliedBy}`}.
                    </p>
                  )
                )}
                {!applied && analysis.process !== null && (
                  <p className="panel-note">
                    Applying changes the process&rsquo;s prompt on the board, as editing it there would. Runs of the version the flow publishes
                    keep the prompt they have until it publishes again.
                  </p>
                )}
              </section>
            )}
          </>
        )}
        {error && <p className="panel-warning">{error}</p>}
      </div>
      <div className="review-actions">
        <button onClick={onClose}>Close</button>
        {analysis && !going && (
          <button onClick={() => void start()} disabled={starting} title="Have the model read the step again, for a new analysis">
            {starting ? 'Starting…' : analysis.status === 'error' ? 'Try again' : 'Analyze again'}
          </button>
        )}
        {!analysis && loaded && !starting && error && <button onClick={() => void start()}>Try again</button>}
        {done && analysis?.prompt && (
          <button onClick={copy} disabled={draft.trim() === ''}>
            {copied ? 'Copied' : 'Copy prompt'}
          </button>
        )}
        {done && analysis?.prompt && analysis.process !== null && (
          <button
            className="analysis-apply"
            onClick={() => void apply()}
            disabled={!changed || applying}
            title={changed ? 'Set the process’s prompt on the board to this' : 'The prompt on the board is this already'}
          >
            {applying ? 'Applying…' : 'Apply to the board'}
          </button>
        )}
      </div>
    </dialog>
  )
}

const ANALYSIS_REFRESH_MS = 2000
const COPIED_MS = 2000
