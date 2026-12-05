package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"log"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

// Agent processes run in the worker, with the coding agent their process
// picks (see harnessProblem): pi, which takes its models and defaults from
// the worker's pi config and the model providers (model_providers.go), or
// Claude Code. Either reaches its models through the model proxy (llm.go).

// The models offered for agent processes: pi's enabledModels and its default,
// as the worker has them, with the model providers' (see model_providers.go)
// and their names; the coding agents the worker offers, and the models
// offered that Claude Code may use (claudeProviders).
type agentModels struct {
	Default   string            `json:"default"`
	Models    []string          `json:"models"`
	Providers map[string]string `json:"providers,omitempty"`
	// pi alone, or pi and claude, as the worker says; pi alone for a worker
	// from before there was a choice, or one that can't be asked.
	Harnesses []string `json:"harnesses"`
	Claude    []string `json:"claude,omitempty"`
	// The default model for Claude Code the settings keep, if any; without
	// one its processes take the default.
	ClaudeDefault string `json:"claudeDefault,omitempty"`
}

// An object a process takes as input, with the output of the process that
// generated it and the state it is in, if any.
type runInput struct {
	Name    string `json:"name"`
	State   string `json:"state,omitempty"`
	Content string `json:"content"`
	// How the process takes it: as an instrument, consumed, or affected,
	// to hand in changed; empty when it just takes it.
	Role string `json:"role,omitempty"`
	// For a query's records, how many records it selected, more than the
	// list holds when its limit cut it; with MatchedMore, at least so many,
	// as it read no further (see queries.go).
	Matched     int  `json:"matched,omitempty"`
	MatchedMore bool `json:"matchedMore,omitempty"`
}

// How many records a query's records, or a list of related ones, were cut
// from, as the step is told it: "" when the list holds all its query
// selected, else how many it selected, "340", or for a query reading no
// further, at least how many, "340+".
func (in runInput) cutFrom() string {
	if (in.Role != inputRecords && in.Role != inputRelated) || (in.Matched == 0 && !in.MatchedMore) {
		return ""
	}
	var list []json.RawMessage
	if json.Unmarshal([]byte(in.Content), &list) != nil {
		return ""
	}
	switch {
	case in.MatchedMore:
		return strconv.Itoa(in.Matched) + "+"
	case in.Matched > len(list):
		return strconv.Itoa(in.Matched)
	}
	return ""
}

// The roles of a run's input, as the agent is told them.
const (
	inputInstrument = "instrument"
	inputConsumed   = "consumed"
	inputAffected   = "affected"
	// A query's records; see queries.go.
	inputRecords = "records"
	// What relates to another input through a reference; see
	// references.go.
	inputRelated = "related"
)

// Sent when a human process set an object to a state this process takes it
// in, and left instructions: the work the human reviewed, the state they set
// it to and what they want done. Requests from before states have no state.
type changeRequest struct {
	Reviewer     string     `json:"reviewer"`
	State        string     `json:"state,omitempty"`
	Instructions string     `json:"instructions"`
	Reviewed     []runInput `json:"reviewed"`
}

