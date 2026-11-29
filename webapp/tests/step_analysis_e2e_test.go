package tests

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// An analysis of an agent step, as GET /api/runs/{run}/steps/{step}/analysis
// returns it; see step_analysis.go.
type stepAnalysis struct {
	ID       int64  `json:"id"`
	Run      int64  `json:"run"`
	Step     int64  `json:"step"`
	Status   string `json:"status"`
	Model    string `json:"model"`
	BasedOn  string `json:"basedOn"`
	Summary  string `json:"summary"`
	Findings []struct {
		Title    string `json:"title"`
		Evidence string `json:"evidence"`
		Advice   string `json:"advice"`
		Gain     string `json:"gain"`
	} `json:"findings"`
	Prompt      string     `json:"prompt"`
	Dropped     []string   `json:"dropped"`
	Error       string     `json:"error"`
	AppliedAt   *time.Time `json:"appliedAt"`
	AppliedBy   string     `json:"appliedBy"`
	Process     *int64     `json:"process"`
	BoardPrompt string     `json:"boardPrompt"`
}

// The analysis's name in the worker, which the fake worker answers by.
const analystName = "Prompt analysis"

func analysisPath(run, step int64) string {
	return fmt.Sprintf("/api/runs/%d/steps/%d/analysis", run, step)
}

