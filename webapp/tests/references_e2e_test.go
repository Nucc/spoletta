package tests

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
)

// A Pull Request struct, shared and told apart by its url, whose ticket
// refers to the Ticket struct's records; copied onto flow.
func refPullRequests(a *app, tickets structFlow, flow int64) (structFlow, modObject) {
	a.t.Helper()
	var s structFlow
	a.call("POST", "/api/flows", map[string]any{"name": "Pull Request", "struct": true}, http.StatusCreated, &s)
	root := modObjects(a, s.ID)[0]
	ticketRoot := modObjects(a, tickets.ID)[0]
	a.call("POST", fmt.Sprintf("/api/objects/%d/attributes", root.ID), map[string]any{"name": "id", "unique": true}, http.StatusCreated, nil)
	a.refused("POST", fmt.Sprintf("/api/objects/%d/attributes", root.ID), map[string]any{"name": "key", "unique": true, "ref": ticketRoot.ID},
		http.StatusBadRequest, "can't be unique too")
	a.refused("POST", fmt.Sprintf("/api/objects/%d/attributes", root.ID), map[string]any{"name": "key", "ref": root.ID},
		http.StatusBadRequest, "isn't shared")
	a.call("POST", fmt.Sprintf("/api/objects/%d/attributes", root.ID), map[string]any{"name": "ticket", "ref": ticketRoot.ID}, http.StatusCreated, nil)
	a.newState(root.ID, "open")
	a.newState(root.ID, "merged")
	a.call("PATCH", fmt.Sprintf("/api/objects/%d", root.ID), map[string]any{"shared": true}, http.StatusOK, nil)
	a.call("POST", fmt.Sprintf("/api/structs/%d/copies", s.ID), map[string]any{"flow": flow, "x": 0, "y": 200}, http.StatusCreated, nil)
	return s, modNamed(a.t, modObjects(a, flow), "Pull Request")
}

func refMerge(a *app, s, record int64, id, ticket string) {
	a.t.Helper()
	a.call("PUT", fmt.Sprintf("/api/structs/%d/records/%d", s, record),
		map[string]any{"content": map[string]string{"id": id, "ticket": ticket}, "state": "merged"}, http.StatusOK, nil)
}

// What refers to the records a struct's Records page lists, a column per
// struct and attribute referring to them.
type refColumn struct {
	Name      string `json:"name"`
	Attribute string `json:"attribute"`
	KeyField  string `json:"keyField"`
	Records   map[string]struct {
		Records []struct {
			ID    int64  `json:"id"`
			Key   string `json:"key"`
			State string `json:"state"`
		} `json:"records"`
		Total int `json:"total"`
	} `json:"records"`
}

func refColumns(a *app, s int64, q string) []refColumn {
	a.t.Helper()
	var page struct {
		Referring []refColumn `json:"referring"`
	}
	a.call("GET", fmt.Sprintf("/api/structs/%d/records?q=%s", s, url.QueryEscape(q)), nil, http.StatusOK, &page)
	return page.Referring
}

// The keys of the records referring to record in the column, and how many
// there are in all.
func (c refColumn) of(record int64) ([]string, int) {
	cell := c.Records[fmt.Sprint(record)]
	var keys []string
	for _, r := range cell.Records {
		keys = append(keys, r.Key+" "+r.State)
	}
	return keys, cell.Total
}

func refAddPR(a *app, s int64, id, ticket string) int64 {
	a.t.Helper()
	var r sharedRecord
	a.call("POST", fmt.Sprintf("/api/structs/%d/records", s),
		map[string]any{"content": map[string]string{"id": id, "ticket": ticket}, "state": "open"}, http.StatusCreated, &r)
	return r.ID
}