// What the worker runs.
type agentRun struct {
	// The run the step is of, whose home the worker gives every step of it;
	// 0 for none, as the assistant's.
	Run int64 `json:"run,omitempty"`
	// Identify the process in the worker's logs.
	ProcessID   int64  `json:"processId"`
	ProcessName string `json:"processName"`
	Prompt      string `json:"prompt"`
	Model       string `json:"model"`
	Thinking    string `json:"thinking"`
	// What the process generates, which the agent hands in through the
	// worker's submit_output tool, whose parameters it shapes.
	Output *outputSpec `json:"output,omitempty"`
	// Where the agent writes the files it generates.
	FilesDir string `json:"filesDir,omitempty"`
	// The MCP servers the process uses, reached through the webapp's proxy
	// with the step's token; the agent gets no MCP servers without them.
	MCPServers []mcpRunServer `json:"mcpServers,omitempty"`
	MCPToken   string         `json:"mcpToken,omitempty"`
	// The workspace it works in, if it works on repositories.
	Workspace *workspaceSpec `json:"workspace,omitempty"`
	// The most disk the run may take, in bytes, checked after the step; 0
	// for no limit. See limits.go.
	DiskLimit int64 `json:"diskLimit,omitempty"`
	// The token the step's git reaches its repositories with; see
	// git_tokens.go. Beside the workspace, which is kept, as it never is.
	Git *gitCredentials `json:"git,omitempty"`
	// In a workspace, the agent's session the worker keeps its conversation
	// in, so a person can carry it on once the step is over; see
	// followups.go. Resume carries on one that exists.
	SessionID string `json:"sessionId,omitempty"`
	Resume    bool   `json:"resume,omitempty"`
	// The coding agent that runs it: none for pi, harnessClaude for Claude
	// Code; the worker refuses one it doesn't have.
	Harness string `json:"harness,omitempty"`
	// How long the run may take, if the process has a timeout; the
	// worker's own limit otherwise.
	TimeoutMS int64 `json:"timeoutMs,omitempty"`
	// The agent only writes a reply: the worker runs it without tools, so
	// it can't read the worker's files or secrets, or run anything.
	NoTools bool `json:"noTools,omitempty"`
	// Has the worker put the guide to authoring flows before the prompt.
	Guide bool `json:"guide,omitempty"`
	// The project the step is of, and whether it inherits what the instance
	// is configured with outside the database, which the worker withholds
	// otherwise: its own models.json, AWS_* and CHILD_ENV variables and git
	// config (see projects.go). Always sent, false too, so the worker tells
	// a webapp saying no from one from before projects saying nothing; set
	// by withModelAccess.
	Project          int64 `json:"project"`
	InheritsInstance bool  `json:"inheritsInstance"`
	// The model providers admins added; see model_providers.go.
	Providers []runProvider `json:"providers,omitempty"`
	// Where the agent reaches its models' providers, the webapp's proxy,
	// with the step's token; never their keys. See llm.go.
	LLM *llmAccess `json:"llm,omitempty"`
	// Where the agent's container reaches the internet hosts it may; see
	// egress.go.
	Egress *egressAccess `json:"egress,omitempty"`
	// The skills the process picked, which the worker hands the agent; see
	// skills.go.
	Skills []runSkill `json:"skills,omitempty"`
	// The credentials the process calls services with, each at its URL at
	// the webapp's proxy, which the step's token reaches; never their
	// secrets. See credentials.go.
	Credentials      []credentialAccess `json:"credentials,omitempty"`
	CredentialsToken string             `json:"credentialsToken,omitempty"`
	// For a follow-up, the flow whose owner its credentials are checked
	// against at each call: its run's.
	credentialsFlow int64
}

// The agent's session of a step that worked in a workspace, which
// follow-ups carry on with the coding agent that made it, whatever its
// process runs with since; one without a harness is pi's.
type stepSession struct {
	ID        string         `json:"id"`
	Workspace *workspaceSpec `json:"workspace"`
	Harness   string         `json:"harness,omitempty"`
}

func newSessionID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// Inputs are capped so a runaway output can't grow every prompt downstream without bound.
const maxRunRequestBytes = 10 << 20

type runResult struct {
	OK     bool   `json:"ok"`
	Output string `json:"output"`
	Error  string `json:"error"`
	// What each output object with attributes holds, by object id, when the
	// process generates objects with attributes; the others hold the output.
	// The worker leaves it out.
	Objects map[int64]string `json:"objects,omitempty"`
	// Set by the worker when the agent handed in its output through
	// submit_output, which checked it against the output's interface.
	Submitted bool `json:"submitted,omitempty"`
	// What an agent deciding states decided, by object id; the worker
	// leaves it out.
	Decisions map[int64]decided `json:"-"`
	// Set when what the step generated holds a unique value another run
	// stored; its run is terminated.
	Duplicate *duplicate `json:"-"`
	// For a step in a workspace: what it did to each repository it worked
	// on, as the worker saw it.
	Commits []repoCommits `json:"commits,omitempty"`
	// For a script: the lines the worker logged of running it, which go in
	// its run's log; see logs.go. An agent's come as it goes instead.
	Log []workerLogLine `json:"log,omitempty"`
	// For a step a run taken over had done before it moved: that step,
	// whose objects are what it generated; see adopt.go.
	past *pastStep
}

