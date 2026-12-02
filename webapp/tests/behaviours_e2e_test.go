package tests

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// A behaviour of a struct, as its struct lists it.
type behaviourRow struct {
	ID       int64        `json:"id"`
	Struct   int64        `json:"struct"`
	Flow     int64        `json:"flow"`
	FlowName string       `json:"flowName"`
	States   []string     `json:"states"`
	Fields   []string     `json:"fields"`
	Enabled  bool         `json:"enabled"`
	Problem  string       `json:"problem"`
	Latest   []firingView `json:"latest"`
}

// A firing of a behaviour, as a struct's behaviours and a record's history
// show it.
type firingView struct {
	ID        int64  `json:"id"`
	Behaviour int64  `json:"behaviour"`
	FlowName  string `json:"flowName"`
	Record    int64  `json:"record"`
	Change    int64  `json:"change"`
	ByHand    bool   `json:"byHand"`
	FiredBy   string `json:"firedBy"`
	Status    string `json:"status"`
	Reason    string `json:"reason"`
	Run       *int64 `json:"run"`
	RunStatus string `json:"runStatus"`
}

// A shared Ticket whose rule puts it in progress once someone is assigned;
// a flow telling another system of a ticket, pushing it and, as it enters
// in progress, moving it; one assigning an open ticket, which writes it; and
// one calling a procedure that writes the ticket back, which a behaviour's
// run mustn't let it.
const behaviourBoards = `spoletta: 1
structs:
  - name: PFX Ticket
    shared: true
    attributes:
      - {name: key, unique: true}
      - {name: summary}
      - {name: assignee}
    states:
      - name: open
      - name: in progress
        rule: assignee != ""
      - name: done
procedures:
  - name: PFX Touch
    start: {next: Write back}
    objects:
      - copyOf: {flow: PFX Ticket}
      - name: Touched
        end: true
    processes:
      - name: Write back
        kind: script
        script: write
        yields: [PFX Ticket]
      - name: Finish
        kind: script
        script: finish
        takes: [PFX Ticket]
        yields: [Touched]
flows:
  - name: PFX Sync
    start: {next: Push}
    objects:
      - copyOf: {flow: PFX Ticket}
      - name: Pushed
      - name: Moved
    processes:
      - name: Push
        kind: script
        script: push
        takes: [{object: PFX Ticket, role: instrument}]
        yields: [Pushed]
      - name: Move
        kind: script
        script: move
        takes: [{object: PFX Ticket, state: in progress}]
        yields: [Moved]
  - name: PFX Start work
    start: {next: Assign}
    objects:
      - copyOf: {flow: PFX Ticket}
    processes:
      - name: Assign
        kind: script
        script: assign
        takes: [{object: PFX Ticket, query: {state: open, limit: 1}}]
        yields: [PFX Ticket]
  - name: PFX Write back
    start: {next: Call}
    objects:
      - copyOf: {flow: PFX Ticket}
      - name: Touched
    processes:
      - name: Call
        kind: subflow
        runs: PFX Touch
        yields: [Touched]
`

// The runs a behaviour started of the flow, oldest first.
func behaviourRuns(a *app, flow int64) []run {
	a.t.Helper()
	var rs []run
	a.call("GET", fmt.Sprintf("/api/runs?flow=%d&started=behaviour", flow), nil, http.StatusOK, &rs)
	for i, j := 0, len(rs)-1; i < j; i, j = i+1, j-1 {
		rs[i], rs[j] = rs[j], rs[i]
	}
	return rs
}