// A pull request's ticket refers to a Ticket record by its id: a record
// naming a ticket there isn't is refused. A flow picking a pull request and
// following its ticket has every run take the ticket the pull request names,
// unheld, so two pull requests of one ticket run at once, and the process
// changing it moves that ticket, failing if someone else moved it
// meanwhile. A pull request naming no ticket starts no run. The ticket's
// dialog lists the pull requests referring to it, as does a column of the
// Tickets' Records page, and the setup file and OPL keep the reference and
// the follow.
func TestRecordReferences(t *testing.T) {
	parallel(t)
	a := newApp(t)
	tickets, f, ticket := pickTickets(a, "Merge pull requests")
	prs, pr := refPullRequests(a, tickets, f.ID)

	t1 := pickAdd(a, tickets.ID, "T-1", "open")
	pickAdd(a, tickets.ID, "T-2", "open")
	a.refused("POST", fmt.Sprintf("/api/structs/%d/records", prs.ID),
		map[string]any{"content": map[string]string{"id": "PR-0", "ticket": "T-9"}, "state": "open"}, http.StatusBadRequest, `ticket names "T-9", but no "Ticket" record holds it`)

	follow := func(object int64, f any) string {
		t.Helper()
		status, reply := a.do("PUT", fmt.Sprintf("/api/objects/%d/follows", object), map[string]any{"follows": f})
		if status != http.StatusNoContent {
			return strings.TrimSpace(string(reply))
		}
		return ""
	}
	// A pull request picking nothing may be followed too; see
	// TestRelatedObjectsGoTogether.
	if msg := follow(ticket.ID, map[string]any{"object": pr.ID, "attribute": "ticket"}); msg != "" {
		t.Errorf("following a Pull Request that picks nothing = %q, want it taken", msg)
	}
	a.call("PUT", fmt.Sprintf("/api/objects/%d/pick", pr.ID), map[string]any{"pick": map[string]any{"state": "open", "oldest": true}}, http.StatusNoContent, nil)
	if msg := follow(ticket.ID, map[string]any{"object": pr.ID, "attribute": "id"}); !strings.Contains(msg, "no attribute") {
		t.Errorf("following an attribute that refers to nothing = %q, want it refused", msg)
	}
	if msg := follow(ticket.ID, map[string]any{"object": pr.ID, "attribute": "ticket"}); msg != "" {
		t.Fatalf("following the Pull Request's ticket: %s", msg)
	}

	move := a.newProcess(f.ID, map[string]any{"name": "Move", "kind": kindScript, "script": "move"})
	a.link(map[string]any{"process": move.ID, "object": pr.ID, "direction": directionInput, "role": "instrument"})
	a.input(move.ID, ticket.ID)
	a.link(map[string]any{"process": move.ID, "object": ticket.ID, "direction": directionOutput, "state": pickState(t, ticket, "review")})
	a.startAt(f.ID, move.ID)

	// The ticket each step of Move was given, as the worker gets it, which
	// may be a moment after its step shows as going.
	given := make(chan string, 2)
	release := make(chan struct{})
	a.worker.onScript("Move", func(ctx context.Context, run scriptRun) runResult {
		fields, err := pickGiven(run)
		if err != nil {
			return runResult{Error: err.Error()}
		}
		given <- fields["id"]
		select {
		case <-release:
		case <-ctx.Done():
		}
		fields["status"] = "in review"
		out, _ := json.Marshal(fields)
		return runResult{OK: true, Output: string(out)}
	})

	// Two pull requests of T-1: both runs start, each following T-1.
	pr1 := refAddPR(a, prs.ID, "PR-1", "T-1")
	pr2 := refAddPR(a, prs.ID, "PR-2", "T-1")
	rn1 := a.startRun(f.ID)
	a.waitStep(rn1.ID, "Move", stepActive)
	rn2 := a.startRun(f.ID)
	a.waitStep(rn2.ID, "Move", stepActive)
	if first, second := receive(t, given, "Move's first step"), receive(t, given, "Move's second step"); first != "T-1" || second != "T-1" {
		t.Errorf("Move was given %s and %s, want T-1 twice", first, second)
	}

	// T-1's dialog lists both pull requests, each with its run going.
	var groups []struct {
		Name      string `json:"name"`
		Attribute string `json:"attribute"`
		Records   []struct {
			Content json.RawMessage `json:"content"`
			Going   bool            `json:"going"`
		} `json:"records"`
	}
	a.call("GET", fmt.Sprintf("/api/structs/%d/records/%d/references", tickets.ID, t1), nil, http.StatusOK, &groups)
	if len(groups) != 1 || groups[0].Name != "Pull Request" || groups[0].Attribute != "ticket" || len(groups[0].Records) != 2 || !groups[0].Records[0].Going {
		t.Errorf("T-1's references = %+v, want both pull requests going", groups)
	}

	// The first run moves T-1 to review; the second then finds it moved
	// by someone else and fails rather than writing over it.
	release <- struct{}{}
	if d := a.finish(rn1.ID); d.Status != runDone {
		t.Fatalf("first run ended %s: %s", d.Status, describeSteps(d))
	}
	if r := sharedRecords(a, tickets.ID)["T-1"]; r.State != "review" || !strings.Contains(string(r.Content), "in review") {
		t.Errorf("T-1 = %s in %s, want it in review", r.Content, r.State)
	}
	// The pull requests are searched through their ticket: its state and
	// its fields.
	for q, want := range map[string]int{"@ticket.state:review": 2, "@ticket.state:open": 0, `@ticket.status:"in review"`: 2, "-@ticket.state:review": 0} {
		var found struct {
			Records []sharedRecord `json:"records"`
		}
		a.call("GET", fmt.Sprintf("/api/structs/%d/records?q=%s", prs.ID, url.QueryEscape(q)), nil, http.StatusOK, &found)
		if len(found.Records) != want {
			t.Errorf("searching the pull requests for %s found %d, want %d", q, len(found.Records), want)
		}
	}
	close(release)
	d2 := a.finish(rn2.ID)
	if failed := onlyStep(t, d2, "Move"); d2.Status != runFailed || !strings.Contains(failed.Error, "by someone else") {
		t.Errorf("second run ended %s, Move %q; want it failed on T-1 moved", d2.Status, failed.Error)
	}

	// A task board over the tickets counts each one's pull requests by
	// state on its card.
	var board struct {
		ID      int64 `json:"id"`
		Columns []struct {
			Cards struct {
				Records   []sharedRecord `json:"records"`
				Referring map[string][]struct {
					Name   string `json:"name"`
					Total  int    `json:"total"`
					States []struct {
						State string `json:"state"`
						Count int    `json:"count"`
					} `json:"states"`
				} `json:"referring"`
			} `json:"cards"`
		} `json:"columns"`
	}
	a.call("POST", "/api/taskboards", map[string]any{"name": "Tickets"}, http.StatusCreated, &board)
	a.call("PUT", fmt.Sprintf("/api/taskboards/%d", board.ID), map[string]any{"name": "Tickets", "columns": []any{
		map[string]any{"name": "All", "struct": tickets.ID, "query": ""},
	}}, http.StatusOK, nil)
	refMerge(a, prs.ID, pr2, "PR-2", "T-1")
	a.call("GET", fmt.Sprintf("/api/taskboards/%d", board.ID), nil, http.StatusOK, &board)
	counts := board.Columns[0].Cards.Referring[fmt.Sprint(t1)]
	if len(counts) != 1 || counts[0].Name != "Pull Request" || counts[0].Total != 2 || len(counts[0].States) != 2 {
		t.Errorf("T-1's card counts %+v, want 2 pull requests, one merged and one open", counts)
	}
	if len(board.Columns[0].Cards.Referring) != 1 {
		t.Errorf("cards counting references: %v, want T-1's alone", board.Columns[0].Cards.Referring)
	}

	// A reference may hold a list, each of which must name a record; the
	// records it names each list it, and a search reaches through each.
	a.refused("POST", fmt.Sprintf("/api/structs/%d/records", prs.ID),
		map[string]any{"content": map[string]any{"id": "PR-4", "ticket": []string{"T-1", "T-9"}}, "state": "merged"}, http.StatusBadRequest, `ticket names "T-9"`)
	var pr4 sharedRecord
	a.call("POST", fmt.Sprintf("/api/structs/%d/records", prs.ID),
		map[string]any{"content": map[string]any{"id": "PR-4", "ticket": []string{"T-1", "T-2"}}, "state": "merged"}, http.StatusCreated, &pr4)
	t2 := sharedRecords(a, tickets.ID)["T-2"].ID
	a.call("GET", fmt.Sprintf("/api/structs/%d/records/%d/references", tickets.ID, t2), nil, http.StatusOK, &groups)
	if len(groups) != 1 || len(groups[0].Records) != 1 || !strings.Contains(string(groups[0].Records[0].Content), "PR-4") {
		t.Errorf("T-2's references = %+v, want PR-4", groups)
	}
	var found struct {
		Records []sharedRecord `json:"records"`
	}
	a.call("GET", fmt.Sprintf("/api/structs/%d/records?q=%s", prs.ID, url.QueryEscape("@ticket.state:open")), nil, http.StatusOK, &found)
	if len(found.Records) != 1 {
		t.Errorf("pull requests with an open ticket: %d, want PR-4 alone, through T-2", len(found.Records))
	}
	a.call("GET", fmt.Sprintf("/api/taskboards/%d", board.ID), nil, http.StatusOK, &board)
	if counts := board.Columns[0].Cards.Referring[fmt.Sprint(t1)]; len(counts) != 1 || counts[0].Total != 3 {
		t.Errorf("T-1's card counts %+v, want 3 pull requests with PR-4", counts)
	}

	// The Tickets' Records page has a column of the pull requests naming
	// each, the latest written first, each by its id and with its state; a
	// list names each ticket it holds.
	cols := refColumns(a, tickets.ID, "")
	if len(cols) != 1 || cols[0].Name != "Pull Request" || cols[0].Attribute != "ticket" || cols[0].KeyField != "id" {
		t.Fatalf("the Tickets' Records page's columns of what refers to them: %+v, want the Pull Requests' ticket", cols)
	}
	if keys, total := cols[0].of(t1); !slices.Equal(keys, []string{"PR-4 merged", "PR-2 merged", "PR-1 open"}) || total != 3 {
		t.Errorf("T-1's pull requests: %v of %d, want PR-4, PR-2 and PR-1", keys, total)
	}
	if keys, total := cols[0].of(t2); !slices.Equal(keys, []string{"PR-4 merged"}) || total != 1 {
		t.Errorf("T-2's pull requests: %v of %d, want PR-4", keys, total)
	}
	// The column stays as the search lists no record.
	if cols := refColumns(a, tickets.ID, "id:0"); len(cols) != 1 || len(cols[0].Records) != 0 {
		t.Errorf("columns of what refers to no ticket listed: %+v, want the Pull Requests' empty", cols)
	}
	// A pull request deleted names none.
	a.call("POST", fmt.Sprintf("/api/structs/%d/records/delete", prs.ID), map[string]any{"ids": []int64{pr4.ID}}, http.StatusOK, nil)
	cols = refColumns(a, tickets.ID, "")
	if keys, total := cols[0].of(t1); !slices.Equal(keys, []string{"PR-2 merged", "PR-1 open"}) || total != 2 {
		t.Errorf("T-1's pull requests once PR-4 is deleted: %v of %d, want PR-2 and PR-1", keys, total)
	}
	if _, ok := cols[0].Records[fmt.Sprint(t2)]; ok {
		t.Errorf("T-2 is still named once PR-4 is deleted: %+v", cols[0].Records)
	}

	// A pull request naming no ticket starts no run.
	refMerge(a, prs.ID, pr1, "PR-1", "T-1")
	refMerge(a, prs.ID, pr2, "PR-2", "T-1")
	refAddPR(a, prs.ID, "PR-3", "")
	a.refused("POST", fmt.Sprintf("/api/runs?flow=%d", f.ID), nil, http.StatusConflict, `names no "Ticket" in ticket`)

	var opl struct {
		Text string `json:"text"`
	}
	a.call("GET", fmt.Sprintf("/api/flows/%d/opl", f.ID), nil, http.StatusOK, &opl)
	if !strings.Contains(opl.Text, `"Ticket" is the record that "Pull Request"'s ticket names.`) {
		t.Errorf("OPL doesn't say which ticket each run follows:\n%s", opl.Text)
	}
	var setup struct {
		Text string `json:"text"`
	}
	a.call("GET", fmt.Sprintf("/api/flows/%d/setup", f.ID), nil, http.StatusOK, &setup)
	if !strings.Contains(setup.Text, "follows:") {
		t.Errorf("the setup file leaves the follow out:\n%s", setup.Text)
	}
	a.call("GET", fmt.Sprintf("/api/flows/%d/setup", prs.ID), nil, http.StatusOK, &setup)
	if !strings.Contains(setup.Text, "ref: Ticket") {
		t.Errorf("the struct's setup file leaves the reference out:\n%s", setup.Text)
	}
	if ps := prbGet(a, f.ID).Problems; prbHas(ps, "error", "follow", ticket.ID, "") {
		t.Errorf("problems %s, want none about following", prbDescribe(ps))
	}
}