func registerAgentRoutes(mux *http.ServeMux, db *sql.DB, workerURL string) {
	mux.HandleFunc("GET /api/models", func(w http.ResponseWriter, r *http.Request) {
		models, err := offeredModels(r.Context(), db, workerURL, requestProject(r))
		if err != nil {
			http.Error(w, "worker unavailable: "+err.Error(), http.StatusBadGateway)
			return
		}
		writeJSON(w, http.StatusOK, models)
	})
}

// Runs an agent process's prompt in the worker as a step of a run and waits
// for the result. The commands its prompt names are spelled out (see
// skills.go), $SINCE and $LAST_RUN filled in (see withSince), and then its
// input objects and a human's change request are appended to it. Problems with the process itself are step
// failures, so they show up on the node like any other; the error is for
// recording the step. about, if not empty, is the flow's OPL, which goes
// before the inputs. started gets the step's id once it is recorded.
func runAgentStep(ctx context.Context, db *sql.DB, workerURL string, mcp *mcpBroker, ws *runWorkspace, b *runBoard, runID, id int64, inputs []runInput, cr *changeRequest, about string, started func(int64)) (runResult, error) {
	var res runResult
	run := agentRun{Run: runID, ProcessID: id}
	p, err := b.process(id)
	if err != nil {
		return res, err
	}
	project, err := runProject(ctx, db, runID)
	if err != nil {
		return res, err
	}
	flow, settings := b.flow, p.Settings
	run.ProcessName, run.Prompt, run.Model, run.Thinking = p.Name, p.Prompt, p.Model, p.Thinking
	run.Harness = settings.Harness
	claude, modelFrom := run.Harness == harnessClaude, fromProcess
	contract, msg := b.contractFor(id, true)
	if contract != nil {
		contract.keepGiven(b, id, inputs, cr)
		if err := contract.lockTaken(ctx, db, b, runID); err != nil {
			return res, err
		}
		if err := contract.describeRefs(ctx, db, b, inputs); err != nil {
			return res, err
		}
	}
	run.TimeoutMS = settings.timeout().Milliseconds()
	// The prompt couldn't tell apart two inputs of one name.
	clash := inputClash(run.ProcessName, inputs)
	// Only the process's own prompt names commands, never what it is given.
	expanded, err := expandCommands(ctx, db, flow, run.Prompt)
	if err != nil {
		return res, err
	}
	// It may name when its schedule last got through, as a script is told.
	if sinceVariable.MatchString(expanded) {
		since, err := scheduleSince(ctx, db, runID)
		if err != nil {
			return res, err
		}
		expanded = withSince(expanded, since)
	}
	var skillsMsg string
	if run.Skills, skillsMsg, err = stepSkills(ctx, db, flow, settings.Skills); err != nil {
		return res, err
	}
	creds, credsMsg, err := stepCredentials(ctx, db, flow, settings.Credentials)
	if err != nil {
		return res, err
	}
	switch {
	case strings.TrimSpace(run.Prompt) == "":
		res.Error = "the process has no prompt"
	case msg != "":
		res.Error = msg
	case clash != "":
		res.Error = clash
	case skillsMsg != "":
		res.Error = skillsMsg
	case credsMsg != "":
		res.Error = credsMsg
	default:
		run.Prompt = expanded
		run.Workspace = ws.forProcess(settings)
		run.DiskLimit = limitsIn(project).diskBytes()
		run.Prompt = withChangeRequest(withInputs(withFlow(withCredentials(withWorkspace(run.Prompt, run.Workspace), creds), run.ProcessName, about), inputs, contract.keepsGiven()), cr)
	}

	stepID, err := startStep(ctx, db, b, runID, id, stepActive, run.Prompt, inputs, cr)
	if err != nil {
		return res, err
	}
	started(stepID)
	// A process without a model of its own takes the default, which its
	// step keeps for follow-ups: running with Claude Code, the settings'
	// default for it, if any, else the default model. Claude Code is told
	// its model, so it takes the worker's pi default by name when the
	// settings keep none.
	if run.Model == "" {
		if claude {
			if run.Model, err = claudeDefaultModel(ctx, db, project); err != nil {
				return res, err
			}
			modelFrom = fromClaudeDefault
		}
		if run.Model == "" {
			if run.Model, err = defaultModel(ctx, db, project); err != nil {
				return res, err
			}
			modelFrom = fromDefault
		}
		if run.Model == "" && claude && res.Error == "" {
			run.Model, res.Error = workerDefaultModel(ctx, db, workerURL, project)
		}
		if run.Model != "" {
			if _, err := db.ExecContext(ctx, "UPDATE run_steps SET model = ? WHERE id = ?", run.Model, stepID); err != nil {
				return res, err
			}
		}
	}
	// Claude Code takes only models of Anthropic's API and Claude's on
	// Bedrock, which the step fails on before the worker sees it rather
	// than in the worker.
	if claude && res.Error == "" {
		providers, err := currentClaudeProviders(ctx, db, project)
		if err != nil {
			return res, err
		}
		res.Error = claudeModelProblem(providers, run.Model, modelFrom)
	}
	if run.Workspace != nil {
		run.Workspace.Step = stepID
	}
	if err := recordBranch(ctx, db, stepID, run.Workspace); err != nil {
		return res, err
	}
	// The files directory is the step's, so the contract follows the step.
	if res.Error == "" && contract != nil {
		contract.filesDir = stepFilesDir(runID, stepID)
		run.Prompt = contract.withContract(run.Prompt)
		run.Output = contract.spec()
		run.FilesDir = contract.filesDir
		if _, err := db.ExecContext(ctx, "UPDATE run_steps SET prompt = ? WHERE id = ?", run.Prompt, stepID); err != nil {
			return res, err
		}
	}
	// The step works for whoever the run is for, with their MCP
	// connections. Its tokens reach its models, MCP servers and
	// credentials until the step ends, retry included.
	if res.Error == "" {
		who, err := runUser(ctx, db, runID)
		if err != nil {
			return res, err
		}
		// A step that isn't handed in gets a second try, in the same time.
		if err = run.withModelAccess(ctx, db, project, who, runID, stepID, 2*settings.timeout()); err != nil {
			return res, err
		}
		defer llm.revoke(run.LLM)
		run.Egress = egress.grant(who, runID, stepID, run.Workspace, 2*settings.timeout())
		defer egress.revoke(run.Egress)
		var msg string
		run.MCPServers, run.MCPToken, msg, err = mcp.grant(ctx, who, runID, stepID, settings, 2*settings.timeout())
		if err != nil {
			return res, err
		}
		defer mcp.revoke(run.MCPToken)
		auditMCP(who, runID, stepID, run.MCPServers)
		if res.Error = msg; res.Error == "" {
			if run.Credentials, run.CredentialsToken, err = grantCredentials(ctx, who, runID, stepID, flow, creds, 2*settings.timeout()); err != nil {
				return res, err
			}
			defer credentialProxy.revoke(run.CredentialsToken)
		}
	}
	if res.Error == "" && run.Workspace != nil {
		if run.SessionID, err = newSessionID(); err != nil {
			return res, err
		}
		b, err := json.Marshal(stepSession{ID: run.SessionID, Workspace: run.Workspace, Harness: run.Harness})
		if err != nil {
			return res, err
		}
		if _, err := db.ExecContext(ctx, "UPDATE run_steps SET session = ? WHERE id = ?", b, stepID); err != nil {
			return res, err
		}
	}
	if res.Error == "" && run.Workspace != nil {
		if run.Git, err = gitTokens.forWorkspace(ctx, run.Workspace); err != nil {
			res.Error = err.Error()
		}
	}
	if res.Error == "" {
		res = runAgent(ctx, db, workerURL, run, stepID, 1)
		if contract != nil && res.OK {
			res = followContract(ctx, db, workerURL, run, contract, res, stepID, func(objects map[int64]string) string {
				msg, err := contract.unkept(ctx, db, b, runID, objects)
				if err != nil {
					// finishStep checks again, failing the step if it must.
					log.Printf("check what step %d handed in: %v", stepID, err)
				}
				return msg
			})
		}
		if err := recordCommits(context.Background(), db, stepID, res.Commits); err != nil {
			log.Printf("record commits of step %d: %v", stepID, err)
		}
	}
	status := stepError
	if res.OK {
		status = stepDone
	}
	// An object it reviewed keeps what it was given.
	if contract != nil && res.OK {
		for _, d := range contract.decisions {
			if !d.review {
				continue
			}
			for _, in := range inputs {
				if in.Name == d.name {
					res.Objects[d.id] = in.Content
				}
			}
		}
	}
	// The run may have been stopped, but the step still has to end.
	if res.Duplicate, err = finishStep(context.Background(), db, b, stepID, status, res.Output, res.Error, res.Objects); err != nil {
		return conflicted(res, err)
	}
	return res, recordDecisions(context.Background(), db, b, stepID, res.Decisions)
}