// The step's latest analysis, once it is over.
func analysisOver(a *app, run, step int64) stepAnalysis {
	a.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		var an *stepAnalysis
		a.call("GET", analysisPath(run, step), nil, http.StatusOK, &an)
		if an != nil && an.Status != stepActive {
			return *an
		}
		if time.Now().After(deadline) {
			a.t.Fatalf("the analysis of step %d is still going: %+v", step, an)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// An analysis replying with findings and the prompt rewritten.
func analysisReply(prompt string) runResult {
	return runResult{OK: true, Output: "```json\n" + fmt.Sprintf(`{
		"summary": "It spent a minute finding the search tool.",
		"findings": [{"title": "Name the search tool", "evidence": "#1 and #2 searched for 20s", "advice": "Say to call mcp__jira__search.", "gain": "time"}],
		"prompt": %q
	}`, prompt) + "\n```"}
}

// A flow whose one agent searched for a tool twice before calling it, run
// to its end; the run and its step.
func analyzedRun(a *app, prompt string) (flow, process, runDetail, step) {
	a.t.Helper()
	f := a.newFlow(fmt.Sprintf("Analyzed %d", time.Now().UnixNano()))
	p := a.agent(f.ID, "Summarize", prompt)
	a.startAt(f.ID, p.ID)
	call := func(id, name string, args map[string]any) map[string]any {
		return map[string]any{"role": "assistant", "content": []map[string]any{{"type": "toolCall", "id": id, "name": name, "arguments": args}}}
	}
	result := func(id, name, text string) map[string]any {
		return map[string]any{"role": "toolResult", "toolCallId": id, "toolName": name, "content": []map[string]any{{"type": "text", "text": text}}}
	}
	a.worker.onMessages("Summarize",
		map[string]any{"role": "user", "content": prompt},
		call("c1", "mcp", map[string]any{"action": "search", "query": "jira"}), result("c1", "mcp", "nothing"),
		call("c2", "mcp", map[string]any{"action": "search", "query": "issue"}), result("c2", "mcp", "mcp__jira__search"),
		call("c3", "mcp__jira__search", map[string]any{"jql": "key = T-1"}), result("c3", "mcp__jira__search", "the ticket"),
		map[string]any{"role": "assistant", "content": []map[string]any{{"type": "text", "text": "It is about logging in."}}},
	)
	a.worker.onAgent("Summarize", func(context.Context, agentRun) runResult {
		return runResult{OK: true, Output: "It is about logging in."}
	})
	d := a.finish(a.startRun(f.ID).ID)
	if d.Status != runDone {
		a.t.Fatalf("the run ended %s: %s", d.Status, describeSteps(d))
	}
	return f, p, d, onlyStep(a.t, d, "Summarize")
}

func processPrompt(a *app, f, p int64) string {
	a.t.Helper()
	for _, q := range verProcesses(a, f) {
		if q.ID == p {
			return q.Prompt
		}
	}
	a.t.Fatalf("flow %d has no process %d", f, p)
	return ""
}

// Analyzing an agent step has the model read the process's prompt, the
// step's conversation with its timings and what the app counted of its
// calls, without tools; what it finds is kept with the step, and its
// rewrite applied to the process on the board once someone asks, unless
// the prompt there changed since they looked.
func TestAnalysisSuggestsAPromptAndAppliesIt(t *testing.T) {
	parallel(t)
	a := newApp(t)
	f, p, d, s := analyzedRun(a, "Summarize the ticket.")
	var none *stepAnalysis
	a.call("GET", analysisPath(d.ID, s.ID), nil, http.StatusOK, &none)
	if none != nil {
		t.Fatalf("a step never analyzed has %+v", none)
	}

	release := make(chan struct{})
	a.worker.onAgent(analystName, func(ctx context.Context, _ agentRun) runResult {
		select {
		case <-release:
		case <-ctx.Done():
		}
		return analysisReply("Call mcp__jira__search to find the ticket, then summarize it.")
	})
	var going stepAnalysis
	a.call("POST", analysisPath(d.ID, s.ID), nil, http.StatusCreated, &going)
	if going.Status != stepActive || going.BasedOn != "Summarize the ticket." || going.Process == nil || *going.Process != p.ID {
		t.Fatalf("the analysis started as %+v, want it going on the process's prompt", going)
	}
	// One at a time.
	a.refused("POST", analysisPath(d.ID, s.ID), nil, http.StatusConflict, "being analyzed already")
	close(release)
	an := analysisOver(a, d.ID, s.ID)
	if an.Status != stepDone || an.ID != going.ID || an.Summary != "It spent a minute finding the search tool." ||
		len(an.Findings) != 1 || an.Findings[0].Title != "Name the search tool" ||
		an.Prompt != "Call mcp__jira__search to find the ticket, then summarize it." || an.BoardPrompt != "Summarize the ticket." {
		t.Fatalf("the analysis = %+v", an)
	}
	// Its lists are lists, empty or not, never null, which the page would
	// fail on as it reads their length.
	var raw map[string]json.RawMessage
	a.call("GET", analysisPath(d.ID, s.ID), nil, http.StatusOK, &raw)
	if string(raw["dropped"]) != "[]" || !strings.HasPrefix(string(raw["findings"]), "[") {
		t.Errorf("the analysis's dropped = %s, findings = %s, want lists", raw["dropped"], raw["findings"])
	}

	runs := a.worker.runsOf(analystName)
	if len(runs) != 1 {
		t.Fatalf("the analysis ran %d times, want once", len(runs))
	}
	if !runs[0].NoTools {
		t.Error("the analysis ran with tools")
	}
	for _, want := range []string{
		"<process_prompt>\nSummarize the ticket.\n</process_prompt>",
		"- mcp(action=search): 2 calls",
		`#1 → mcp {"action":"search","query":"jira"}`,
		"#3 mcp__jira__search ← answered",
		"The step ended well",
		// The worker's line of the step, among its messages.
		"worker log: fake pi runs Summarize",
	} {
		if !strings.Contains(runs[0].Prompt, want) {
			t.Errorf("the analysis's prompt lacks %q:\n%s", want, runs[0].Prompt)
		}
	}

	// Applying against a prompt the board no longer has is refused.
	apply := fmt.Sprintf("/api/processes/%d/analyses/%d/apply", p.ID, an.ID)
	a.call("PATCH", fmt.Sprintf("/api/processes/%d", p.ID), map[string]any{"prompt": "Summarize the ticket briefly."}, http.StatusOK, nil)
	a.refused("POST", apply, map[string]any{"prompt": an.Prompt, "seen": an.BoardPrompt}, http.StatusConflict, "changed on the board")
	if got := processPrompt(a, f.ID, p.ID); got != "Summarize the ticket briefly." {
		t.Fatalf("the refused apply changed the prompt to %q", got)
	}
	// Against what it has now, the person's edit of the rewrite is applied.
	a.call("GET", analysisPath(d.ID, s.ID), nil, http.StatusOK, &an)
	if an.BoardPrompt != "Summarize the ticket briefly." {
		t.Fatalf("the analysis says the board's prompt is %q", an.BoardPrompt)
	}
	edited := an.Prompt + " Keep it to two sentences."
	var applied stepAnalysis
	a.call("POST", apply, map[string]any{"prompt": edited, "seen": an.BoardPrompt}, http.StatusOK, &applied)
	if applied.AppliedAt == nil || applied.BoardPrompt != edited {
		t.Errorf("the applied analysis = %+v", applied)
	}
	if got := processPrompt(a, f.ID, p.ID); got != edited {
		t.Errorf("the process's prompt = %q, want %q", got, edited)
	}
	// The run keeps the prompt it ran on.
	a.call("GET", analysisPath(d.ID, s.ID), nil, http.StatusOK, &an)
	if an.BasedOn != "Summarize the ticket." {
		t.Errorf("the analysis is now based on %q", an.BasedOn)
	}

	// Another process's analysis isn't this one's.
	other := a.agent(f.ID, "Other", "Do something else.")
	a.refused("POST", fmt.Sprintf("/api/processes/%d/analyses/%d/apply", other.ID, an.ID),
		map[string]any{"prompt": "x", "seen": "Do something else."}, http.StatusNotFound, "no analysis of this process")
	// A step that isn't an agent's isn't analyzed.
	a.refused("POST", analysisPath(d.ID, d.Steps[0].ID+1000000), nil, http.StatusNotFound, "no agent step")
}

// A rewrite dropping what the app fills in as a step starts, $SINCE here,
// goes back to the model once; a reply that can't be read, twice, fails the
// analysis, which may then be started again.
func TestAnalysisKeepsWhatTheAppFillsIn(t *testing.T) {
	parallel(t)
	a := newApp(t)
	_, _, d, s := analyzedRun(a, "Summarize the tickets changed since $SINCE.")
	replies := []runResult{
		analysisReply("Call mcp__jira__search for the tickets changed lately, then summarize them."),
		analysisReply("Call mcp__jira__search for the tickets changed since $SINCE, then summarize them."),
	}
	var asked atomic.Int32
	a.worker.onAgent(analystName, func(context.Context, agentRun) runResult {
		return replies[min(int(asked.Add(1))-1, len(replies)-1)]
	})
	a.call("POST", analysisPath(d.ID, s.ID), nil, http.StatusCreated, nil)
	an := analysisOver(a, d.ID, s.ID)
	if an.Status != stepDone || !strings.Contains(an.Prompt, "since $SINCE") || len(an.Dropped) != 0 {
		t.Fatalf("the analysis = %+v, want the rewrite keeping $SINCE", an)
	}
	runs := a.worker.runsOf(analystName)
	if len(runs) != 2 || !strings.Contains(runs[1].Prompt, "your prompt lacks $SINCE") {
		t.Fatalf("the analysis ran %d times, want twice, told what it dropped the second time", len(runs))
	}

	a.worker.onAgent(analystName, func(context.Context, agentRun) runResult { return runResult{OK: true, Output: "I can't tell."} })
	a.call("POST", analysisPath(d.ID, s.ID), nil, http.StatusCreated, nil)
	failed := analysisOver(a, d.ID, s.ID)
	if failed.Status != "error" || !strings.Contains(failed.Error, "couldn't be read") || failed.ID == an.ID {
		t.Fatalf("the analysis = %+v, want a new one failing", failed)
	}
	var latest stepAnalysis
	a.call("GET", analysisPath(d.ID, s.ID), nil, http.StatusOK, &latest)
	if latest.ID != failed.ID {
		t.Errorf("the step shows analysis %d, want the latest, %d", latest.ID, failed.ID)
	}
}

// Someone who only sees the project reads a step's analysis but neither
// starts one nor applies one; an editor does both.
func TestAnalysisIsAnEditorsToStartAndApply(t *testing.T) {
	parallel(t)
	a, prov := usersApp(t)
	usersSignIn(a, prov, usersAda)
	p := newProject(a, fmt.Sprintf("Analyzing %d", time.Now().UnixNano()))
	a.project = p.ID
	f, proc, d, s := analyzedRun(a, "Summarize the ticket.")
	// Everyone's in the project, rather than Ada's alone.
	a.call("PUT", fmt.Sprintf("/api/flows/%d/owner", f.ID), map[string]any{"kind": "global"}, http.StatusOK, nil)
	a.worker.onAgent(analystName, func(context.Context, agentRun) runResult { return analysisReply("Summarize the ticket in a line.") })
	vera, ed := usersNewPerson("Vera"), usersNewPerson("Ed")
	v, e := usersAdd(a, vera.email), usersAdd(a, ed.email)
	a.call("PUT", fmt.Sprintf("/api/projects/%d/members", p.ID), []map[string]any{{"user": v.ID, "level": "viewer"}, {"user": e.ID, "level": "editor"}},
		http.StatusOK, nil)

	usersSignIn(a, prov, vera)
	a.refused("POST", analysisPath(d.ID, s.ID), nil, http.StatusForbidden, "you only see this project")
	usersSignIn(a, prov, ed)
	var an stepAnalysis
	a.call("POST", analysisPath(d.ID, s.ID), nil, http.StatusCreated, &an)
	an = analysisOver(a, d.ID, s.ID)
	usersSignIn(a, prov, vera)
	var seen stepAnalysis
	a.call("GET", analysisPath(d.ID, s.ID), nil, http.StatusOK, &seen)
	if seen.ID != an.ID || seen.Prompt != "Summarize the ticket in a line." {
		t.Errorf("the viewer sees %+v", seen)
	}
	apply := fmt.Sprintf("/api/processes/%d/analyses/%d/apply", proc.ID, an.ID)
	body := map[string]any{"prompt": an.Prompt, "seen": an.BoardPrompt}
	a.refused("POST", apply, body, http.StatusForbidden, "you only see this project")
	usersSignIn(a, prov, ed)
	var applied stepAnalysis
	a.call("POST", apply, body, http.StatusOK, &applied)
	if applied.AppliedBy == "" || processPrompt(a, f.ID, proc.ID) != "Summarize the ticket in a line." {
		t.Errorf("the editor's apply gave %+v", applied)
	}
	var raw json.RawMessage
	a.call("GET", analysisPath(d.ID, s.ID), nil, http.StatusOK, &raw)
	if !strings.Contains(string(raw), `"appliedBy":"Ed`) {
		t.Errorf("the analysis doesn't say Ed applied it: %s", raw)
	}
}