// A setup file names the struct an attribute refers to and the reference
// an object follows, and importing it makes a board with no problems with
// them, which exports as it was written.
func TestRecordReferencesSetup(t *testing.T) {
	parallel(t)
	a := newApp(t)
	file := `spoletta: 1
structs:
  - name: REF Ticket
    shared: true
    states: [open, review]
    attributes:
      - {name: key, unique: true}
  - name: REF Pull Request
    shared: true
    states: [open, merged]
    attributes:
      - {name: url, unique: true}
      - {name: ticket, ref: REF Ticket}
flows:
  - name: REF Merge
    start: {next: Move}
    processes:
      - name: Move
        kind: script
        script: move
        takes: [{object: REF Pull Request, role: instrument}, REF Ticket]
        yields: [{object: REF Ticket, state: review}]
    objects:
      - copyOf: {flow: REF Ticket}
        follows: {object: REF Pull Request, attribute: ticket}
      - copyOf: {flow: REF Pull Request}
        pick: {state: open}
`
	res := setupImportOK(a, file)
	var merge int64
	for _, f := range res.Flows {
		if f.Name == "REF Merge" {
			merge = f.ID
		}
	}
	if merge == 0 {
		t.Fatalf("imported %+v, want REF Merge among them", res.Flows)
	}
	if ps := prbGet(a, merge).Problems; len(ps) > 0 && slices.ContainsFunc(ps, func(p prbProblem) bool { return p.Level == "error" }) {
		t.Errorf("problems %s, want no errors", prbDescribe(ps))
	}
	var setup struct {
		Text string `json:"text"`
	}
	a.call("GET", fmt.Sprintf("/api/flows/%d/setup", merge), nil, http.StatusOK, &setup)
	if !strings.Contains(setup.Text, "follows:") || !strings.Contains(setup.Text, "object: REF Pull Request") {
		t.Errorf("the flow's setup leaves the follow out:\n%s", setup.Text)
	}

	// Following a reference of a pull request picking nothing imports, but
	// Move then waits for a Ticket runs don't hold, though it comes with
	// the pull request Move takes, which the board warns of; following a
	// list of them is refused.
	unpicked := strings.Replace(file, "        pick: {state: open}\n", "", 1)
	setupImportOK(a, unpicked)
	if ps := prbGet(a, merge).Problems; !slices.ContainsFunc(ps, func(p prbProblem) bool {
		return p.Level == "warning" && p.Rule == "follow-wait" && strings.Contains(p.Message, `goes with "REF Pull Request", which "Move" takes, so it needn't take "REF Ticket"`)
	}) || len(prbErrors(ps)) > 0 {
		t.Errorf("problems %s, want a warning that Move waits for a Ticket runs don't hold, and no errors", prbDescribe(ps))
	}
	list := strings.Replace(file, "        pick: {state: open}\n", "        many: true\n", 1)
	if status, body := setupImport(a, list); status == http.StatusOK || !strings.Contains(string(body), "holding one record") {
		t.Errorf("importing a follow of a list = %d %s, want it refused", status, body)
	}
}

