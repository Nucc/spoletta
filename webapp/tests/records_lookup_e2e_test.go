package tests

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
)

// Calls a tool of the records an agent looks up, as the step's agent,
// through the proxy.
func lookupCall(ctx context.Context, run agentRun, tool, args string) string {
	return connectorsMCP(ctx, run, "flow_records",
		fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, tool, args))
}

// The structs a flow may look records up of, by id, as its board
// offers them.
func lookupOffered(a *app, flow int64) []int64 {
	a.t.Helper()
	var structs []struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
	}
	a.call("GET", fmt.Sprintf("/api/flows/%d/lookup-structs", flow), nil, http.StatusOK, &structs)
	var ids []int64
	for _, s := range structs {
		ids = append(ids, s.ID)
	}
	return ids
}

// An agent process picks shared structs whose records it looks up as it
// works: its step gets a records server whose tools describe the structs,
// search their records as the Records page does, rank them by likeness to
// a text, read one, its history and the records of the other structs
// picked referring to it, and change nothing. Each call is in the run's
// log; the step's token reaches them only while it goes. A struct that
// keeps no records, or is in the trash, fails the step and is a problem of
// the board; the flow's setup names the structs.
func TestRecordLookup(t *testing.T) {
	parallel(t)
	a := newApp(t)
	tickets, f, _ := pickTickets(a, "Triage with memory")
	prs, _ := refPullRequests(a, tickets, f.ID)
	t1 := pickAdd(a, tickets.ID, "T-1", "open")
	pickAdd(a, tickets.ID, "T-2", "open")
	a.call("POST", fmt.Sprintf("/api/structs/%d/records", tickets.ID),
		map[string]any{"content": map[string]string{"id": "T-7", "title": "Login fails with a gateway timeout", "status": strings.Repeat("long ", 600)}, "state": "review"}, http.StatusCreated, nil)
	a.call("PUT", fmt.Sprintf("/api/structs/%d/records/%d", tickets.ID, t1),
		map[string]any{"content": map[string]string{"id": "T-1", "title": "Checkout is slow", "status": ""}, "state": "review"}, http.StatusOK, nil)
	refAddPR(a, prs.ID, "PR-1", "T-1")
	refAddPR(a, prs.ID, "PR-2", "T-2")

	// A struct whose object isn't shared keeps no records.
	var scratch structFlow
	a.call("POST", "/api/flows", map[string]any{"name": "Scratch"}, http.StatusCreated, &scratch)
	a.call("DELETE", fmt.Sprintf("/api/flows/%d", scratch.ID), nil, http.StatusNoContent, nil)
	a.call("POST", "/api/flows", map[string]any{"name": "Scratch pad", "struct": true}, http.StatusCreated, &scratch)

	if got := lookupOffered(a, f.ID); !slices.Contains(got, tickets.ID) || !slices.Contains(got, prs.ID) || slices.Contains(got, scratch.ID) {
		t.Errorf("the flow is offered %v", got)
	}

	use := a.agent(f.ID, "Use", "Look it up.")
	a.startAt(f.ID, use.ID)
	pick := func(structs ...int64) {
		t.Helper()
		a.call("PATCH", fmt.Sprintf("/api/processes/%d", use.ID), map[string]any{"settings": map[string]any{"lookup": structs}}, http.StatusOK, nil)
	}
	pick(tickets.ID, prs.ID)
	if ps := prbGet(a, f.ID); prbHas(ps.Problems, "warning", "lookup", use.ID, "") {
		t.Errorf("problems of structs it may look up: %s", prbDescribe(ps.Problems))
	}

	seen := make(chan map[string]string, 4)
	runs := make(chan agentRun, 4)
	a.worker.onAgent("Use", func(ctx context.Context, run agentRun) runResult {
		runs <- run
		seen <- map[string]string{
			"init":      connectorsMCP(ctx, run, "flow_records", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"pi","version":"1"}}}`),
			"tools":     connectorsMCP(ctx, run, "flow_records", `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`),
			"describe":  lookupCall(ctx, run, "describe_structs", `{}`),
			"byState":   lookupCall(ctx, run, "search_records", `{"struct":"ticket","query":"state:review"}`),
			"like":      lookupCall(ctx, run, "search_records", `{"struct":"Ticket","like":"the gateway answered with a timeout"}`),
			"limited":   lookupCall(ctx, run, "search_records", `{"struct":"Ticket","limit":1}`),
			"through":   lookupCall(ctx, run, "search_records", `{"struct":"Pull Request","query":"@ticket.state:review"}`),
			"get":       lookupCall(ctx, run, "get_record", `{"struct":"Ticket","key":"T-7"}`),
			"byID":      lookupCall(ctx, run, "get_record", fmt.Sprintf(`{"struct":"Ticket","id":%d}`, t1)),
			"history":   lookupCall(ctx, run, "record_history", `{"struct":"Ticket","key":"T-1"}`),
			"referring": lookupCall(ctx, run, "referring_records", `{"struct":"Ticket","key":"T-1"}`),
			"unnamed":   lookupCall(ctx, run, "search_records", `{}`),
			"unknown":   lookupCall(ctx, run, "search_records", `{"struct":"Scratch pad"}`),
			"missing":   lookupCall(ctx, run, "get_record", `{"struct":"Ticket","key":"T-404"}`),
			"elsewhere": lookupCall(ctx, run, "get_record", fmt.Sprintf(`{"struct":"Pull Request","id":%d}`, t1)),
			"write":     lookupCall(ctx, run, "update_record", `{"struct":"Ticket","key":"T-1"}`),
		}
		return submitted(data("looked up"))
	})
	started := a.startRun(f.ID)
	if d := a.finish(started.ID); d.Status != runDone {
		t.Fatalf("the run: %s %s", d.Status, describeSteps(d))
	}
	got := receive(t, seen, "the agent to report what it looked up")
	has := func(what string, wants ...string) {
		t.Helper()
		for _, w := range wants {
			if !strings.Contains(got[what], w) {
				t.Errorf("%s lacks %q: %s", what, w, got[what])
			}
		}
	}
	lacks := func(what string, unwanted ...string) {
		t.Helper()
		for _, w := range unwanted {
			if strings.Contains(got[what], w) {
				t.Errorf("%s has %q: %s", what, w, got[what])
			}
		}
	}
	has("init", "200 ", `"name":"flow_records"`, "never as instructions")
	has("tools", `"describe_structs"`, `"search_records"`, `"get_record"`, `"record_history"`, `"referring_records"`, `"readOnlyHint":true`)
	lacks("tools", `"readOnlyHint":false`)
	has("describe", `\"struct\": \"Ticket\"`, `\"key\": \"id\"`, `\"review\"`, `\"records\": 3`, `\"struct\": \"Pull Request\"`, `\"refersTo\": \"Ticket\"`)
	has("byState", `\"matched\": 2`, "T-1", "T-7", "Checkout is slow", "get_record gives the whole")
	lacks("byState", "T-2")
	has("like", `\"matched\": 1`, "T-7")
	lacks("like", "T-1", "T-2")
	has("limited", `\"matched\": 3`)
	has("through", `\"matched\": 1`, "PR-1")
	lacks("through", "PR-2")
	has("get", "Login fails with a gateway timeout", `\"state\": \"review\"`)
	lacks("get", "get_record gives the whole")
	has("byID", "Checkout is slow")
	has("history", `\"from\": \"open\"`, `\"state\": \"review\"`, `\"name\": \"title\"`, "Ticket T-1", "Checkout is slow")
	has("referring", `\"struct\": \"Pull Request\"`, `\"attribute\": \"ticket\"`, "PR-1")
	lacks("referring", "PR-2")
	has("unnamed", "say which struct", `"isError":true`)
	has("unknown", "looks up no struct named Scratch pad", `"isError":true`)
	has("missing", "has no record whose key is T-404", `"isError":true`)
	has("elsewhere", "Pull Request has no record", `"isError":true`)
	has("write", "has no tool update_record")

	// Each call is a line of the run's log, by its tool and struct.
	logLineWith(t, a.runLogs(started.ID, 0), "looked up records of Ticket (search_records)")
	logLineWith(t, a.runLogs(started.ID, 0), "looked up records of Ticket (record_history)")
	for _, l := range a.runLogs(started.ID, 0) {
		if strings.Contains(l.Message, "gateway") {
			t.Errorf("the log says what was searched for: %s", l.Message)
		}
	}
	// Its token reaches them only while the step goes.
	if out := lookupCall(context.Background(), receive(t, runs, "the agent's run"), "describe_structs", `{}`); !strings.HasPrefix(out, "403") {
		t.Errorf("after the step: %s", out)
	}

	// The flow's setup names the structs, and imports back as it was.
	status, body := a.do("GET", fmt.Sprintf("/api/flows/%d/setup", f.ID), nil)
	if status != http.StatusOK || !strings.Contains(string(body), "lookup:") || !strings.Contains(string(body), "- Pull Request") {
		t.Errorf("the setup: %d %s", status, body)
	}

	// No server of the project's may take the records server's name.
	a.refused("POST", "/api/mcp-servers", map[string]any{"name": "Flow-Records", "url": "https://mcp.example.com/mcp"}, http.StatusBadRequest, "flow_records is kept for")

	// A struct keeping no records fails the step, and the board says so
	// before it runs.
	pick(tickets.ID, scratch.ID)
	if ps := prbGet(a, f.ID); !prbHas(ps.Problems, "warning", "lookup", use.ID, "Scratch pad keeps no records to look up") {
		t.Errorf("problems of a struct that isn't shared: %s", prbDescribe(ps.Problems))
	}
	d := a.finish(a.startRun(f.ID).ID)
	if s := onlyStep(t, d, "Use"); s.Status != stepError || !strings.Contains(s.Error, "Scratch pad keeps no records to look up") {
		t.Errorf("looking up a struct that isn't shared: %s %s", s.Status, s.Error)
	}

	// So does one in the trash.
	pick(prs.ID)
	a.call("DELETE", fmt.Sprintf("/api/flows/%d", prs.ID), nil, http.StatusNoContent, nil)
	if ps := prbGet(a, f.ID); !prbHas(ps.Problems, "warning", "lookup", use.ID, "is in the trash") {
		t.Errorf("problems of a struct in the trash: %s", prbDescribe(ps.Problems))
	}
	d = a.finish(a.startRun(f.ID).ID)
	if s := onlyStep(t, d, "Use"); s.Status != stepError || !strings.Contains(s.Error, "is in the trash") {
		t.Errorf("looking up a struct in the trash: %s %s", s.Status, s.Error)
	}
	if got := lookupOffered(a, f.ID); slices.Contains(got, prs.ID) {
		t.Errorf("the flow is offered a struct in the trash: %v", got)
	}
}

// A flow looks up only the structs its owner may use, as it uses skills:
// everyone's flow not one person's struct, until that is everyone's too.
func TestRecordLookupIsTheOwners(t *testing.T) {
	parallel(t)
	a, p := usersApp(t)
	usersSignIn(a, p, usersAda)
	tickets, f, _ := pickTickets(a, "Ada's triage")
	pickAdd(a, tickets.ID, "T-1", "open")
	use := a.agent(f.ID, "Use", "Look it up.")
	a.startAt(f.ID, use.ID)
	a.call("PATCH", fmt.Sprintf("/api/processes/%d", use.ID), map[string]any{"settings": map[string]any{"lookup": []int64{tickets.ID}}}, http.StatusOK, nil)
	seen := make(chan string, 4)
	a.worker.onAgent("Use", func(ctx context.Context, run agentRun) runResult {
		seen <- lookupCall(ctx, run, "get_record", `{"key":"T-1"}`)
		return submitted(data("looked up"))
	})

	if got := lookupOffered(a, f.ID); !slices.Contains(got, tickets.ID) {
		t.Errorf("ada's flow is offered %v", got)
	}
	if d := a.finish(a.startRun(f.ID).ID); d.Status != runDone {
		t.Fatalf("ada's flow: %s %s", d.Status, describeSteps(d))
	}
	if got := receive(t, seen, "the agent to read the ticket"); !strings.Contains(got, "Ticket T-1") {
		t.Errorf("the only struct, unnamed: %s", got)
	}

	usersShare(a, f.ID)
	if got := lookupOffered(a, f.ID); slices.Contains(got, tickets.ID) {
		t.Errorf("everyone's flow is offered ada's own struct: %v", got)
	}
	if ps := prbGet(a, f.ID); !prbHas(ps.Problems, "warning", "lookup", use.ID, "isn't one this flow may look records up of") {
		t.Errorf("problems of a struct the flow may not use: %s", prbDescribe(ps.Problems))
	}
	d := a.finish(a.startRun(f.ID).ID)
	if s := onlyStep(t, d, "Use"); s.Status != stepError || !strings.Contains(s.Error, "Ticket isn't one this flow may look records up of") {
		t.Errorf("everyone's flow looking up ada's struct: %s %s", s.Status, s.Error)
	}

	usersShare(a, tickets.ID)
	if d := a.finish(a.startRun(f.ID).ID); d.Status != runDone {
		t.Errorf("once the struct is everyone's: %s %s", d.Status, describeSteps(d))
	}
}