// Waits until a behaviour started n runs of the flow, and returns them.
func waitBehaviourRuns(a *app, flow int64, n int, what string) []run {
	a.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		rs := behaviourRuns(a, flow)
		if len(rs) >= n {
			return rs
		}
		if time.Now().After(deadline) {
			a.t.Fatalf("timed out waiting for %s: %d runs of flow %d a behaviour started, want %d", what, len(rs), flow, n)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// The ticket's content as fields.
func ticketFields(t *testing.T, r sharedRecord) map[string]string {
	t.Helper()
	var f map[string]string
	if err := json.Unmarshal(r.Content, &f); err != nil {
		t.Fatalf("record %d holds %s: %v", r.ID, r.Content, err)
	}
	return f
}

// A struct's behaviour runs its flow on a record as it enters a state the
// behaviour names, whoever moved it: a person by hand, or a run's step and
// the state its rule gave the record after, which fire one run between
// them, given the record in the state it came out in. Adding a record, and
// changing it otherwise, fire nothing. Its run stores nothing, even what a
// procedure it calls writes; a flow yielding the record can't be one. Two
// firings on one record run one after the other, in order. The record's
// history shows what each change fired, and the OPL of a board with a copy
// of the struct what triggers it.
func TestBehaviours(t *testing.T) {
	parallel(t)
	a := newApp(t)
	pfx := fmt.Sprintf("bh%d", time.Now().UnixNano())
	res := setupImportOK(a, strings.ReplaceAll(behaviourBoards, "PFX", pfx))
	ticket := prImported(t, res, pfx+" Ticket")
	syncFlow := prImported(t, res, pfx+" Sync")
	startWork := prImported(t, res, pfx+" Start work")
	writeBack := prImported(t, res, pfx+" Write back")
	name := pfx + " Ticket"

	// Push holds the ticket keyed as gate says until let go.
	var mu sync.Mutex
	gate, held := "", make(chan struct{})
	a.worker.onScript("Push", func(ctx context.Context, run scriptRun) runResult {
		for _, in := range run.Inputs {
			if in.Name != name {
				continue
			}
			var f map[string]string
			if err := json.Unmarshal([]byte(in.Content), &f); err != nil {
				return runResult{Error: err.Error()}
			}
			mu.Lock()
			wait := gate != "" && f["key"] == gate
			mu.Unlock()
			if wait {
				select {
				case <-held:
				case <-ctx.Done():
				}
			}
			return runResult{OK: true, Output: `{"data": "pushed ` + f["key"] + `"}`}
		}
		return runResult{Error: fmt.Sprintf("given no ticket but %+v", run.Inputs)}
	})
	a.worker.onScript("Move", func(context.Context, scriptRun) runResult { return runResult{OK: true, Output: `{"data": "moved"}`} })
	a.worker.onScript("Assign", func(_ context.Context, run scriptRun) runResult {
		var records []map[string]string
		if len(run.Inputs) != 1 || json.Unmarshal([]byte(run.Inputs[0].Content), &records) != nil || len(records) != 1 {
			return runResult{Error: fmt.Sprintf("given %+v", run.Inputs)}
		}
		records[0]["assignee"] = "ada"
		out, _ := json.Marshal(records[0])
		return runResult{OK: true, Output: string(out)}
	})
	a.worker.onScript("Write back", func(context.Context, scriptRun) runResult {
		return runResult{OK: true, Output: `{"key": "T-1", "summary": "Touched", "assignee": "procedure"}`}
	})
	a.worker.onScript("Finish", func(context.Context, scriptRun) runResult { return runResult{OK: true, Output: `{"data": "done"}`} })

	// A flow publishing no version, or writing the record, can't be a
	// behaviour; one only telling another system can, on a state and a
	// field the struct has.
	path := fmt.Sprintf("/api/structs/%d/behaviours", ticket)
	a.refused("POST", path, map[string]any{"flow": syncFlow, "states": []string{"in progress"}}, http.StatusBadRequest, "publishes no version")
	for _, f := range []int64{syncFlow, startWork, writeBack} {
		pubPublish(a, f, "")
	}
	a.refused("POST", path, map[string]any{"flow": startWork, "states": []string{"in progress"}}, http.StatusBadRequest, `"Assign" yields`)
	a.refused("POST", path, map[string]any{"flow": syncFlow, "states": []string{"started"}}, http.StatusBadRequest, `no state "started"`)
	a.refused("POST", path, map[string]any{"flow": syncFlow, "fields": []string{"title"}}, http.StatusBadRequest, `no field "title"`)
	var moved behaviourRow
	a.call("POST", path, map[string]any{"flow": syncFlow, "states": []string{"in progress"}}, http.StatusCreated, &moved)
	if !moved.Enabled || moved.Flow != syncFlow || moved.Problem != "" {
		t.Fatalf("added %+v", moved)
	}
	var listed struct {
		Behaviours []behaviourRow `json:"behaviours"`
		Flows      []struct {
			ID      int64  `json:"id"`
			Problem string `json:"problem"`
		} `json:"flows"`
	}
	a.call("GET", path, nil, http.StatusOK, &listed)
	if len(listed.Behaviours) != 1 || listed.Behaviours[0].ID != moved.ID {
		t.Errorf("the struct's behaviours: %+v", listed.Behaviours)
	}
	offered := map[int64]string{}
	for _, f := range listed.Flows {
		offered[f.ID] = f.Problem
	}
	if p, ok := offered[syncFlow]; !ok || p != "" {
		t.Errorf("the flows offered: %+v, want %d with no problem", listed.Flows, syncFlow)
	}
	if p := offered[startWork]; !strings.Contains(p, `"Assign" yields`) {
		t.Errorf("the flows offered: %+v, want %d saying it yields the ticket", listed.Flows, startWork)
	}

	// The OPL of a board with a copy says what triggers it.
	var opl struct {
		Text string `json:"text"`
	}
	a.call("GET", fmt.Sprintf("/api/flows/%d/opl", startWork), nil, http.StatusOK, &opl)
	if want := fmt.Sprintf(`entering "in progress" triggers a behaviour of its struct, "%s Sync"`, pfx); !strings.Contains(opl.Text, want) {
		t.Errorf("the OPL says\n%s\nwant it to say %s", opl.Text, want)
	}

	// Added, a record fires nothing; moved into in progress by hand, it does.
	one := taskRecord(a, ticket, map[string]any{"key": "T-1", "summary": "Login fails", "assignee": ""}, "open")
	edit := func(r sharedRecord, fields map[string]any, state string) {
		t.Helper()
		a.call("PUT", fmt.Sprintf("/api/structs/%d/records/%d", ticket, r.ID), map[string]any{"content": fields, "state": state}, http.StatusOK, nil)
	}
	edit(one, map[string]any{"key": "T-1", "summary": "Login fails", "assignee": ""}, "in progress")
	first := waitBehaviourRuns(a, syncFlow, 1, "the run moving T-1")[0]
	if first.Behaviour == nil || *first.Behaviour != name || first.BehaviourRecord == nil || *first.BehaviourRecord != one.ID {
		t.Errorf("the run started by %v on %v, want %s's behaviour on record %d", first.Behaviour, first.BehaviourRecord, name, one.ID)
	}
	d := a.finish(first.ID)
	if d.Status != runDone {
		t.Fatalf("the behaviour's run ended %s: %s", d.Status, describeSteps(d))
	}
	onlyStep(t, d, "Push")
	onlyStep(t, d, "Move")
	given := false
	for _, o := range d.Objects {
		if o.Name == name {
			given = o.State == "in progress" && strings.Contains(o.Content, `"T-1"`)
		}
	}
	if !given {
		t.Errorf("the run was given %+v, want T-1 in progress", d.Objects)
	}
	cs := recordChangesOf(a, ticket, one.ID)
	if len(cs) != 2 || len(cs[0].Fired) != 1 || cs[0].Fired[0].Run == nil || *cs[0].Fired[0].Run != first.ID || cs[0].Fired[0].Status != "started" || len(cs[1].Fired) != 0 {
		t.Errorf("T-1's history: %s; fired %+v", describeChanges(cs), firedOf(cs))
	}

	// Changed otherwise, it fires none.
	edit(one, map[string]any{"key": "T-1", "summary": "Login fails on Safari", "assignee": ""}, "in progress")

	// A run's step writing a ticket, and the state its rule gives it after,
	// fire one run, given it in progress.
	two := taskRecord(a, ticket, map[string]any{"key": "T-2", "summary": "Export", "assignee": ""}, "open")
	if d := a.finish(a.startRun(startWork).ID); d.Status != runDone {
		t.Fatalf("starting work ended %s: %s", d.Status, describeSteps(d))
	}
	rs := waitBehaviourRuns(a, syncFlow, 2, "the run moving T-2")
	second := rs[1]
	if second.BehaviourRecord == nil || *second.BehaviourRecord != two.ID {
		t.Fatalf("the second run is on record %v, want %d", second.BehaviourRecord, two.ID)
	}
	d = a.finish(second.ID)
	for _, o := range d.Objects {
		if o.Name == name && (o.State != "in progress" || !strings.Contains(o.Content, `"ada"`)) {
			t.Errorf("the run was given T-2 as %s %s, want it in progress, assigned", o.State, o.Content)
		}
	}
	cs = recordChangesOf(a, ticket, two.ID)
	if len(cs) != 2 || cs[0].State != "in progress" || len(cs[0].Fired) != 1 {
		t.Errorf("T-2's history: %s; fired %+v", describeChanges(cs), firedOf(cs))
	}

	// A behaviour on the summary runs a flow whose procedure writes the
	// ticket back, which stores nothing.
	var touched behaviourRow
	a.call("POST", path, map[string]any{"flow": writeBack, "fields": []string{"summary"}}, http.StatusCreated, &touched)
	edit(one, map[string]any{"key": "T-1", "summary": "Login fails on Firefox", "assignee": ""}, "in progress")
	wb := waitBehaviourRuns(a, writeBack, 1, "the run writing T-1 back")[0]
	if d := a.finish(wb.ID); d.Status != runDone {
		t.Fatalf("the run writing back ended %s: %s", d.Status, describeSteps(d))
	}
	now := sharedRecords2(a, ticket)[one.ID]
	if f := ticketFields(t, now); f["summary"] != "Login fails on Firefox" || f["assignee"] != "" || now.State != "in progress" {
		t.Errorf("T-1 after a behaviour's procedure wrote it back: %s %s", now.State, now.Content)
	}
	cs = recordChangesOf(a, ticket, one.ID)
	if len(cs) != 4 || cs[0].Kind != "edited" {
		t.Errorf("T-1's history after it was written back: %s", describeChanges(cs))
	}
	// Neither the summary nor moving T-2 fired the moving behaviour again.
	if rs := behaviourRuns(a, syncFlow); len(rs) != 2 {
		t.Errorf("%d runs of the sync flow, want 2", len(rs))
	}
	a.call("DELETE", fmt.Sprintf("%s/%d", path, touched.ID), nil, http.StatusNoContent, nil)

	// Two firings on a record go one after the other.
	three := taskRecord(a, ticket, map[string]any{"key": "T-3", "summary": "Search", "assignee": ""}, "open")
	mu.Lock()
	gate = "T-3"
	mu.Unlock()
	edit(three, map[string]any{"key": "T-3", "summary": "Search", "assignee": ""}, "in progress")
	rs = waitBehaviourRuns(a, syncFlow, 3, "the first run on T-3")
	running := rs[2]
	a.waitStep(running.ID, "Push", "active")
	edit(three, map[string]any{"key": "T-3", "summary": "Search", "assignee": ""}, "open")
	edit(three, map[string]any{"key": "T-3", "summary": "Search", "assignee": ""}, "in progress")
	time.Sleep(4 * time.Second)
	if rs := behaviourRuns(a, syncFlow); len(rs) != 3 {
		t.Fatalf("%d runs of the sync flow while the first on T-3 goes, want 3", len(rs))
	}
	cs = recordChangesOf(a, ticket, three.ID)
	if len(cs[0].Fired) != 1 || cs[0].Fired[0].Status != "pending" {
		t.Errorf("T-3's latest change fired %+v, want one waiting", cs[0].Fired)
	}
	close(held)
	ended := a.finish(running.ID)
	rs = waitBehaviourRuns(a, syncFlow, 4, "the second run on T-3")
	last := a.finish(rs[3].ID)
	if last.StartedAt.Before(*ended.FinishedAt) {
		t.Errorf("the second run on T-3 started %v, before the first ended %v", last.StartedAt, *ended.FinishedAt)
	}

	// Turned off, it fires nothing.
	a.call("PUT", fmt.Sprintf("%s/%d", path, moved.ID), map[string]any{"flow": syncFlow, "states": []string{"in progress"}, "enabled": false}, http.StatusOK, nil)
	edit(three, map[string]any{"key": "T-3", "summary": "Search", "assignee": ""}, "open")
	edit(three, map[string]any{"key": "T-3", "summary": "Search", "assignee": ""}, "in progress")
	time.Sleep(3500 * time.Millisecond)
	if rs := behaviourRuns(a, syncFlow); len(rs) != 4 {
		t.Errorf("%d runs of the sync flow once its behaviour was turned off, want 4", len(rs))
	}
}

// A behaviour turned on runs only the version its flow published, which
// changes nothing here: turning it on needs one, and while it is on the
// flow neither publishes a version that would change something, by saving
// the board or picking an older one, nor stops publishing; the board holds
// that as an error, which Run refuses too, and lists the behaviour. Turned
// off, the flow does as it likes, and turning it on again is checked
// against what it then published; turning it off is never refused.
func TestBehaviourVersions(t *testing.T) {
	parallel(t)
	a := newApp(t)
	pfx := fmt.Sprintf("bv%d", time.Now().UnixNano())
	boards := strings.ReplaceAll(behaviourBoards, "PFX", pfx)
	res := setupImportOK(a, boards)
	ticket := prImported(t, res, pfx+" Ticket")
	syncFlow := prImported(t, res, pfx+" Sync")
	path := fmt.Sprintf("/api/structs/%d/behaviours", ticket)
	if ps := prbGet(a, syncFlow); len(ps.Behaviours) != 0 {
		t.Errorf("a flow no behaviour runs lists %+v", ps.Behaviours)
	}

	// Added turned off, it needs no version; turned on, it does.
	var bh behaviourRow
	a.call("POST", path, map[string]any{"flow": syncFlow, "states": []string{"in progress"}, "enabled": false}, http.StatusCreated, &bh)
	behaviour := fmt.Sprintf("%s/%d", path, bh.ID)
	on := func(enabled bool) map[string]any {
		return map[string]any{"flow": syncFlow, "states": []string{"in progress"}, "enabled": enabled}
	}
	a.refused("PUT", behaviour, on(true), http.StatusBadRequest, "publishes no version")
	clean := pubPublish(a, syncFlow, "clean")
	a.call("PUT", behaviour, on(true), http.StatusOK, nil)

	// The board lists the behaviour, with its struct and what fires it.
	ps := prbGet(a, syncFlow)
	if len(ps.Behaviours) != 1 || ps.Behaviours[0].Struct == nil || *ps.Behaviours[0].Struct != ticket ||
		ps.Behaviours[0].Name != pfx+" Ticket" || len(ps.Behaviours[0].States) != 1 || ps.Behaviours[0].States[0] != "in progress" {
		t.Errorf("the board lists %+v", ps.Behaviours)
	}
	for _, p := range ps.Problems {
		if p.Rule == "behaviour" {
			t.Errorf("a sound behaviour's board: %s", prbDescribe(ps.Problems))
		}
	}

	// Push yielding the ticket: an error on the board, which Run refuses,
	// and neither publishing the board nor the version saved of it is
	// taken, nor stopping publishing; what is published stays.
	setupImportOK(a, strings.Replace(boards, "yields: [Pushed]", "yields: [Pushed, "+pfx+" Ticket]", 1))
	ps = prbGet(a, syncFlow)
	if !slices.ContainsFunc(ps.Problems, func(p prbProblem) bool {
		return p.Level == "error" && p.Rule == "behaviour" && strings.Contains(p.Message, `"Push" yields`) && strings.Contains(p.Message, "turning it off")
	}) {
		t.Errorf("the board yielding its record: %s", prbDescribe(ps.Problems))
	}
	a.refused("POST", fmt.Sprintf("/api/runs?flow=%d", syncFlow), nil, http.StatusConflict, `"Push" yields`)
	a.refused("POST", fmt.Sprintf("/api/versions?flow=%d", syncFlow), map[string]any{"publish": true}, http.StatusConflict, "turn the behaviour off")
	var saved version
	a.call("POST", fmt.Sprintf("/api/versions?flow=%d", syncFlow), map[string]any{"note": "yields"}, http.StatusCreated, &saved)
	a.refused("POST", fmt.Sprintf("/api/versions/%d/publish", saved.ID), nil, http.StatusConflict, `"Push" yields`)
	a.refused("DELETE", fmt.Sprintf("/api/versions/published?flow=%d", syncFlow), nil, http.StatusConflict, "turn the behaviour off")
	if l := pubList(a, syncFlow); l.Published == nil || *l.Published != clean.ID {
		t.Errorf("published %v, want version %d still", l.Published, clean.ID)
	}

	// Turned off, the flow publishes it and stops publishing; turned on
	// again, it needs a version published it can run.
	a.call("PUT", behaviour, on(false), http.StatusOK, nil)
	if ps := prbGet(a, syncFlow); len(ps.Behaviours) != 0 || slices.ContainsFunc(ps.Problems, func(p prbProblem) bool { return p.Rule == "behaviour" }) {
		t.Errorf("a flow whose behaviour is off: %+v; %s", ps.Behaviours, prbDescribe(ps.Problems))
	}
	a.call("POST", fmt.Sprintf("/api/versions/%d/publish", saved.ID), nil, http.StatusOK, nil)
	a.refused("PUT", behaviour, on(true), http.StatusBadRequest, `"Push" yields`)
	a.call("DELETE", fmt.Sprintf("/api/versions/published?flow=%d", syncFlow), nil, http.StatusOK, nil)
	a.refused("PUT", behaviour, on(true), http.StatusBadRequest, "publishes no version")
	var listed struct {
		Behaviours []behaviourRow `json:"behaviours"`
	}
	a.call("GET", path, nil, http.StatusOK, &listed)
	if len(listed.Behaviours) != 1 || !strings.Contains(listed.Behaviours[0].Problem, "publishes no version") {
		t.Errorf("the struct lists %+v", listed.Behaviours)
	}
	a.call("POST", fmt.Sprintf("/api/versions/%d/publish", clean.ID), nil, http.StatusOK, nil)
	a.call("PUT", behaviour, on(true), http.StatusOK, nil)

	// Turning it off as it is, naming no flow, is never refused, its flow
	// in the trash too; turning it on is.
	a.call("DELETE", fmt.Sprintf("/api/flows/%d", syncFlow), nil, http.StatusNoContent, nil)
	var off behaviourRow
	a.call("PUT", behaviour, map[string]any{"enabled": false}, http.StatusOK, &off)
	if off.Enabled || off.Flow != syncFlow || len(off.States) != 1 || off.States[0] != "in progress" {
		t.Errorf("turned off: %+v", off)
	}
	a.refused("PUT", behaviour, map[string]any{"enabled": true}, http.StatusBadRequest, "its flow is in the trash")
}

// A person runs a struct's behaviours by hand on records ticked on the
// Records page, whatever fires them: each behaviour turned on, or those
// named, runs on each record, given it as it stands, in its state, so only
// the processes for that state run, its run saying it was run by hand. One
// on a record waits behind the firings on it noted before, and names the
// record's latest change as it starts, which the record's history lists it
// under. Records deleted get none; a behaviour turned off, or of another
// struct, is refused, as are too many runs at once.
func TestBehavioursByHand(t *testing.T) {
	parallel(t)
	a := newApp(t)
	pfx := fmt.Sprintf("bm%d", time.Now().UnixNano())
	res := setupImportOK(a, strings.ReplaceAll(behaviourBoards, "PFX", pfx))
	ticket := prImported(t, res, pfx+" Ticket")
	syncFlow := prImported(t, res, pfx+" Sync")
	name := pfx + " Ticket"

	// Push holds the ticket keyed as gate says until let go.
	var mu sync.Mutex
	gate, held := "", make(chan struct{})
	a.worker.onScript("Push", func(ctx context.Context, run scriptRun) runResult {
		for _, in := range run.Inputs {
			var f map[string]string
			if in.Name != name || json.Unmarshal([]byte(in.Content), &f) != nil {
				continue
			}
			mu.Lock()
			wait := gate != "" && f["key"] == gate
			mu.Unlock()
			if wait {
				select {
				case <-held:
				case <-ctx.Done():
				}
			}
			return runResult{OK: true, Output: `{"data": "pushed ` + f["key"] + `"}`}
		}
		return runResult{Error: fmt.Sprintf("given no ticket but %+v", run.Inputs)}
	})
	a.worker.onScript("Move", func(context.Context, scriptRun) runResult { return runResult{OK: true, Output: `{"data": "moved"}`} })

	pubPublish(a, syncFlow, "")
	path := fmt.Sprintf("/api/structs/%d/behaviours", ticket)
	var moved behaviourRow
	a.call("POST", path, map[string]any{"flow": syncFlow, "states": []string{"in progress"}}, http.StatusCreated, &moved)
	byHand := fmt.Sprintf("/api/structs/%d/records/behaviours", ticket)

	// An open ticket and one in progress, neither of which fired anything.
	open := taskRecord(a, ticket, map[string]any{"key": "T-1", "summary": "Login fails", "assignee": ""}, "open")
	going := taskRecord(a, ticket, map[string]any{"key": "T-2", "summary": "Export", "assignee": "ada"}, "in progress")
	a.refused("POST", byHand, map[string]any{"ids": []int64{}}, http.StatusBadRequest, "name the records")

	// Run by hand on both, naming no behaviour, the one turned on runs on
	// each: the open ticket given open, so Push runs and Move, waiting for
	// in progress, doesn't; the other given in progress, so both run.
	var noted struct {
		Records int `json:"records"`
		Runs    int `json:"runs"`
	}
	a.call("POST", byHand, map[string]any{"ids": []int64{open.ID, going.ID}}, http.StatusOK, &noted)
	if noted.Records != 2 || noted.Runs != 2 {
		t.Errorf("noted %+v, want 2 runs on 2 records", noted)
	}
	rs := waitBehaviourRuns(a, syncFlow, 2, "the runs by hand")
	runOn := map[int64]run{}
	for _, r := range rs {
		if r.BehaviourRecord != nil {
			runOn[*r.BehaviourRecord] = r
		}
		if r.BehaviourByHand == nil || *r.BehaviourByHand != "" || r.Behaviour == nil || *r.Behaviour != name {
			t.Errorf("run %d started by %v, by hand %v, want %s's behaviour run by hand by nobody signed in", r.ID, r.Behaviour, r.BehaviourByHand, name)
		}
	}
	given := func(d runDetail) string {
		for _, o := range d.Objects {
			if o.Name == name {
				return o.State + " " + o.Content
			}
		}
		return ""
	}
	d := a.finish(runOn[open.ID].ID)
	if d.Status != runDone {
		t.Fatalf("the run on the open ticket ended %s: %s", d.Status, describeSteps(d))
	}
	onlyStep(t, d, "Push")
	if ss := stepsOf(d, "Move"); len(ss) != 0 {
		t.Errorf("Move ran on the open ticket: %s", describeSteps(d))
	}
	if g := given(d); !strings.HasPrefix(g, "open ") || !strings.Contains(g, `"T-1"`) {
		t.Errorf("the run on T-1 was given %s, want it open", g)
	}
	d = a.finish(runOn[going.ID].ID)
	onlyStep(t, d, "Push")
	onlyStep(t, d, "Move")
	var logs []struct {
		Message string `json:"message"`
	}
	a.call("GET", fmt.Sprintf("/api/runs/%d/logs", d.ID), nil, http.StatusOK, &logs)
	if !slices.ContainsFunc(logs, func(l struct {
		Message string `json:"message"`
	}) bool {
		return strings.Contains(l.Message, fmt.Sprintf("run by hand on its record %d", going.ID))
	}) {
		t.Errorf("the run's log says %+v", logs)
	}
	cs := recordChangesOf(a, ticket, open.ID)
	if len(cs) != 1 || len(cs[0].Fired) != 1 || !cs[0].Fired[0].ByHand || cs[0].Fired[0].Status != "started" ||
		cs[0].Fired[0].Run == nil || *cs[0].Fired[0].Run != runOn[open.ID].ID {
		t.Errorf("T-1's history: %s; fired %+v", describeChanges(cs), firedOf(cs))
	}
	var listed struct {
		Behaviours []behaviourRow `json:"behaviours"`
	}
	a.call("GET", path, nil, http.StatusOK, &listed)
	if len(listed.Behaviours) != 1 || len(listed.Behaviours[0].Latest) == 0 || !listed.Behaviours[0].Latest[0].ByHand {
		t.Errorf("the struct lists %+v", listed.Behaviours)
	}

	// One on a ticket whose change fired a run still going waits for it,
	// listed under the ticket's latest change; then it runs, given the
	// ticket as it stands as it starts, after a later edit too, which fires
	// nothing as it doesn't enter in progress.
	three := taskRecord(a, ticket, map[string]any{"key": "T-3", "summary": "Search", "assignee": ""}, "open")
	mu.Lock()
	gate = "T-3"
	mu.Unlock()
	a.call("PUT", fmt.Sprintf("/api/structs/%d/records/%d", ticket, three.ID),
		map[string]any{"content": map[string]any{"key": "T-3", "summary": "Search", "assignee": ""}, "state": "in progress"}, http.StatusOK, nil)
	rs = waitBehaviourRuns(a, syncFlow, 3, "the run T-3 entering in progress fired")
	first := rs[2]
	a.waitStep(first.ID, "Push", "active")
	a.call("POST", byHand, map[string]any{"ids": []int64{three.ID}, "behaviours": []int64{moved.ID}}, http.StatusOK, &noted)
	a.call("PUT", fmt.Sprintf("/api/structs/%d/records/%d", ticket, three.ID),
		map[string]any{"content": map[string]any{"key": "T-3", "summary": "Search on Safari", "assignee": ""}, "state": "in progress"}, http.StatusOK, nil)
	time.Sleep(2 * time.Second)
	if rs := behaviourRuns(a, syncFlow); len(rs) != 3 {
		t.Fatalf("%d runs of the sync flow while the first on T-3 goes, want 3", len(rs))
	}
	cs = recordChangesOf(a, ticket, three.ID)
	if len(cs) != 3 || len(cs[1].Fired) != 2 || !cs[1].Fired[1].ByHand || cs[1].Fired[1].Status != "pending" {
		t.Errorf("T-3's history while its run by hand waits: %s; fired %+v", describeChanges(cs), firedOf(cs))
	}
	close(held)
	ended := a.finish(first.ID)
	rs = waitBehaviourRuns(a, syncFlow, 4, "the run by hand on T-3")
	last := a.finish(rs[3].ID)
	if last.StartedAt.Before(*ended.FinishedAt) {
		t.Errorf("the run by hand on T-3 started %v, before the one before it ended %v", last.StartedAt, *ended.FinishedAt)
	}
	if g := given(last); !strings.Contains(g, "Search on Safari") {
		t.Errorf("the run by hand on T-3 was given %s, want it as it stands", g)
	}
	cs = recordChangesOf(a, ticket, three.ID)
	if len(cs) != 3 || len(cs[0].Fired) != 1 || !cs[0].Fired[0].ByHand || cs[0].Fired[0].Status != "started" || len(cs[1].Fired) != 1 {
		t.Errorf("T-3's history once its run by hand started: %s; fired %+v", describeChanges(cs), firedOf(cs))
	}

	// A record deleted gets none; too many runs at once, a behaviour of
	// another struct and one turned off are refused.
	a.call("POST", fmt.Sprintf("/api/structs/%d/records/delete", ticket), map[string]any{"ids": []int64{open.ID}}, http.StatusOK, nil)
	a.call("POST", byHand, map[string]any{"ids": []int64{open.ID}}, http.StatusOK, &noted)
	if noted.Records != 0 || noted.Runs != 0 {
		t.Errorf("noted %+v on a record deleted, want none", noted)
	}
	many := make([]int64, 1001)
	for i := range many {
		many[i] = going.ID
	}
	a.refused("POST", byHand, map[string]any{"ids": many}, http.StatusBadRequest, "at most 1000")
	other := fmt.Sprintf("bo%d", time.Now().UnixNano())
	res = setupImportOK(a, strings.ReplaceAll(behaviourBoards, "PFX", other))
	otherFlow := prImported(t, res, other+" Sync")
	pubPublish(a, otherFlow, "")
	var elsewhere behaviourRow
	a.call("POST", fmt.Sprintf("/api/structs/%d/behaviours", prImported(t, res, other+" Ticket")),
		map[string]any{"flow": otherFlow, "states": []string{"in progress"}}, http.StatusCreated, &elsewhere)
	a.refused("POST", byHand, map[string]any{"ids": []int64{going.ID}, "behaviours": []int64{elsewhere.ID}}, http.StatusNotFound, "no such behaviour")
	a.call("PUT", fmt.Sprintf("%s/%d", path, moved.ID), map[string]any{"enabled": false}, http.StatusOK, nil)
	a.refused("POST", byHand, map[string]any{"ids": []int64{going.ID}, "behaviours": []int64{moved.ID}}, http.StatusBadRequest, "is off")
	a.refused("POST", byHand, map[string]any{"ids": []int64{going.ID}}, http.StatusBadRequest, "no behaviour turned on")
	if rs := behaviourRuns(a, syncFlow); len(rs) != 4 {
		t.Errorf("%d runs of the sync flow, want 4", len(rs))
	}
}

// Each change's firings, the latest change first.
func firedOf(cs []recordChange) [][]firingView {
	var out [][]firingView
	for _, c := range cs {
		out = append(out, c.Fired)
	}
	return out
}

// The struct's records by id.
func sharedRecords2(a *app, s int64) map[int64]sharedRecord {
	a.t.Helper()
	var rs struct {
		Records []sharedRecord `json:"records"`
	}
	a.call("GET", fmt.Sprintf("/api/structs/%d/records", s), nil, http.StatusOK, &rs)
	out := map[int64]sharedRecord{}
	for _, r := range rs.Records {
		out[r.ID] = r
	}
	return out
}