// A plain object a run is given as it starts, such as the key of the
// ticket a person enters, may refer to a struct's records, and a copy of the
// struct may follow it: the run then takes the ticket the key names and the
// process changing it writes that ticket. A key naming no ticket is refused
// before the run starts, a run given nothing has nothing to follow, and a
// step generating such an object naming no ticket fails.
func TestFollowGivenReference(t *testing.T) {
	parallel(t)
	a := newApp(t)
	tickets, f, ticket := pickTickets(a, "Triage an entered ticket")
	ticketRoot := modObjects(a, tickets.ID)[0]
	pickAdd(a, tickets.ID, "T-1", "open")

	entered := a.newObject(f.ID, "Entered")
	a.call("POST", fmt.Sprintf("/api/objects/%d/attributes", entered.ID), map[string]any{"name": "key", "ref": ticketRoot.ID}, http.StatusCreated, nil)
	a.call("POST", fmt.Sprintf("/api/objects/%d/attributes", entered.ID), map[string]any{"name": "note"}, http.StatusCreated, nil)
	a.call("PUT", fmt.Sprintf("/api/objects/%d/follows", ticket.ID), map[string]any{"follows": map[string]any{"object": entered.ID, "attribute": "key"}}, http.StatusNoContent, nil)

	triage := a.newProcess(f.ID, map[string]any{"name": "Triage", "kind": kindScript, "script": "triage"})
	a.input(triage.ID, entered.ID)
	a.input(triage.ID, ticket.ID)
	a.link(map[string]any{"process": triage.ID, "object": ticket.ID, "direction": directionOutput, "state": pickState(t, ticket, "review")})
	a.startAt(f.ID, triage.ID)
	a.worker.onScript("Triage", func(ctx context.Context, run scriptRun) runResult {
		fields, err := pickGiven(run)
		if err != nil {
			return runResult{Error: err.Error()}
		}
		fields["status"] = "triaged"
		out, _ := json.Marshal(fields)
		return runResult{OK: true, Output: string(out)}
	})

	start := func(key string) (int, string, run) {
		t.Helper()
		status, reply := a.do("POST", fmt.Sprintf("/api/runs?flow=%d", f.ID), map[string]any{"inputs": map[string]any{"Entered": map[string]string{"key": key, "note": "x"}}})
		var rn run
		if status == http.StatusCreated {
			json.Unmarshal(reply, &rn)
		}
		return status, strings.TrimSpace(string(reply)), rn
	}
	if status, msg, _ := start("T-9"); status != http.StatusUnprocessableEntity || !strings.Contains(msg, `no "Ticket" record holds it`) {
		t.Errorf("a run given a key naming no ticket = %d %q, want it refused", status, msg)
	}
	a.refused("POST", fmt.Sprintf("/api/runs?flow=%d", f.ID), nil, http.StatusConflict, "neither picked a record for nor was given")

	status, msg, rn := start("T-1")
	if status != http.StatusCreated {
		t.Fatalf("a run given T-1 = %d %s", status, msg)
	}
	if d := a.finish(rn.ID); d.Status != runDone {
		t.Fatalf("the run ended %s: %s", d.Status, describeSteps(d))
	}
	if r := sharedRecords(a, tickets.ID)["T-1"]; r.State != "review" || !strings.Contains(string(r.Content), "triaged") {
		t.Errorf("T-1 = %s in %s, want it triaged in review", r.Content, r.State)
	}

	// A step generating such an object naming no ticket fails.
	g := a.newFlow("Name a ticket")
	named := a.newObject(g.ID, "Named")
	a.call("POST", fmt.Sprintf("/api/objects/%d/attributes", named.ID), map[string]any{"name": "key", "ref": ticketRoot.ID}, http.StatusCreated, nil)
	name := a.newProcess(g.ID, map[string]any{"name": "Name", "kind": kindScript, "script": "name"})
	a.output(name.ID, named.ID)
	a.startAt(g.ID, name.ID)
	a.worker.onScript("Name", func(ctx context.Context, run scriptRun) runResult {
		return runResult{OK: true, Output: `{"key": "T-404"}`}
	})
	d := a.finish(a.startRun(g.ID).ID)
	if failed := onlyStep(t, d, "Name"); d.Status != runFailed || !strings.Contains(failed.Error, `no "Ticket" record holds it`) {
		t.Errorf("a step naming no ticket ended the run %s, Name %q; want it failed", d.Status, failed.Error)
	}
}