// Records the state each object an agent decided on came out in, and as
// the step's outcome what it decided, as a human step's is.
func recordDecisions(ctx context.Context, db *sql.DB, b *runBoard, stepID int64, decisions map[int64]decided) error {
	var outcomes, instructions []string
	for _, object := range slices.Sorted(maps.Keys(decisions)) {
		d := decisions[object]
		name := b.stateName(d.state)
		if err := recordState(ctx, db, b, stepID, object, name); err != nil {
			return err
		}
		outcomes = append(outcomes, name)
		if d.instructions != "" {
			instructions = append(instructions, d.instructions)
			// Each object keeps its own, which a run taken over sends on
			// with it again; see resume.go.
			if _, err := db.ExecContext(ctx, "UPDATE run_objects SET instructions = ? WHERE step_id = ? AND object_ref = ?", d.instructions, stepID, object); err != nil {
				return err
			}
		}
	}
	if len(outcomes) == 0 {
		return nil
	}
	_, err := db.ExecContext(ctx, "UPDATE run_steps SET outcome = ?, instructions = ? WHERE id = ?",
		strings.Join(outcomes, ", "), strings.Join(instructions, "\n\n"), stepID)
	return err
}

// Runs the agent in the worker, recording each message of its conversation
// as the step's as it comes in, so what the agent does can be followed while
// it goes, and each line the worker logs of it in its run's log. attempt
// counts the tries of the step, from 1. What is kept of it, and its
// result, never hold the step's tokens, which whoever reads them could
// reach its models, MCP servers, credentials and repositories with while
// it goes.
func runAgent(ctx context.Context, db *sql.DB, workerURL string, run agentRun, stepID int64, attempt int) runResult {
	blank := newRedactor(run.tokens()...)
	res := streamAgent(ctx, workerURL, run, func(m json.RawMessage) {
		if err := recordMessage(ctx, db, stepID, attempt, json.RawMessage(blank.text(string(m)))); err != nil && ctx.Err() == nil {
			log.Printf("record message of step %d: %v", stepID, err)
		}
	}, func(l workerLogLine) {
		l.Message = blank.text(l.Message)
		recordWorkerLog(db, stepID, []workerLogLine{l})
	})
	res.Output, res.Error = blank.text(res.Output), blank.text(res.Error)
	return res
}

