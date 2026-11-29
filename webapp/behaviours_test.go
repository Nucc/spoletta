package main

import (
	"strings"
	"testing"
)

// What fires a behaviour: entering a state it names, a field it names
// changing, either of the two when it names both, and anything at all
// when it names neither; a record whose content isn't fields changes no
// field.
func TestFiresOn(t *testing.T) {
	ticket := func(state, summary, updated string) recordVersion {
		return recordVersion{state: state, content: `{"key": "T-1", "summary": "` + summary + `", "updated": "` + updated + `"}`}
	}
	open := ticket("open", "Login fails", "1")
	for _, c := range []struct {
		name           string
		states, fields []string
		after          recordVersion
		want           bool
	}{
		{"entering a state named", []string{"in progress"}, nil, ticket("in progress", "Login fails", "1"), true},
		{"entering another state", []string{"in progress"}, nil, ticket("done", "Login fails", "1"), false},
		{"a field changing, with only states named", []string{"in progress"}, nil, ticket("open", "Login fails on Safari", "1"), false},
		{"a field named changing", nil, []string{"summary"}, ticket("open", "Login fails on Safari", "1"), true},
		{"another field changing", nil, []string{"summary"}, ticket("open", "Login fails", "2"), false},
		{"the state moving, with only fields named", nil, []string{"summary"}, ticket("done", "Login fails", "1"), false},
		{"either, by the state", []string{"done"}, []string{"summary"}, ticket("done", "Login fails", "1"), true},
		{"either, by the field", []string{"done"}, []string{"summary"}, ticket("open", "Login fails on Safari", "1"), true},
		{"anything, a field", nil, nil, ticket("open", "Login fails", "2"), true},
		{"anything, the state", nil, nil, ticket("review", "Login fails", "1"), true},
		{"anything, written the same", nil, nil, recordVersion{state: "open", content: `{"updated": "1", "summary": "Login fails", "key": "T-1"}`}, false},
		{"text that isn't fields, with a field named", nil, []string{"summary"}, recordVersion{state: "open", content: "plain"}, false},
	} {
		if got := firesOn(c.states, c.fields, open, c.after); got != c.want {
			t.Errorf("%s: fires %v, want %v", c.name, got, c.want)
		}
	}
}

// A flow syncing a ticket to another system: its copy of the shared Ticket
// on the top board, taken by a script pushing it, and a note it keeps of
// what it pushed, which isn't stored.
func behaviourBoard() snapshot {
	store := int64(10)
	return snapshot{
		Processes: []process{
			{ID: 1, Name: "Push", Kind: kindScript},
			{ID: 2, Name: "Inner", Kind: kindFlow},
			{ID: 3, Name: "Deep", Kind: kindScript, Parent: versionID(2)},
		},
		Objects: []snapshotObject{
			{ID: 20, Name: "Ticket", Store: &store},
			{ID: 21, Name: "Pushed"},
			{ID: 22, Name: "Kept", Persistent: true},
			{ID: 23, Name: "Other ticket", Store: &store, Parent: versionID(2)},
		},
		States: []objectState{{ID: 30, Object: 20, Name: "in progress"}},
		Links: []snapshotLink{
			{ID: 40, Process: 1, Object: 20, Direction: directionInput, Role: roleInstrument},
			{ID: 41, Process: 1, Object: 21, Direction: directionOutput},
		},
		Start: startsWith(1),
	}
}