// The Records page shows what refers to its records only from the structs
// whoever looks sees: Bob's Pull Requests, naming a ticket everyone sees,
// show on the Tickets' page to Bob alone, each pull request called by its
// first unique value, even a number.
func TestReferringColumnsSeen(t *testing.T) {
	parallel(t)
	a, p := usersApp(t)
	usersSignIn(a, p, usersAda)
	bob, carl := usersNewPerson("Bob"), usersNewPerson("Carl")
	bobRow := usersAdd(a, bob.email)
	usersAdd(a, carl.email)

	var tickets structFlow
	a.call("POST", "/api/flows", map[string]any{"name": fmt.Sprint("Ticket", bobRow.ID), "struct": true}, http.StatusCreated, &tickets)
	a.call("PUT", fmt.Sprintf("/api/flows/%d/owner", tickets.ID), map[string]any{"kind": "global"}, http.StatusOK, nil)
	ticketRoot := modObjects(a, tickets.ID)[0]
	a.call("POST", fmt.Sprintf("/api/objects/%d/attributes", ticketRoot.ID), map[string]any{"name": "id", "unique": true}, http.StatusCreated, nil)
	a.call("PATCH", fmt.Sprintf("/api/objects/%d", ticketRoot.ID), map[string]any{"shared": true}, http.StatusOK, nil)
	var t1 sharedRecord
	a.call("POST", fmt.Sprintf("/api/structs/%d/records", tickets.ID), map[string]any{"content": map[string]string{"id": "T-1"}}, http.StatusCreated, &t1)

	usersSignIn(a, p, bob)
	var prs structFlow
	a.call("POST", "/api/flows", map[string]any{"name": fmt.Sprint("Pull Request", bobRow.ID), "struct": true,
		"owner": map[string]any{"kind": "user", "id": bobRow.ID}}, http.StatusCreated, &prs)
	prRoot := modObjects(a, prs.ID)[0]
	a.call("POST", fmt.Sprintf("/api/objects/%d/attributes", prRoot.ID), map[string]any{"name": "number", "unique": true}, http.StatusCreated, nil)
	a.call("POST", fmt.Sprintf("/api/objects/%d/attributes", prRoot.ID), map[string]any{"name": "ticket", "ref": ticketRoot.ID}, http.StatusCreated, nil)
	a.call("PATCH", fmt.Sprintf("/api/objects/%d", prRoot.ID), map[string]any{"shared": true}, http.StatusOK, nil)
	var pr sharedRecord
	a.call("POST", fmt.Sprintf("/api/structs/%d/records", prs.ID), map[string]any{"content": map[string]any{"number": 42, "ticket": "T-1"}}, http.StatusCreated, &pr)

	cols := refColumns(a, tickets.ID, "")
	if len(cols) != 1 || cols[0].Name != fmt.Sprint("Pull Request", bobRow.ID) {
		t.Fatalf("Bob's columns of what refers to the tickets: %+v, want his Pull Requests'", cols)
	}
	if cell := cols[0].Records[fmt.Sprint(t1.ID)]; cell.Total != 1 || cell.Records[0].ID != pr.ID || cell.Records[0].Key != "42" {
		t.Errorf("T-1's pull requests: %+v, want record %d, called 42", cell, pr.ID)
	}

	usersSignIn(a, p, carl)
	if cols := refColumns(a, tickets.ID, ""); len(cols) != 0 {
		t.Errorf("Carl's columns of what refers to the tickets: %+v, want none, as he doesn't see Bob's Pull Requests", cols)
	}
}