// The tokens the step is handed, in each form it could print them in
// (tokenForms), which are blanked out of what is kept of it.
func (run agentRun) tokens() []string {
	tokens, users := []string{run.MCPToken, run.CredentialsToken, run.Egress.token()}, []string{egressUser}
	if run.LLM != nil {
		tokens = append(tokens, run.LLM.Token)
	}
	if run.Git != nil {
		tokens, users = append(tokens, run.Git.Token), append(users, run.Git.Username)
	}
	return tokenForms(tokens, users...)
}

// Runs the agent in the worker and waits for the result, handing each
// message of its conversation to onMessage as it comes in, and each line
// the worker logs of it to onLog, if not nil.
func streamAgent(ctx context.Context, workerURL string, run agentRun, onMessage func(json.RawMessage), onLog func(workerLogLine)) runResult {
	failed := func(err error) runResult {
		if ctx.Err() != nil {
			return runResult{Error: stopReason(ctx)}
		}
		return runResult{Error: "worker unavailable: " + err.Error()}
	}
	resp, err := requestWorker(ctx, http.MethodPost, workerURL+"/run", run)
	if err != nil {
		return failed(err)
	}
	defer resp.Body.Close()
	// A record per line: each message as it ends, then the result.
	dec := json.NewDecoder(resp.Body)
	for {
		var rec struct {
			Message json.RawMessage `json:"message"`
			Log     *workerLogLine  `json:"log"`
			Result  *runResult      `json:"result"`
		}
		if err := dec.Decode(&rec); err != nil {
			if errors.Is(err, io.EOF) {
				err = errors.New("it ended the run without a result")
			}
			return failed(err)
		}
		if rec.Result != nil {
			return *rec.Result
		}
		if rec.Message != nil {
			onMessage(rec.Message)
		}
		if rec.Log != nil && onLog != nil {
			onLog(*rec.Log)
		}
	}
}