// What keeps a flow from running as a behaviour, which changes nothing
// here: yielding what is shared or stored, on any of its boards, picking
// or following a record, querying the record it is handed, and not having
// exactly one copy of the struct, one record, on its top board to hand it
// to. A copy on an inner board isn't one it hands the record to.
func TestBehaviourProblems(t *testing.T) {
	store := int64(10)
	for _, c := range []struct {
		name   string
		change func(s *snapshot)
		want   string
	}{
		{"none", func(s *snapshot) {}, ""},
		{"yielding the record", func(s *snapshot) {
			s.Links = append(s.Links, snapshotLink{ID: 42, Process: 1, Object: 20, Direction: directionOutput, State: 30})
		}, `"Push" yields "Ticket", which is shared`},
		{"yielding another copy on an inner board", func(s *snapshot) {
			s.Links = append(s.Links, snapshotLink{ID: 42, Process: 3, Object: 23, Direction: directionOutput})
		}, `"Deep" yields "Other ticket", which is shared`},
		{"yielding what is stored", func(s *snapshot) {
			s.Links = append(s.Links, snapshotLink{ID: 42, Process: 1, Object: 22, Direction: directionOutput})
		}, `"Push" yields "Kept", which is stored`},
		{"querying the record", func(s *snapshot) {
			s.Links[0].Query = &linkQuery{Limit: 1}
		}, `"Push" queries it`},
		{"picking", func(s *snapshot) { s.Objects[0].Pick = &objectPick{States: []string{"in progress"}} }, `"Ticket" picks none`},
		{"following", func(s *snapshot) { s.Objects[1].Follows = &objectFollow{Object: 20, Attribute: "key"} }, `"Pushed" follows no reference`},
		{"no copy", func(s *snapshot) { s.Objects[0].Store = nil }, "has no copy of"},
		{"two copies", func(s *snapshot) {
			s.Objects = append(s.Objects, snapshotObject{ID: 24, Name: "Ticket 2", Store: &store})
		}, "has 2 copies of"},
		{"a list", func(s *snapshot) { s.Objects[0].Many = true }, `"Ticket" is a list here`},
	} {
		s := behaviourBoard()
		c.change(&s)
		ps := behaviourProblems(s, store, "Ticket")
		switch {
		case c.want == "" && len(ps) > 0:
			t.Errorf("%s: problems %+v, want none", c.name, ps)
		case c.want != "" && (len(ps) != 1 || !strings.Contains(ps[0].msg, c.want)):
			t.Errorf("%s: problems %+v, want one saying %q", c.name, ps, c.want)
		}
	}
}

// A board a behaviour runs holds what keeps it from running as one as an
// error, as Run and Publish refuse it while the behaviour is on, and
// the copy handed the record isn't one nothing generates.
func TestBehaviourBoardProblems(t *testing.T) {
	s := behaviourBoard()
	f := soundFacts()
	f.behaviours = map[int64]string{10: "Ticket"}
	for _, p := range boardProblems(s, f) {
		if p.Rule == "behaviour" || p.Rule == "generated" {
			t.Errorf("a sound behaviour's board: %s %s", p.Rule, p.Message)
		}
	}
	s.Links = append(s.Links, snapshotLink{ID: 42, Process: 1, Object: 20, Direction: directionOutput})
	var found bool
	for _, p := range boardProblems(s, f) {
		if p.Rule == "behaviour" {
			found = p.Level == problemError && p.Process != nil && *p.Process == 1 && p.Object != nil && *p.Object == 20
		}
	}
	if !found {
		t.Errorf("a behaviour's board yielding its record: %s", describeProblems(boardProblems(s, f)))
	}
	f.behaviours = nil
	for _, p := range boardProblems(s, f) {
		if p.Rule == "behaviour" {
			t.Errorf("a board no behaviour runs: %s", p.Message)
		}
	}
}

// The OPL says what triggers each behaviour of a copy's struct.
func TestBehaviourOPL(t *testing.T) {
	s := behaviourBoard()
	got := oplWith(s, nil, nil, func(store int64, name string) []string {
		if store != 10 {
			t.Errorf("asked about store %d", store)
		}
		return []string{name + " entering \"in progress\" triggers a behaviour."}
	})
	if !strings.Contains(got, `"Ticket" entering "in progress" triggers a behaviour.`) {
		t.Errorf("the OPL:\n%s", got)
	}
}