// Related objects go together: a step taking a pull request also gets the
// ticket it names, and one taking a ticket the pull requests naming it,
// though neither process is linked to the other object. With the pull
// request queried, the Ticket following it picks nothing, so each step
// gets what the records it took name, read from the store, a list for a
// query's; with it picked, both are the records the run holds. A run
// started on a pull request names its branch after the ticket it names.
func TestRelatedObjectsGoTogether(t *testing.T) {
	parallel(t)
	a := newApp(t)
	tickets, f, ticket := pickTickets(a, "Review related records")
	prs, pr := refPullRequests(a, tickets, f.ID)
	pickAdd(a, tickets.ID, "T-1", "open")
	pickAdd(a, tickets.ID, "T-2", "created")
	refAddPR(a, prs.ID, "PR-1", "T-1")
	pr2 := refAddPR(a, prs.ID, "PR-2", "T-2")
	refAddPR(a, prs.ID, "PR-3", "T-1")
	follow := func(object, of int64) {
		t.Helper()
		a.call("PUT", fmt.Sprintf("/api/objects/%d/follows", object), map[string]any{"follows": map[string]any{"object": of, "attribute": "ticket"}}, http.StatusNoContent, nil)
	}
	follow(ticket.ID, pr.ID)

	// What each script was given, by name, as it ran.
	given := map[string]chan scriptRun{}
	inputs := func(run scriptRun) map[string]string {
		got := map[string]string{}
		for _, in := range run.Inputs {
			got[in.Name] = in.Content
		}
		return got
	}
	script := func(flow int64, name string) process {
		t.Helper()
		p := a.newProcess(flow, map[string]any{"name": name, "kind": kindScript, "script": strings.ToLower(name)})
		given[name] = make(chan scriptRun, 4)
		a.worker.onScript(name, func(_ context.Context, run scriptRun) runResult {
			given[name] <- run
			out, _ := json.Marshal(data("done"))
			return runResult{OK: true, Output: string(out)}
		})
		return p
	}

	// Review queries the two oldest open pull requests, and Triage, after
	// it, the open ticket; neither is linked to the other object.
	review := script(f.ID, "Review")
	a.link(map[string]any{"process": review.ID, "object": pr.ID, "direction": directionInput, "query": linkQuery{State: "open", Limit: 2, Oldest: true}})
	notes := a.newObject(f.ID, "Notes")
	a.output(review.ID, notes.ID)
	triage := script(f.ID, "Triage")
	a.input(triage.ID, notes.ID)
	a.link(map[string]any{"process": triage.ID, "object": ticket.ID, "direction": directionInput, "query": linkQuery{State: "open", Limit: 1}})
	summary := a.newObject(f.ID, "Summary")
	a.output(triage.ID, summary.ID)
	a.call("PATCH", fmt.Sprintf("/api/objects/%d", summary.ID), map[string]any{"end": true}, http.StatusOK, nil)
	a.startAt(f.ID, review.ID)
	if ps := prbGet(a, f.ID).Problems; len(prbErrors(ps)) > 0 || slices.ContainsFunc(ps, func(p prbProblem) bool { return p.Rule == "follow-wait" }) {
		t.Errorf("problems %s, want no errors nor waiting for the Ticket", prbDescribe(ps))
	}
	if d := a.finish(a.startRun(f.ID).ID); d.Status != runDone {
		t.Fatalf("the run ended %s: %s", d.Status, describeSteps(d))
	}
	got := inputs(receive(t, given["Review"], "Review's step"))
	if !strings.Contains(got["Ticket"], `"T-1"`) || !strings.Contains(got["Ticket"], `"T-2"`) || !strings.HasPrefix(got["Ticket"], "[") {
		t.Errorf("Review, taking PR-1 and PR-2, was given the Ticket %q, want a list of T-1 and T-2", got["Ticket"])
	}
	got = inputs(receive(t, given["Triage"], "Triage's step"))
	if pulls := got["Pull Request"]; !strings.Contains(pulls, `"PR-1"`) || !strings.Contains(pulls, `"PR-3"`) || strings.Contains(pulls, `"PR-2"`) {
		t.Errorf("Triage, taking T-1, was given the Pull Request %q, want PR-1 and PR-3 naming it", pulls)
	}

	// Picked, the pull request is the one record the run works on, and
	// the Ticket the one it names, which go with each other.
	picking := a.newFlow("Move related records")
	picked := recordCopy(a, prs, picking.ID, nil)
	followed := recordCopy(a, tickets, picking.ID, nil)
	a.call("PUT", fmt.Sprintf("/api/objects/%d/pick", picked.ID), map[string]any{"pick": map[string]any{"state": "open", "oldest": true}}, http.StatusNoContent, nil)
	follow(followed.ID, picked.ID)
	move := script(picking.ID, "Move")
	a.link(map[string]any{"process": move.ID, "object": picked.ID, "direction": directionInput, "role": "instrument"})
	done := a.newObject(picking.ID, "Done")
	a.output(move.ID, done.ID)
	check := script(picking.ID, "Check")
	a.input(check.ID, done.ID)
	a.input(check.ID, followed.ID)
	checked := a.newObject(picking.ID, "Checked")
	a.output(check.ID, checked.ID)
	a.call("PATCH", fmt.Sprintf("/api/objects/%d", checked.ID), map[string]any{"end": true}, http.StatusOK, nil)
	a.startAt(picking.ID, move.ID)
	if d := a.finish(a.startRun(picking.ID).ID); d.Status != runDone {
		t.Fatalf("the picking run ended %s: %s", d.Status, describeSteps(d))
	}
	one := func(content, key string) bool {
		var fields map[string]string
		return json.Unmarshal([]byte(content), &fields) == nil && fields["id"] == key
	}
	if got := inputs(receive(t, given["Move"], "Move's step")); !one(got["Pull Request"], "PR-1") || !one(got["Ticket"], "T-1") {
		t.Errorf("Move, taking the picked PR-1, was given %v, want its ticket T-1 as one record", got)
	}
	if got := inputs(receive(t, given["Check"], "Check's step")); !one(got["Ticket"], "T-1") || !one(got["Pull Request"], "PR-1") {
		t.Errorf("Check, taking the followed T-1, was given %v, want PR-1 as one record", got)
	}

	// A run started on a pull request, as a task board starts one, names
	// its branch after the ticket that pull request names, which its step
	// gets too.
	fixing := a.newFlow("Fix related records")
	branchRule(a, fixing.ID, "fix/{@Ticket.id}", http.StatusOK)
	queried := recordCopy(a, prs, fixing.ID, nil)
	ofQueried := recordCopy(a, tickets, fixing.ID, nil)
	follow(ofQueried.ID, queried.ID)
	fix := script(fixing.ID, "Fix")
	a.link(map[string]any{"process": fix.ID, "object": queried.ID, "direction": directionInput, "query": linkQuery{State: "open", Limit: 1}})
	diff := a.newObject(fixing.ID, "Diff")
	a.output(fix.ID, diff.ID)
	a.call("PATCH", fmt.Sprintf("/api/objects/%d", diff.ID), map[string]any{"end": true}, http.StatusOK, nil)
	a.startAt(fixing.ID, fix.ID)
	if ps := prbGet(a, fixing.ID).Problems; slices.ContainsFunc(ps, func(p prbProblem) bool { return p.Rule == "branch" }) {
		t.Errorf("problems %s, want no warning about the branch, which runs on a pull request name", prbDescribe(ps))
	}
	var rs []run
	a.call("POST", fmt.Sprintf("/api/structs/%d/records/runs", prs.ID), map[string]any{"flow": fixing.ID, "records": []int64{pr2}}, http.StatusCreated, &rs)
	if d := a.finish(rs[0].ID); d.Status != runDone {
		t.Fatalf("the run on PR-2 ended %s: %s", d.Status, describeSteps(d))
	}
	run := receive(t, given["Fix"], "Fix's step")
	if ws := run.Workspace; ws == nil || ws.Named != "fix/T-2" {
		t.Errorf("the run on PR-2 worked in %+v, want fix/T-2, after its ticket", ws)
	}
	if got := inputs(run); !one(got["Ticket"], "T-2") && !strings.Contains(got["Ticket"], `"T-2"`) {
		t.Errorf("Fix, on PR-2, was given the Ticket %q, want T-2", got["Ticket"])
	}
}