// Checks what an agent handed in against the interface of the objects it
// generates. The worker's submit_output tool has the agent fix what breaks
// it, so this catches an agent that never handed anything in, and, through
// unkept, what the tool can't check and the step would be refused once it
// is done, such as a reference naming no record. Either gets one more try,
// and the step records the prompt of that try, which holds the rejected
// reply. An agent with a session carries it on, which holds the prompt and
// the reply already, so it is only told what went wrong. What the second
// try hands in is checked against the interface alone: what it hands in
// that would be refused, finishStep refuses, failing the step.
func followContract(ctx context.Context, db *sql.DB, workerURL string, run agentRun, c *outputContract, res runResult, stepID int64, unkept func(objects map[int64]string) string) runResult {
	out, objects, decisions, err := c.handedIn(res)
	var refused string
	if err == nil && unkept != nil {
		refused = unkept(objects)
	}
	if err != nil || refused != "" {
		ask := fmt.Sprintf("What you handed in wasn't kept: %s. Fix it and hand in what you generate by calling submit_output again now.", refused)
		if refused == "" {
			ask = fmt.Sprintf("Your reply wasn't handed in: %s. Hand in what you generate by calling submit_output now.", err)
		} else {
			err = errors.New(refused)
		}
		switch {
		case run.SessionID != "":
			run.Resume = true
			run.Prompt = ask
		case stepID != 0:
			run.Prompt = withRetry(run.Prompt, res.Output, err)
			if _, err := db.ExecContext(ctx, "UPDATE run_steps SET prompt = ? WHERE id = ?", run.Prompt, stepID); err != nil {
				log.Printf("record retry of step %d: %v", stepID, err)
			}
		default:
			run.Prompt = withRetry(run.Prompt, res.Output, err)
		}
		first := res.Commits
		res = runAgent(ctx, db, workerURL, run, stepID, 2)
		res.Commits = mergeCommits(first, res.Commits)
		if !res.OK {
			return res
		}
		if out, objects, decisions, err = c.handedIn(res); err != nil {
			return runResult{Output: res.Output, Error: "The output didn't follow the interface of what the process generates twice. The last time " + err.Error() + ".", Commits: res.Commits}
		}
	}
	return runResult{OK: true, Output: out, Objects: objects, Decisions: decisions, Commits: res.Commits}
}

// What an agent handed in, checked against the contract, and what it decided.
func (c *outputContract) handedIn(res runResult) (string, map[int64]string, map[int64]decided, error) {
	if !res.Submitted {
		return "", nil, nil, errors.New("it wasn't handed in by calling submit_output")
	}
	return c.parseDecisions(res.Output)
}

// Appends what the flow the agent works in is, in OPL, if given.
func withFlow(prompt, process, about string) string {
	if about == "" {
		return prompt
	}
	return fmt.Sprintf("%s\n\nYou carry out the process %q of the flow described below in OPL, OPM's Object-Process Language, one sentence per fact.\n\n<flow>\n%s\n</flow>\n",
		prompt, process, about)
}