// An agent handing in a review whose pull_request refers to a Pull Request
// record, with no definition to say what it holds, is told in its prompt
// and its tool which struct it names a record of, by which unique
// attribute, and the value the pull request it was given holds there, under
// the name its copy has of its own; so it hands in that url, and the
// review is kept.
func TestAgentToldWhatReferenceHolds(t *testing.T) {
	parallel(t)
	a := newApp(t)
	f, url := reviewOfPullRequest(a)

	got := make(chan agentRun, 1)
	a.worker.onAgent("Review", func(_ context.Context, run agentRun) runResult {
		got <- run
		var named string
		const given = `"Under Review" you were given holds "`
		if i := strings.Index(run.Prompt, given); i >= 0 {
			named, _, _ = strings.Cut(run.Prompt[i+len(given):], `"`)
		}
		return submitted(map[string]string{"pull_request": named, "comment": "Looks fine"})
	})
	d := a.finish(a.startRun(f).ID)
	if d.Status != runDone {
		t.Fatalf("the run ended %s: %s", d.Status, describeSteps(d))
	}
	run := receive(t, got, "Review's step")
	words := `names a "Pull Request" record by its "url": that value alone, exactly as the record holds it, or a JSON array of them for several; empty for none. The "Under Review" you were given holds "` + url + `" as its "url".`
	if !strings.Contains(run.Prompt, `- "pull_request": `+words+"\n") {
		t.Errorf("the prompt doesn't say what pull_request holds:\n%s", run.Prompt)
	}
	if !strings.Contains(run.Prompt, `- "comment": What to change`+"\n") {
		t.Errorf("the prompt changed what comment holds:\n%s", run.Prompt)
	}
	attrs := run.Output.Objects[0].Attributes
	if i := slices.IndexFunc(attrs, func(s specAttribute) bool { return s.Name == "pull_request" }); i < 0 || attrs[i].Description != "N"+words[1:] {
		t.Errorf("the tool's attributes %+v don't say what pull_request holds", attrs)
	}
}

// An agent handing in pull_request as a string spelling out a JSON array of
// the url, as a model did, hands in the array: the review is kept, naming
// the pull request, rather than its step failing because no record holds
// the string.
func TestAgentReferenceWrittenAsString(t *testing.T) {
	parallel(t)
	a := newApp(t)
	f, url := reviewOfPullRequest(a)
	a.worker.onAgent("Review", func(context.Context, agentRun) runResult {
		list, _ := json.Marshal([]string{url})
		return submitted(map[string]string{"pull_request": string(list), "comment": "Looks fine"})
	})
	d := a.finish(a.startRun(f).ID)
	if d.Status != runDone {
		t.Fatalf("the run ended %s: %s", d.Status, describeSteps(d))
	}
	i := slices.IndexFunc(d.Steps, func(s step) bool { return s.ProcessName == "Review" })
	if i < 0 {
		t.Fatalf("no step of Review: %s", describeSteps(d))
	}
	var review struct {
		PullRequest []string `json:"pull_request"`
	}
	if err := json.Unmarshal([]byte(d.Steps[i].Output), &review); err != nil || !slices.Equal(review.PullRequest, []string{url}) {
		t.Errorf("the review holds %s, not pull_request [%q] (%v)", d.Steps[i].Output, url, err)
	}
}

// An agent handing in a review whose pull_request names no record, as a
// model did with the review's other keys written into it as JSON and
// "[2]\n" for its comment, is told so in its session, with what
// pull_request holds and the url of the pull request it was given, and
// asked again: handing in the url then, the review is kept, where the step
// used to fail once the agent was done, losing its work.
func TestAgentAskedAgainForReferenceNamingNoRecord(t *testing.T) {
	parallel(t)
	a := newApp(t)
	f, url := reviewOfPullRequest(a)
	// Working on a repository, its step has a session to carry on.
	a.call("PATCH", fmt.Sprintf("/api/flows/%d", f), map[string]any{"settings": map[string]any{
		"repositories": []map[string]any{{"url": "https://github.com/acme/app"}},
	}}, http.StatusOK, nil)
	scrambled, _ := json.Marshal(map[string]string{"comment": "Looks fine", "pull_request": url})
	runs := make(chan agentRun, 2)
	a.worker.onAgent("Review", func(_ context.Context, run agentRun) runResult {
		runs <- run
		if !strings.Contains(run.Prompt, "wasn't kept") && !strings.Contains(run.Prompt, "<rejected_reply>") {
			return submitted(map[string]string{"comment": "[2]\n", "pull_request": string(scrambled)})
		}
		return submitted(map[string]string{"pull_request": url, "comment": "Looks fine"})
	})
	d := a.finish(a.startRun(f).ID)
	if d.Status != runDone {
		t.Fatalf("the run ended %s: %s", d.Status, describeSteps(d))
	}
	first, again := receive(t, runs, "Review's step"), receive(t, runs, "Review asked again")
	for _, want := range []string{
		`in "Review Comment", "pull_request" names "{\"comment\":\"Looks fine\"`,
		`but no "Pull Request" record holds it. "pull_request" names a "Pull Request" record by its "url": that value alone, exactly as the record holds it`,
		`The "Under Review" you were given holds "` + url + `" as its "url"`,
	} {
		if !strings.Contains(again.Prompt, want) {
			t.Errorf("asked again without %q:\n%s", want, again.Prompt)
		}
	}
	if first.SessionID == "" || !again.Resume || again.SessionID != first.SessionID || !strings.HasPrefix(again.Prompt, "What you handed in wasn't kept: ") {
		t.Errorf("asked again in session %q (resuming %v), want %q carried on, told what wasn't kept: %q", again.SessionID, again.Resume, first.SessionID, again.Prompt)
	}
	var review struct {
		PullRequest string `json:"pull_request"`
	}
	if err := json.Unmarshal([]byte(onlyStep(t, d, "Review").Output), &review); err != nil || review.PullRequest != url {
		t.Errorf("the review holds %s, not pull_request %q (%v)", onlyStep(t, d, "Review").Output, url, err)
	}
	select {
	case run := <-runs:
		t.Errorf("Review was asked a third time: %q", run.Prompt)
	default:
	}
}

// An agent handing in a reference naming no record again once asked again
// fails its step, as before, saying so; it isn't asked a third time.
func TestAgentReferenceNamingNoRecordTwice(t *testing.T) {
	parallel(t)
	a := newApp(t)
	f, _ := reviewOfPullRequest(a)
	runs := make(chan agentRun, 3)
	a.worker.onAgent("Review", func(_ context.Context, run agentRun) runResult {
		runs <- run
		return submitted(map[string]string{"pull_request": "acme/app#7", "comment": "Looks fine"})
	})
	d := a.finish(a.startRun(f).ID)
	if failed := onlyStep(t, d, "Review"); d.Status != runFailed || !strings.Contains(failed.Error, `pull_request names "acme/app#7", but no "Pull Request" record holds it`) {
		t.Errorf("the run ended %s, Review %q; want it failed naming acme/app#7", d.Status, failed.Error)
	}
	receive(t, runs, "Review's step")
	// With no repository, no session: the prompt goes again, with the reply.
	if again := receive(t, runs, "Review asked again"); again.Resume || !strings.Contains(again.Prompt, "<rejected_reply>") ||
		!strings.Contains(again.Prompt, `in "Review Comment", "pull_request" names "acme/app#7", but no "Pull Request" record holds it`) {
		t.Errorf("asked again %q, want the prompt again with the reply and what wasn't kept", again.Prompt)
	}
	if len(runs) != 0 {
		t.Errorf("Review was asked %d times, want 2", 2+len(runs))
	}
}