// Appends each input object to the prompt, tagged with its name so the agent
// can tell them apart and match them to the prompt's wording. In part, the
// agent hands in only what it changes of what it was given (keepGiven), as
// the output format says, so it isn't told to hand in a new version.
func withInputs(prompt string, inputs []runInput, inPart bool) string {
	if len(inputs) == 0 {
		return prompt
	}
	var b strings.Builder
	b.WriteString(prompt)
	b.WriteString("\n\nYour inputs follow, one <input> element per object.")
	roles := map[string]bool{}
	for _, in := range inputs {
		roles[in.Role] = true
	}
	if roles[inputInstrument] {
		fmt.Fprintf(&b, " One whose role is %s is a reference to work with: use it, but don't change it.", inputInstrument)
	}
	switch {
	case roles[inputAffected] && inPart:
		fmt.Fprintf(&b, " One whose role is %s is yours to change: hand in what you change of it, as the output format below says.", inputAffected)
	case roles[inputAffected]:
		fmt.Fprintf(&b, " One whose role is %s is yours to change: what you hand in for it is its new version.", inputAffected)
	}
	if roles[inputRecords] {
		fmt.Fprintf(&b, " One whose role is %s is a JSON array of what earlier runs stored of the object, as its query selects them, the most like what it compares them with first if it ranks them; it may be empty.", inputRecords)
		if slices.ContainsFunc(inputs, func(in runInput) bool { return in.cutFrom() != "" }) {
			b.WriteString(" One with a matched attribute holds only the first of the records its query selected, which were as many as it says (with a +, at least so many); the rest were left out.")
		}
	}
	if roles[inputRelated] {
		fmt.Fprintf(&b, " One whose role is %s goes with another input, related to it through a reference: the record that input names, or those naming it, as one record or a JSON array of them. Use it to understand that input; a matched attribute on it says it holds only the first of so many (with a +, at least so many).", inputRelated)
	}
	b.WriteString("\n")
	for _, in := range inputs {
		matched := ""
		if n := in.cutFrom(); n != "" {
			matched = fmt.Sprintf(" matched=\"%s\"", n)
		}
		fmt.Fprintf(&b, "\n<input name=\"%s\"%s%s%s>\n%s\n</input>\n", html.EscapeString(in.Name), stateAttr(in.State), roleAttr(in.Role), matched, in.Content)
	}
	return b.String()
}

func roleAttr(role string) string {
	if role == "" || role == inputConsumed {
		return ""
	}
	return fmt.Sprintf(" role=\"%s\"", role)
}

func stateAttr(state string) string {
	if state == "" {
		return ""
	}
	return fmt.Sprintf(" state=\"%s\"", html.EscapeString(state))
}

// Appends the work a human reviewed and their instructions, so the agent
// works on that rather than starting over.
func withChangeRequest(prompt string, cr *changeRequest) string {
	if cr == nil {
		return prompt
	}
	var b strings.Builder
	b.WriteString(prompt)
	if cr.State == "" {
		fmt.Fprintf(&b, "\n\nThe reviewer %q requested changes. Revise the work below following their instructions.\n",
			cr.Reviewer)
	} else {
		fmt.Fprintf(&b, "\n\nThe reviewer %q marked the work below as %q. Act on it following their instructions.\n",
			cr.Reviewer, cr.State)
	}
	for _, in := range cr.Reviewed {
		fmt.Fprintf(&b, "\n<reviewed name=\"%s\"%s>\n%s\n</reviewed>\n", html.EscapeString(in.Name), stateAttr(in.State), in.Content)
	}
	fmt.Fprintf(&b, "\n<change_request>\n%s\n</change_request>\n", cr.Instructions)
	return b.String()
}

func callWorker(ctx context.Context, method, url string, in, out any) error {
	resp, err := requestWorker(ctx, method, url, in)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("decode response: %w", err)
	}
	return nil
}

// The token the worker takes requests with, WORKER_TOKEN, so nothing but
// the webapp can have it run anything; empty for a worker that needs none.
var workerToken string

// Sends a request to the worker with its token; the reply is the caller's
// to read and close if it succeeded. No client timeout: agent runs can take
// minutes, and the worker enforces its own limit.
func requestWorker(ctx context.Context, method, url string, in any) (*http.Response, error) {
	req, err := workerRequest(ctx, method, url, in)
	if err != nil {
		return nil, err
	}
	return doWorker(req)
}

// A request to the worker with its token, for the caller to add to.
func workerRequest(ctx context.Context, method, url string, in any) (*http.Request, error) {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if workerToken != "" {
		req.Header.Set("Authorization", "Bearer "+workerToken)
	}
	return req, nil
}

// Sends the request; the reply is the caller's to read and close if it
// succeeded.
func doWorker(req *http.Request) (*http.Response, error) {
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		return nil, fmt.Errorf("status %d: %s", resp.StatusCode, bytes.TrimSpace(msg))
	}
	return resp, nil
}