// An agent handing in a review a shared struct keeps, whose pull_request
// names no record, is asked again too, as the records it writes would be
// refused, and the review it then hands in is stored.
func TestAgentAskedAgainForStoredReference(t *testing.T) {
	parallel(t)
	a := newApp(t)
	prs, prRoot, url := pullRequestRecords(a)
	var reviews structFlow
	a.call("POST", "/api/flows", map[string]any{"name": "Review Comment", "struct": true}, http.StatusCreated, &reviews)
	root := modObjects(a, reviews.ID)[0]
	a.call("POST", fmt.Sprintf("/api/objects/%d/attributes", root.ID), map[string]any{"name": "id", "unique": true}, http.StatusCreated, nil)
	a.call("POST", fmt.Sprintf("/api/objects/%d/attributes", root.ID), map[string]any{"name": "pull_request", "ref": prRoot.ID}, http.StatusCreated, nil)
	a.call("POST", fmt.Sprintf("/api/objects/%d/attributes", root.ID), map[string]any{"name": "comment"}, http.StatusCreated, nil)
	a.call("PATCH", fmt.Sprintf("/api/objects/%d", root.ID), map[string]any{"shared": true}, http.StatusOK, nil)
	f := a.newFlow("Keep reviews")
	reviewing(a, f.ID, prs, recordCopy(a, reviews, f.ID, nil).ID)

	runs := make(chan agentRun, 2)
	a.worker.onAgent("Review", func(_ context.Context, run agentRun) runResult {
		runs <- run
		pr := "https://github.com/acme/app/pull/8"
		if strings.Contains(run.Prompt, "wasn't kept") || strings.Contains(run.Prompt, "<rejected_reply>") {
			pr = url
		}
		return submitted(map[string]string{"id": "R-1", "pull_request": pr, "comment": "Looks fine"})
	})
	d := a.finish(a.startRun(f.ID).ID)
	if d.Status != runDone {
		t.Fatalf("the run ended %s: %s", d.Status, describeSteps(d))
	}
	receive(t, runs, "Review's step")
	if again := receive(t, runs, "Review asked again"); !strings.Contains(again.Prompt, `"pull_request" names "https://github.com/acme/app/pull/8", but no "Pull Request" record holds it`) {
		t.Errorf("asked again %q, want it told pull/8 names no record", again.Prompt)
	}
	if r, ok := sharedRecords(a, reviews.ID)["R-1"]; !ok || !strings.Contains(string(r.Content), url) {
		t.Errorf("R-1 = %s (stored %v), want it naming %s", r.Content, ok, url)
	}
}

// A flow whose agent Review takes the Pull Request record its run picks,
// under a name of its own, Under Review, and hands in a Review Comment whose
// pull_request refers to Pull Request records, with no definition to say
// what it holds; and the url of the one record there is.
func reviewOfPullRequest(a *app) (int64, string) {
	prs, prRoot, url := pullRequestRecords(a)
	f := a.newFlow("Review pull requests")
	review := a.newObject(f.ID, "Review Comment")
	a.call("POST", fmt.Sprintf("/api/objects/%d/attributes", review.ID), map[string]any{"name": "pull_request", "ref": prRoot.ID}, http.StatusCreated, nil)
	a.call("POST", fmt.Sprintf("/api/objects/%d/attributes", review.ID), map[string]any{"name": "comment", "definition": "What to change"}, http.StatusCreated, nil)
	reviewing(a, f.ID, prs, review.ID)
	return f.ID, url
}

// The shared struct Pull Request, its object, whose url is unique, and the
// url of the one record there is, in ci_passed.
func pullRequestRecords(a *app) (structFlow, modObject, string) {
	var prs structFlow
	a.call("POST", "/api/flows", map[string]any{"name": "Pull Request", "struct": true}, http.StatusCreated, &prs)
	prRoot := modObjects(a, prs.ID)[0]
	a.call("POST", fmt.Sprintf("/api/objects/%d/attributes", prRoot.ID), map[string]any{"name": "url", "unique": true}, http.StatusCreated, nil)
	a.call("POST", fmt.Sprintf("/api/objects/%d/attributes", prRoot.ID), map[string]any{"name": "title"}, http.StatusCreated, nil)
	a.newState(prRoot.ID, "ci_passed")
	a.call("PATCH", fmt.Sprintf("/api/objects/%d", prRoot.ID), map[string]any{"shared": true}, http.StatusOK, nil)
	url := "https://github.com/acme/app/pull/7"
	a.call("POST", fmt.Sprintf("/api/structs/%d/records", prs.ID),
		map[string]any{"content": map[string]string{"url": url, "title": "Scale on queue depth"}, "state": "ci_passed"}, http.StatusCreated, nil)
	return prs, prRoot, url
}

// Has the agent Review of flow f take the Pull Request record its run
// picks, under a name of its own, Under Review, and hand in review, which
// ends the run.
func reviewing(a *app, f int64, prs structFlow, review int64) {
	pr := recordCopy(a, prs, f, nil)
	a.call("PATCH", fmt.Sprintf("/api/objects/%d", pr.ID), map[string]any{"name": "Under Review"}, http.StatusOK, nil)
	a.call("PUT", fmt.Sprintf("/api/objects/%d/pick", pr.ID), map[string]any{"pick": map[string]any{"state": "ci_passed", "oldest": true}}, http.StatusNoContent, nil)
	a.call("PATCH", fmt.Sprintf("/api/objects/%d", review), map[string]any{"end": true}, http.StatusOK, nil)
	p := a.agent(f, "Review", "Review the pull request.")
	a.link(map[string]any{"process": p.ID, "object": pr.ID, "direction": directionInput, "role": "instrument"})
	a.output(p.ID, review)
	a.startAt(f, p.ID)
}
