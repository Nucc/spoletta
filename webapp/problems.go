package main

// A board's problems: what is wrong with it, worked out before it runs from
// the rules the engine and the import keep to, so a flow that can start but
// is broken shows so on the board rather than when it is run. Each problem
// names the process or object it is about and says why in a sentence.
//
// An error is something a run of the board can't get past as it is drawn:
// nothing for the start to begin with, a subflow process running no flow
// or one that is gone, a connector process with no connector or operation,
// or an operation missing an argument it needs. Run refuses a board with
// errors, listing them. A warning is what a run may well get past, or what
// depends on what is set up outside the board and can change before the
// step runs, which the step itself checks: an object nothing generates, a
// process nothing leads to, an agent with no model to use, one running with
// Claude Code where the worker hasn't it or on a model it can't use, a
// review whose role nobody holds, a reminder that never comes, a
// repository the flow doesn't have, and skills, MCP servers, credentials
// and tokens the flow may not or can't use. Schedules, the API and runs on records run the
// version published without asking (see publish.go), so the board also says
// whether that version has errors.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	problemError   = "error"
	problemWarning = "warning"
)

// What is wrong with a board, and where.
type problem struct {
	// problemError or problemWarning.
	Level string `json:"level"`
	// Which rule it breaks, such as "unreached", for the board to tell
	// problems apart by.
	Rule    string `json:"rule"`
	Message string `json:"message"`
	// The process or object it is about, if any.
	Process *int64 `json:"process,omitempty"`
	Object  *int64 `json:"object,omitempty"`
	// The flow process whose board that is on; none for the top board.
	Board *int64 `json:"board,omitempty"`
}

// What the rules need to know of the app beyond the board.
type problemFacts struct {
	// Whether the flow is a procedure, whose top board's objects the flows
	// running it give.
	module bool
	// Whether people sign in, so roles say who decides reviews.
	signIn bool
	// The MCP servers, the installed connectors among them, by id.
	servers map[int64]serverFacts
	// The flows there are, by id: what subflow processes run; and those of
	// them in the trash, which a run calling them fails on.
	flows   map[int64]bool
	trashed map[int64]bool
	// Skills and credentials processes picked, by id; those not there are
	// gone.
	skills      map[int64]pickFacts
	credentials map[int64]pickFacts
	// The structs processes look records up of, by id; see
	// records_lookup.go.
	lookup map[int64]lookupFacts
	// The roles someone holds, by roleKey.
	roles map[string]bool
	// The model a process without one of its own uses, and whether that is
	// known: not when the worker can't be asked.
	defaultModel string
	modelKnown   bool
	// For boards with a process running with Claude Code: the coding
	// agents the worker offers, and the providers whose models Claude Code
	// may use; neither when the worker can't be asked. And the default model
	// for Claude Code, if the settings keep one.
	harnesses     []string
	claude        claudeProviders
	claudeDefault string
	// The objects copies follow that are still there.
	sources map[int64]bool
	// The shared structs whose behaviours turned on run the flow, by their
	// store, with their names; see behaviours.go.
	behaviours map[int64]string
}

type serverFacts struct {
	name, auth, connector string
	// For a server taking a token, a connector's included, whether an admin
	// set it; for one people sign in to, whether whoever asks connected it.
	connected bool
}

// A skill or credential picked: its name, whether the flow may use it, and
// for a credential whether it has its secret.
type pickFacts struct {
	name           string
	usable, secret bool
}

// A struct a process looks records up of: whether it is in the trash, the
// flow may use it, and its object is shared, so it keeps records.
type lookupFacts struct {
	name                    string
	trashed, usable, shared bool
}

// The board's problems, errors first, each kind in the order of the board.
func boardProblems(s snapshot, f problemFacts) []problem {
	c := newProblemCheck(s, f)
	c.start()
	c.processes()
	c.objects()
	c.picked()
	c.queries()
	c.keptRecords()
	c.untyped()
	c.followed()
	c.behaviours()
	c.unreached()
	c.branchRule()
	out := []problem{}
	for _, level := range []string{problemError, problemWarning} {
		for _, p := range c.found {
			if p.Level == level {
				out = append(out, p)
			}
		}
	}
	return out
}

// The board as the rules read it.
type problemCheck struct {
	s snapshot
	f problemFacts
	// Processes and objects by id.
	procs map[int64]process
	objs  map[int64]snapshotObject
	// Each process's links, and the states each link lists.
	links      map[int64][]snapshotLink
	linkStates map[int64][]int64
	// Whether something on the board generates the object, as the engine
	// counts it, and the processes taking it other than by a query.
	generated map[int64]bool
	takers    map[int64][]int64
	// The connections out of each process, and into it.
	out, in map[int64][]connection
	found   []problem
}

func newProblemCheck(s snapshot, f problemFacts) *problemCheck {
	c := &problemCheck{s: s, f: f, procs: map[int64]process{}, objs: map[int64]snapshotObject{}, links: map[int64][]snapshotLink{},
		linkStates: map[int64][]int64{}, generated: map[int64]bool{}, takers: map[int64][]int64{},
		out: map[int64][]connection{}, in: map[int64][]connection{}}
	for _, p := range s.Processes {
		c.procs[p.ID] = p
	}
	for _, o := range s.Objects {
		c.objs[o.ID] = o
	}
	for _, ls := range s.LinkStates {
		c.linkStates[ls.Link] = append(c.linkStates[ls.Link], ls.State)
	}
	for _, l := range s.Links {
		if _, ok := c.procs[l.Process]; !ok {
			continue
		}
		c.links[l.Process] = append(c.links[l.Process], l)
		if l.Direction == directionInput && l.Query == nil && !slices.Contains(c.takers[l.Object], l.Process) {
			c.takers[l.Object] = append(c.takers[l.Object], l.Process)
		}
	}
	for _, l := range s.Links {
		p, ok := c.procs[l.Process]
		if !ok || l.Direction != directionOutput {
			continue
		}
		states := c.linkStates[l.ID]
		if generatesOutput(p.Kind, l.State != 0 || len(states) > 0, len(states) > 0, c.takes(p.ID, l.Object)) {
			c.generated[l.Object] = true
		}
	}
	// An object picking a record holds the one its run took from the
	// start; see picks.go. So does the copy of a struct a behaviour's run
	// is handed the record that changed in; see behaviours.go.
	for _, o := range s.Objects {
		if holdsRecord(o, s.Objects) && !f.module {
			c.generated[o.ID] = true
		}
	}
	for store := range f.behaviours {
		if o, n := behaviourCopy(s, store); n == 1 {
			c.generated[o.ID] = true
		}
	}
	for _, cn := range s.Connections {
		c.out[cn.Source] = append(c.out[cn.Source], cn)
		c.in[cn.Target] = append(c.in[cn.Target], cn)
	}
	return c
}

// Whether a process of the kind generates the object an output link of its
// names: a human generates only what they fill in, not the objects they
// decide the state of nor those they review without states to decide
// between, and an agent doesn't generate what it reviews. inState says the
// link gives the object a state or states to pick from, decides that an
// agent picks among them, and takes that the process takes the object too.
func generatesOutput(kind string, inState, decides, takes bool) bool {
	switch {
	case kind == kindHuman && (inState || takes):
		return false
	case decides && takes:
		return false
	}
	return true
}

// A query's search and like (queries.go). A value either names that no
// object of the flow is fails every step of its process, and one its
// process doesn't take plainly fails it unless it is given it otherwise, as
// a flow's start gives what its flow process takes. A search of what isn't
// a shared struct's records fails its steps, and one naming what its
// records have no field of matches nothing there, so may select none,
// which an agent deciding whether a ticket is new would read as none like
// it.
func (c *problemCheck) queries() {
	for _, p := range c.s.Processes {
		for _, l := range c.links[p.ID] {
			if l.Query == nil || l.Direction != directionInput {
				continue
			}
			o := c.objs[l.Object]
			for _, text := range []string{l.Query.Search, l.Query.Like} {
				parts, msg := queryValues("", text)
				if msg != "" {
					continue
				}
				for _, part := range parts {
					if part.object == "" {
						continue
					}
					var named []snapshotObject
					for _, n := range c.s.Objects {
						if strings.EqualFold(slug(n.Name), slug(part.object)) {
							named = append(named, n)
						}
					}
					i := slices.IndexFunc(named, func(n snapshotObject) bool { return c.takes(p.ID, n.ID) })
					switch {
					case len(named) == 0:
						c.onProcess(problemError, "query-value", p, "%s's query of %s names %s, which no object of the flow is, so its steps fail: name one %s takes.",
							quote(p.Name), quote(o.Name), quote(part.object), quote(p.Name))
					case i < 0:
						c.onProcess(problemWarning, "query-value", p, "%s's query of %s names %s, which it doesn't take, so its steps fail unless it is given it: link %s to it.",
							quote(p.Name), quote(o.Name), quote(part.object), quote(part.object))
					case part.attribute != "" && !c.hasField(named[i].ID, part.attribute):
						c.onProcess(problemWarning, "query-value", p, "%s's query of %s names %s's %s, which it has no attribute of.",
							quote(p.Name), quote(o.Name), quote(named[i].Name), quote(part.attribute))
					}
				}
			}
			if l.Query.Search == "" {
				continue
			}
			if o.Store == nil {
				c.onProcess(problemError, "query-search", p, "%s searches %s's records, but only a shared struct's records are searched, so its steps fail: take the search out, or select them by a rule.",
					quote(p.Name), quote(o.Name))
				continue
			}
			for _, key := range c.unknownKeys(o, parseSearch(blankValues(l.Query.Search))) {
				c.onProcess(problemWarning, "query-search", p, "%s's search of %s names %s, which its records have no field of, so that part of it matches nothing.",
					quote(p.Name), quote(o.Name), quote(key))
			}
		}
	}
}

// Output links keeping the records already stored (shared.go) that keep
// none, as the board came to be drawn since: their object isn't shared any
// more, or their process takes it too and so writes back what it took.
func (c *problemCheck) keptRecords() {
	for _, p := range c.s.Processes {
		for _, l := range c.links[p.ID] {
			if !l.KeepStored || l.Direction != directionOutput {
				continue
			}
			o := c.objs[l.Object]
			takes := slices.ContainsFunc(c.links[p.ID], func(i snapshotLink) bool { return i.Object == l.Object && i.Direction == directionInput })
			switch {
			case o.Store == nil:
				c.onProcess(problemWarning, "keep-stored", p, "%s keeps the records of %s already stored, but %s isn't a shared struct's object, so it keeps none.",
					quote(p.Name), quote(o.Name), quote(o.Name))
			case takes:
				c.onProcess(problemWarning, "keep-stored", p, "%s takes %s too, so it writes back the records it took and refreshes those it finds stored, whatever its link to it says: take that out, or generate %s alone.",
					quote(p.Name), quote(o.Name), quote(o.Name))
			}
		}
	}
}

// Objects an agent generates with attributes of no type, which may hold
// any value: its tool can't tell the model how to write one, and models
// then write text as JSON inside a string, or a whole object in one
// attribute. One warning an object, naming them, for the first agent
// process generating it; a file or a reference, which has no type, and an
// object without attributes, which holds any value, aren't counted.
func (c *problemCheck) untyped() {
	told := map[int64]bool{}
	for _, p := range c.s.Processes {
		if p.Kind != kindAgent {
			continue
		}
		for _, l := range c.links[p.ID] {
			if l.Direction != directionOutput || told[l.Object] {
				continue
			}
			states := c.linkStates[l.ID]
			if !generatesOutput(p.Kind, l.State != 0 || len(states) > 0, len(states) > 0, c.takes(p.ID, l.Object)) {
				continue
			}
			var names []string
			for _, a := range c.s.Attributes {
				if a.Object == l.Object && a.Type == typeAny && !a.File && a.Ref == nil {
					names = append(names, quote(a.Name))
				}
			}
			if len(names) == 0 {
				continue
			}
			told[l.Object] = true
			o := c.objs[l.Object]
			holds, each := "holds", "it"
			if len(names) > 1 {
				holds, each = "hold", "each"
			}
			c.onObject(problemWarning, "untyped", o, "%s generates %s, whose %s %s any value, so its model isn't told how to write %s: give %s a type, such as text.",
				quote(p.Name), quote(o.Name), list(names, "and"), holds, each, each)
		}
	}
}

// Whether the object has a field of the name, as a search's facets match
// names: an attribute, or an object it is made of. One with neither, whose
// content is any value, is taken to have it.
func (c *problemCheck) hasField(object int64, name string) bool {
	fields := c.fields(object)
	return len(fields) == 0 || slices.ContainsFunc(fields, func(f string) bool { return strings.EqualFold(slug(f), slug(name)) })
}

// The fields a record of the object holds: its attributes, then the objects
// it is made of.
func (c *problemCheck) fields(object int64) []string {
	var fields []string
	for _, a := range c.s.Attributes {
		if a.Object == object {
			fields = append(fields, a.Name)
		}
	}
	for _, o := range c.s.Objects {
		if o.Owner != nil && *o.Owner == object {
			fields = append(fields, o.Name)
		}
	}
	return fields
}

// The keys of the search, each once, that none of the shared object's
// records' facets has (readRecordTable): not the record's own (id, state,
// updated, run), a field, nor one reached through a reference. With a
// reference, a key naming no field may name one of the record it refers
// to, as title does @ticket.title, so passes.
func (c *problemCheck) unknownKeys(o snapshotObject, n *searchNode) []string {
	fields := c.fields(o.ID)
	var refs []string
	for _, a := range c.s.Attributes {
		if a.Object == o.ID && a.Ref != nil {
			refs = append(refs, strings.ToLower(slug(a.Name)))
		}
	}
	var unknown []string
	var walk func(n *searchNode)
	walk = func(n *searchNode) {
		for _, inner := range n.nodes {
			walk(inner)
		}
		if n.kind != "term" || !n.hasKey {
			return
		}
		k := strings.ToLower(strings.TrimPrefix(n.key, "@"))
		head, _, dotted := strings.Cut(k, ".")
		switch {
		case slices.Contains([]string{"id", "state", "updated", "run"}, k):
		case slices.ContainsFunc(fields, func(f string) bool { return strings.ToLower(slug(f)) == k }):
		case dotted && slices.Contains(refs, head):
		case !dotted && len(refs) > 0:
		default:
			if !slices.Contains(unknown, n.key) {
				unknown = append(unknown, n.key)
			}
		}
	}
	walk(n)
	return unknown
}

// Whether the process takes the object, by a link other than a query.
func (c *problemCheck) takes(process, object int64) bool {
	return slices.ContainsFunc(c.links[process], func(l snapshotLink) bool {
		return l.Object == object && l.Direction == directionInput && l.Query == nil
	})
}

func (c *problemCheck) add(level, rule string, process, object *int64, format string, args ...any) {
	p := problem{Level: level, Rule: rule, Message: fmt.Sprintf(format, args...), Process: process, Object: object}
	switch {
	case process != nil:
		p.Board = c.procs[*process].Parent
	case object != nil:
		p.Board = c.objs[*object].Parent
	}
	c.found = append(c.found, p)
}

func (c *problemCheck) onProcess(level, rule string, p process, format string, args ...any) {
	id := p.ID
	c.add(level, rule, &id, nil, format, args...)
}

func (c *problemCheck) onObject(level, rule string, o snapshotObject, format string, args ...any) {
	id := o.ID
	c.add(level, rule, nil, &id, format, args...)
}

// Whether the top board's start leads to a process on it.
func (c *problemCheck) started() bool {
	return len(c.topStarts()) > 0
}

// The processes on the top board its start points at.
func (c *problemCheck) topStarts() []int64 {
	var ps []int64
	for _, t := range c.s.Start.processes() {
		if p, ok := c.procs[t]; ok && p.Parent == nil {
			ps = append(ps, t)
		}
	}
	return ps
}

// A run begins at the top board's start; without it, Run runs nothing.
// A procedure is run with what the flow running it gives, which the
// processes taking it run on, so it only warns.
func (c *problemCheck) start() {
	if c.started() {
		return
	}
	top := slices.ContainsFunc(c.s.Processes, func(p process) bool { return p.Parent == nil })
	switch {
	case !top && !c.f.module:
		c.add(problemError, "start", nil, nil, "The board has no process yet: add one, such as an agent from the building blocks, and connect the start to it.")
	case !c.f.module:
		c.add(problemError, "start", nil, nil, "Nothing runs: connect the start to the process a run begins with.")
	case top:
		c.add(problemWarning, "start", nil, nil, "The procedure's start leads nowhere, so run on its own it does nothing, and run by another flow only its processes taking what that flow gives run.")
	}
}

func (c *problemCheck) processes() {
	for _, p := range c.s.Processes {
		switch p.Kind {
		case kindSubflow:
			c.subflow(p)
		case kindConnector:
			c.connector(p)
		case kindHuman:
			c.human(p)
		case kindAgent:
			c.agent(p)
		}
		if p.Kind == kindAgent || p.Kind == kindScript {
			c.picks(p)
		}
	}
}

func (c *problemCheck) subflow(p process) {
	switch flow := p.Settings.Flow; {
	case flow == nil:
		c.onProcess(problemError, "subflow", p, "%s runs no flow: pick the procedure it runs in its panel.", quote(p.Name))
	case !c.f.flows[*flow]:
		c.onProcess(problemError, "subflow", p, "The flow %s runs was deleted: pick another in its panel.", quote(p.Name))
	case c.f.trashed[*flow]:
		c.onProcess(problemError, "subflow", p, "The procedure %s runs is in the trash: restore it, or pick another in its panel.", quote(p.Name))
	}
}

// A connector process carries out its one operation, so without the
// connector, the operation or an argument the operation needs, it fails
// whenever it runs.
func (c *problemCheck) connector(p process) {
	cs := p.Settings.Connector
	if cs == nil || cs.Server == 0 {
		msg := fmt.Sprintf("%s uses no connector: pick one in its panel.", quote(p.Name))
		if k := operationConnector(cs); k != nil && !c.installed(k.Name) {
			msg = fmt.Sprintf("%s needs the %s connector, which isn't installed: an admin installs it in Settings, under Connectors, and then you pick it in its panel.", quote(p.Name), k.Title)
		}
		c.onProcess(problemError, "connector", p, "%s", msg)
		return
	}
	server, ok := c.f.servers[cs.Server]
	if !ok {
		c.onProcess(problemError, "connector", p, "The connector %s uses was removed: pick one again in its panel.", quote(p.Name))
		return
	}
	k := findConnector(server.connector)
	if k == nil {
		c.onProcess(problemError, "connector", p, "%s is an MCP server, which an agent process uses, not a connector: pick a connector for %s in its panel.", server.name, quote(p.Name))
		return
	}
	op := k.operation(cs.Operation)
	if op == nil {
		c.onProcess(problemError, "connector", p, "Pick what %s does with %s in its panel.", quote(p.Name), server.name)
		return
	}
	for _, param := range op.Params {
		if param.Required && strings.TrimSpace(cs.Args[param.Name]) == "" {
			c.onProcess(problemError, "connector", p, "%s's %s needs its %s: fill it in in its panel.", quote(p.Name), op.Title, param.Name)
		}
	}
	if !server.connected {
		c.onProcess(problemWarning, "token", p, "The connector %s has no token yet, so %s fails until an admin sets it in Settings, under MCP servers.", server.name, quote(p.Name))
	}
	names := c.inputNames(p)
	for _, name := range slices.Sorted(maps.Keys(cs.Args)) {
		for _, m := range placeholder.FindAllStringSubmatch(cs.Args[name], -1) {
			if ref := m[1]; !slices.ContainsFunc(names, func(n string) bool { return ref == n || strings.HasPrefix(ref, n+".") }) {
				c.onProcess(problemWarning, "argument", p, "%s's %s names %s, which %s doesn't take, so it fails once it runs.", quote(p.Name), name, quote(ref), quote(p.Name))
			}
		}
	}
}

// The connector an operation of a connector process with none picked
// belongs to, when only one has an operation of that name.
func operationConnector(cs *connectorSettings) *connector {
	if cs == nil || cs.Operation == "" {
		return nil
	}
	var found *connector
	for _, k := range connectors {
		if k.operation(cs.Operation) != nil {
			if found != nil {
				return nil
			}
			found = k
		}
	}
	return found
}

// Whether a server of the connector is installed.
func (c *problemCheck) installed(connector string) bool {
	for _, s := range c.f.servers {
		if s.connector == connector {
			return true
		}
	}
	return false
}

// The names of what a step of the process takes: what it links to, a
// failure it handles and what the process that failed took, and for the
// process a board's start leads to, what is given the board from outside.
func (c *problemCheck) inputNames(p process) []string {
	var names []string
	takes := func(id int64) {
		for _, l := range c.links[id] {
			if l.Direction == directionInput {
				names = append(names, c.objs[l.Object].Name)
			}
		}
	}
	takes(p.ID)
	for _, cn := range c.in[p.ID] {
		if cn.Kind == connectionFailure {
			names = append(names, "Failure of "+c.procs[cn.Source].Name)
			takes(cn.Source)
		}
	}
	if p.Parent != nil && slices.Contains(c.innerStarts(*p.Parent), p.ID) {
		takes(*p.Parent)
	}
	if p.Parent == nil && c.f.module && slices.Contains(c.topStarts(), p.ID) {
		for _, o := range c.s.Objects {
			if o.Parent == nil && o.Owner == nil {
				names = append(names, o.Name)
			}
		}
	}
	return names
}

// The processes a flow process's board starts with.
func (c *problemCheck) innerStarts(flowProcess int64) []int64 {
	for _, b := range c.s.Boards {
		if b.Process == flowProcess {
			return b.Start.processes()
		}
	}
	return nil
}

// A review is decided by those holding a role its people name, or admins
// when nobody does; a reminder, or handing it on, due at or after its time
// limit never comes; and it is handed on only with both a time and roles to
// hand it to, and only when a role decides it at all.
func (c *problemCheck) human(p process) {
	s := p.Settings
	if s.RemindAfter != nil && s.WaitAtMost != nil && *s.RemindAfter >= *s.WaitAtMost {
		c.onProcess(problemWarning, "reminder", p, "%s reminds every %s but fails after %s, so nobody is ever reminded: make the reminder shorter.",
			quote(p.Name), durationText(*s.RemindAfter), durationText(*s.WaitAtMost))
	}
	var roles []string
	for _, l := range c.links[p.ID] {
		if o := c.objs[l.Object]; l.Direction == directionInput && o.Human && !slices.Contains(roles, strings.TrimSpace(o.Name)) {
			roles = append(roles, strings.TrimSpace(o.Name))
		}
	}
	switch {
	case s.EscalateAfter != nil && len(s.EscalateTo) == 0:
		c.onProcess(problemWarning, "escalation", p, "%s hands its review on after %s but names no role to hand it to: name one, or clear the time.",
			quote(p.Name), durationText(*s.EscalateAfter))
	case s.EscalateAfter == nil && len(s.EscalateTo) > 0:
		c.onProcess(problemWarning, "escalation", p, "%s names %s to hand its review on to but no time to wait first, so it is never handed on.",
			quote(p.Name), quotedList(s.EscalateTo))
	case s.EscalateAfter != nil && s.WaitAtMost != nil && *s.EscalateAfter >= *s.WaitAtMost:
		c.onProcess(problemWarning, "escalation", p, "%s hands its review on after %s but fails after %s, so it is never handed on: make the wait shorter.",
			quote(p.Name), durationText(*s.EscalateAfter), durationText(*s.WaitAtMost))
	case s.EscalateAfter != nil && len(roles) == 0:
		c.onProcess(problemWarning, "escalation", p, "Anyone who sees the flow decides %s already, so handing it on to %s changes nothing: connect the people who decide it first.",
			quote(p.Name), quotedList(s.EscalateTo))
	}
	if !c.f.signIn {
		return
	}
	if s.EscalateAfter != nil && len(roles) > 0 {
		var unheld []string
		for _, r := range s.EscalateTo {
			if !c.f.roles[roleKey(r)] {
				unheld = append(unheld, strings.TrimSpace(r))
			}
		}
		if len(unheld) > 0 {
			c.onProcess(problemWarning, "role", p, "Nobody holds the role %s, which %s is handed on to: an admin gives the role in Settings, under People.",
				quotedList(unheld), quote(p.Name))
		}
	}
	if len(roles) == 0 || slices.ContainsFunc(roles, func(r string) bool { return c.f.roles[roleKey(r)] }) {
		return
	}
	who := quote(roles[0])
	if len(roles) > 1 {
		who = "any of " + quotedList(roles)
	}
	c.onProcess(problemWarning, "role", p, "Nobody holds the role %s, so only admins decide %s: an admin gives the role in Settings, under People.", who, quote(p.Name))
}

// An agent without a model of its own uses the default; without one, it
// has none to run on.
func (c *problemCheck) agent(p process) {
	ownDefault := p.Settings.Harness == harnessClaude && c.f.claudeDefault != ""
	if p.Model == "" && c.f.modelKnown && c.f.defaultModel == "" && !ownDefault {
		c.onProcess(problemWarning, "model", p, "%s has no model, and there is no default model: pick one in its panel, or have an admin add a model provider in Settings.", quote(p.Name))
	}
	if p.Settings.Harness == harnessClaude && c.f.harnesses != nil {
		c.claudeCode(p)
	}
	for _, id := range p.Settings.MCPServers {
		server, ok := c.f.servers[id]
		switch {
		case !ok:
			c.onProcess(problemWarning, "mcp", p, "An MCP server %s uses was removed, so it fails once it runs: pick its MCP servers again in its panel.", quote(p.Name))
		case server.connected:
		case server.auth == authToken:
			c.onProcess(problemWarning, "mcp", p, "The MCP server %s has no token yet, so %s fails until an admin sets it in Settings, under MCP servers.", server.name, quote(p.Name))
		case server.auth == authHeaders:
			c.onProcess(problemWarning, "mcp", p, "The MCP server %s has no headers yet, so %s fails until an admin sets them in Settings, under MCP servers.", server.name, quote(p.Name))
		default:
			c.onProcess(problemWarning, "mcp", p, "You haven't connected the MCP server %s, so %s fails in runs you start: connect it in Settings, under MCP servers.", server.name, quote(p.Name))
		}
	}
	for _, id := range p.Settings.Skills {
		skill, ok := c.f.skills[id]
		switch {
		case !ok:
			c.onProcess(problemWarning, "skill", p, "A skill %s uses was deleted, so it fails once it runs: pick its skills again in its panel.", quote(p.Name))
		case !skill.usable:
			c.onProcess(problemWarning, "skill", p, "The skill %s isn't one this flow may use, so %s fails once it runs: share it with the flow's owner, or pick another.", skill.name, quote(p.Name))
		}
	}
	for _, id := range p.Settings.Lookup {
		st, ok := c.f.lookup[id]
		switch {
		case !ok:
			c.onProcess(problemWarning, "lookup", p, "A struct %s looks records up of was deleted, so it fails once it runs: pick them again in its panel.", quote(p.Name))
		case st.trashed:
			c.onProcess(problemWarning, "lookup", p, "The struct %s, whose records %s looks up, is in the trash, so it fails once it runs: restore it, or pick another.", st.name, quote(p.Name))
		case !st.usable:
			c.onProcess(problemWarning, "lookup", p, "The struct %s isn't one this flow may look records up of, so %s fails once it runs: share it with the flow's owner, or pick another.", st.name, quote(p.Name))
		case !st.shared:
			c.onProcess(problemWarning, "lookup", p, "The struct %s keeps no records to look up, as its object isn't shared, so %s fails once it runs: share its object, or pick another.", st.name, quote(p.Name))
		}
	}
}

// An agent running with Claude Code needs a worker that has it, and a model
// of a provider speaking Anthropic's API, or Claude's on Bedrock: its own,
// or the default it takes, Claude Code's own if the settings keep one.
func (c *problemCheck) claudeCode(p process) {
	if !slices.Contains(c.f.harnesses, harnessClaude) {
		c.onProcess(problemWarning, "harness", p, "%s runs with Claude Code, which the worker doesn't offer, so it fails once it runs: have an operator build the worker's images with Claude Code, or switch it to pi in its panel.", quote(p.Name))
	}
	switch {
	case p.Model != "" && !c.f.claude.takes(p.Model):
		c.onProcess(problemWarning, "model", p, "Claude Code can't use the model %s, so %s fails once it runs: it takes only models of a provider speaking Anthropic's API, or Claude's on Bedrock; pick another in its panel.", p.Model, quote(p.Name))
	case p.Model != "":
	case c.f.claudeDefault != "":
		if !c.f.claude.takes(c.f.claudeDefault) {
			c.onProcess(problemWarning, "model", p, "Claude Code's default model %s isn't one it can use any more, so %s fails once it runs: an admin picks another in Settings, under Model providers, or pick a model for it in its panel.", c.f.claudeDefault, quote(p.Name))
		}
	case c.f.modelKnown && c.f.defaultModel != "" && !c.f.claude.takes(c.f.defaultModel):
		c.onProcess(problemWarning, "model", p, "The default model %s isn't one Claude Code can use, so %s fails once it runs: pick a model for it in its panel, or have an admin pick a default model for Claude Code in Settings, under Model providers.", c.f.defaultModel, quote(p.Name))
	}
}

// What an agent or script process picked besides: the credentials it calls
// services with, and the repositories it works on.
func (c *problemCheck) picks(p process) {
	for _, id := range p.Settings.Credentials {
		cred, ok := c.f.credentials[id]
		switch {
		case !ok:
			c.onProcess(problemWarning, "credential", p, "A credential %s uses was removed, so it fails once it runs: pick its credentials again in its panel.", quote(p.Name))
		case !cred.usable:
			c.onProcess(problemWarning, "credential", p, "A credential %s uses isn't one this flow may use, so it fails once it runs: an admin gives it in Settings, under Credentials, or pick another.", quote(p.Name))
		case !cred.secret:
			c.onProcess(problemWarning, "credential", p, "The credential %s has no secret, so %s fails until an admin sets it in Settings, under Credentials.", cred.name, quote(p.Name))
		}
	}
	if p.Settings.Repositories == nil {
		return
	}
	var have []string
	if c.s.Settings != nil {
		for _, r := range c.s.Settings.Repositories {
			have = append(have, r.Name)
		}
	}
	for _, name := range *p.Settings.Repositories {
		if !slices.Contains(have, name) {
			c.onProcess(problemWarning, "repository", p, "%s works on the repository %s, which the flow doesn't have, so it gets no checkout of it: add it in the flow's settings, or pick its repositories again.", quote(p.Name), quote(name))
		}
	}
}

// An object a process takes that nothing generates exists from the start,
// but holds nothing: the engine gives it to none of its processes. Only a
// run over the API, or for a procedure the flow running it, gives what
// the top board's processes take.
func (c *problemCheck) objects() {
	reached, _ := c.reach(false)
	for _, o := range c.s.Objects {
		if o.Source != nil && !c.f.sources[*o.Source] {
			c.onObject(problemWarning, "copy", o, "The struct or procedure %s was copied from is gone, so it no longer follows it and keeps what it had.", quote(o.Name))
		}
		takers := c.takers[o.ID]
		if o.Human || o.Owner != nil || c.generated[o.ID] || len(takers) == 0 {
			continue
		}
		if o.Parent == nil && c.f.module {
			continue
		}
		names := make([]string, len(takers))
		for i, t := range takers {
			names[i] = c.procs[t].Name
		}
		who := quotedList(names)
		switch {
		case o.Parent != nil:
			c.onObject(problemWarning, "generated", o, "Nothing generates %s, so %s never gets it: have a process generate it, or a person fill it in.", quote(o.Name), who)
		case !slices.ContainsFunc(takers, func(t int64) bool { return reached[t] }):
			c.onObject(problemWarning, "generated", o, "Nothing generates %s, so a run started with Run alone or a schedule never runs %s; only a run given %s, over the API or with Start with inputs in Run's menu, does. Have a person fill it in first, or a process fetch it.",
				quote(o.Name), who, quote(o.Name))
		default:
			c.onObject(problemWarning, "generated", o, "Nothing generates %s, so a run started with Run alone or a schedule never gives it to %s; only a run over the API, or started with inputs from Run's menu, is given it. Have a person fill it in first, or a process fetch it.",
				quote(o.Name), who)
		}
	}
}

// What keeps the flow from running as the behaviour of a struct it is, as a
// behaviour changes nothing here (see behaviours.go): it yields what is
// stored or shared, picks or follows a record, or has no one copy of the
// struct to hand the record to. While the behaviour is on, the flow
// publishes no version with it, so it is an error, which Run refuses too:
// the flow is a behaviour or it changes things, until the behaviour is
// turned off.
func (c *problemCheck) behaviours() {
	stores := slices.Sorted(maps.Keys(c.f.behaviours))
	for _, store := range stores {
		name := c.f.behaviours[store]
		for _, p := range behaviourProblems(c.s, store, name) {
			c.add(problemError, "behaviour", p.process, p.object, "%s Run and Publish refuse it while the behaviour is on; turning it off in the panel of %s lets them.", p.msg, quote(name))
		}
	}
}

// What is wrong with the objects picking a record each run works on (see
// picks.go): one that can't pick, or a state it has no record in, takes
// none, so what takes it never runs; a process generating it without
// taking it would write over the record blind; a query of it reads the
// store, not the run's record.
func (c *problemCheck) picked() {
	for _, o := range c.s.Objects {
		if o.Pick == nil {
			continue
		}
		switch {
		case o.Store == nil:
			c.onObject(problemError, "pick", o, "%s picks a record for each run, but isn't shared, so runs take none: share its struct again, or stop it picking.", quote(o.Name))
			continue
		case c.f.module:
			c.onObject(problemError, "pick", o, "%s picks a record for each run, but a procedure's runs are given what they take: stop it picking.", quote(o.Name))
			continue
		case !picksRecord(o):
			c.onObject(problemError, "pick", o, "%s picks a record for each run, but only an object on the top board that isn't a list picks one: stop it picking.", quote(o.Name))
			continue
		}
		for _, name := range o.Pick.states() {
			if !slices.ContainsFunc(c.s.States, func(st objectState) bool { return st.Object == o.ID && st.Name == name }) {
				c.onObject(problemError, "pick", o, "%s picks a record in %s, but has no such state, so no run has one to work on in it.", quote(o.Name), quote(name))
			}
		}
		for _, p := range c.s.Processes {
			var takes, queries, yields bool
			for _, l := range c.links[p.ID] {
				if l.Object != o.ID {
					continue
				}
				switch {
				case l.Direction == directionOutput:
					yields = true
				case l.Query != nil:
					queries = true
				default:
					takes = true
				}
			}
			if queries {
				c.onProcess(problemWarning, "pick-query", p, "%s queries %s, which reads the stored records rather than the one each run works on: link %s to it plainly to take the run's record, or query another copy of the struct to look records up.",
					quote(p.Name), quote(o.Name), quote(o.Name))
			}
			if yields && !takes && !queries {
				c.onProcess(problemError, "pick-change", p, "%s generates %s without taking it, but each run works on one %s record: link %s to it so it sees what it changes, or generate another copy of the struct to add new records.",
					quote(p.Name), quote(o.Name), quote(o.Name), quote(o.Name))
			}
		}
	}
}

// A process no run gets to: not the start, nor a process connected to it
// or generating what it takes, nor what an API run or a flow running the
// procedure gives. Without a start, the start's error says it all.
func (c *problemCheck) unreached() {
	if !c.started() && !c.f.module {
		return
	}
	reached, given := c.reach(true)
	for _, p := range c.s.Processes {
		if !reached[p.ID] && !given[p.ID] {
			c.onProcess(problemWarning, "unreached", p, "Nothing leads to %s: the start doesn't, nor does any connection, and nothing generates what it waits for, so no run gets to it.", quote(p.Name))
		}
	}
}

// The processes a run gets to from the top board's start, as the engine
// walks it: along connections, but a human's next ones, and to the
// processes taking what those reached generate or decide on, a flow
// process leading to its board's start and the processes there taking
// what it takes. With inputs, also those a run gets to from what it is
// given: the top board's objects its processes take and nothing
// generates, given apart.
func (c *problemCheck) reach(inputs bool) (reached, given map[int64]bool) {
	walk := func(seeds []int64) map[int64]bool {
		seen := map[int64]bool{}
		for queue := seeds; len(queue) > 0; {
			id := queue[0]
			queue = queue[1:]
			p, ok := c.procs[id]
			if !ok || seen[id] {
				continue
			}
			seen[id] = true
			for _, cn := range c.out[id] {
				if cn.Kind == connectionFailure || p.Kind != kindHuman {
					queue = append(queue, cn.Target)
				}
			}
			for _, l := range c.links[id] {
				if l.Direction == directionOutput {
					queue = append(queue, c.takers[l.Object]...)
				}
			}
			if p.Kind == kindFlow {
				queue = append(queue, c.innerStarts(id)...)
				for _, l := range c.links[id] {
					if l.Direction != directionInput {
						continue
					}
					for _, t := range c.takers[l.Object] {
						if pr := c.procs[t]; pr.Parent != nil && *pr.Parent == id {
							queue = append(queue, t)
						}
					}
				}
			}
		}
		return seen
	}
	var seeds []int64
	if c.started() {
		seeds = append(seeds, c.topStarts()...)
		// What takes a record the run took starts with it.
		for _, o := range c.s.Objects {
			if holdsRecord(o, c.s.Objects) && !c.f.module {
				for _, t := range c.takers[o.ID] {
					if c.procs[t].Parent == nil {
						seeds = append(seeds, t)
					}
				}
			}
		}
	}
	reached = walk(seeds)
	given = map[int64]bool{}
	if inputs {
		var from []int64
		for _, o := range c.s.Objects {
			if o.Parent == nil && o.Owner == nil && !o.Human && !c.generated[o.ID] {
				for _, t := range c.takers[o.ID] {
					if c.procs[t].Parent == nil {
						from = append(from, t)
					}
				}
			}
		}
		given = walk(from)
	}
	return reached, given
}

// Names in quotes, joined with "and".
func quotedList(names []string) string {
	q := make([]string, len(names))
	for i, n := range names {
		q[i] = quote(n)
	}
	if len(q) == 1 {
		return q[0]
	}
	return strings.Join(q[:len(q)-1], ", ") + " and " + q[len(q)-1]
}

// A number of seconds as the panel would say it, such as "2 days" or "90
// minutes".
func durationText(seconds int) string {
	for _, u := range []struct {
		name string
		size int
	}{{"day", 86400}, {"hour", 3600}, {"minute", 60}} {
		if seconds >= u.size && seconds%u.size == 0 {
			n := seconds / u.size
			if n == 1 {
				return "1 " + u.name
			}
			return strconv.Itoa(n) + " " + u.name + "s"
		}
	}
	if seconds == 1 {
		return "1 second"
	}
	return strconv.Itoa(seconds) + " seconds"
}

// The board's errors alone.
func problemErrors(ps []problem) []problem {
	var out []problem
	for _, p := range ps {
		if p.Level == problemError {
			out = append(out, p)
		}
	}
	return out
}

// Reads what the rules need to know of the app for the boards given, as
// whoever asks sees it: their MCP connections, and with withModel the
// default model, asking the worker when the settings keep none. What the
// boards name is read in the flow's project alone, so another project's
// procedure, source, MCP server, skill or credential is none (see
// board_projects.go), and the roles are the project's.
func loadProblemFacts(ctx context.Context, db *sql.DB, r *http.Request, workerURL string, flow int64, withModel bool, boards ...snapshot) (problemFacts, error) {
	f := problemFacts{signIn: requestUser(r) != nil, servers: map[int64]serverFacts{}, flows: map[int64]bool{}, trashed: map[int64]bool{}, skills: map[int64]pickFacts{},
		credentials: map[int64]pickFacts{}, lookup: map[int64]lookupFacts{}, roles: map[string]bool{}, sources: map[int64]bool{}, behaviours: map[int64]string{}}
	// The MCP servers, models and the worker's own configuration are the
	// flow's project's.
	var project int64
	if err := db.QueryRowContext(ctx, "SELECT module, project_id FROM flows WHERE id = ?", flow).Scan(&f.module, &project); err != nil {
		return f, err
	}
	inherits, err := inheritsInstance(ctx, db, project)
	if err != nil {
		return f, err
	}
	err = scanAll(ctx, db, "SELECT "+mcpServerColumns+" FROM mcp_servers WHERE project_id = ?", func(rows *sql.Rows) error {
		var s mcpServer
		err := scanMCPServer(rows, &s)
		f.servers[s.ID] = serverFacts{name: s.Name, auth: s.Auth, connector: s.Connector, connected: s.Connected}
		return err
	}, tokenOwner(r), project)
	if err != nil {
		return f, err
	}
	var flows, skills, credentials, sources, lookup []any
	for _, b := range boards {
		for _, p := range b.Processes {
			if p.Settings.Flow != nil {
				flows = append(flows, *p.Settings.Flow)
			}
			for _, id := range p.Settings.Skills {
				skills = append(skills, id)
			}
			for _, id := range p.Settings.Credentials {
				credentials = append(credentials, id)
			}
			for _, id := range p.Settings.Lookup {
				lookup = append(lookup, id)
			}
		}
		for _, o := range b.Objects {
			if o.Source != nil {
				sources = append(sources, *o.Source)
			}
		}
	}
	if len(flows) > 0 {
		err := scanAll(ctx, db, "SELECT id, deleted_at IS NOT NULL FROM flows WHERE project_id = ? AND id IN "+placeholders(len(flows)), func(rows *sql.Rows) error {
			var id int64
			var trashed bool
			err := rows.Scan(&id, &trashed)
			f.flows[id] = true
			f.trashed[id] = trashed
			return err
		}, append([]any{project}, flows...)...)
		if err != nil {
			return f, err
		}
	}
	// The structs whose behaviours run it, by their store, the struct's own
	// object; see behaviours.go.
	bs, err := flowBehaviours(ctx, db, flow)
	if err != nil {
		return f, err
	}
	for _, b := range bs {
		f.behaviours[b.store] = b.structName
	}
	if len(sources) > 0 {
		err := scanAll(ctx, db, "SELECT id FROM objects WHERE project_id = ? AND id IN "+placeholders(len(sources)), func(rows *sql.Rows) error {
			var id int64
			err := rows.Scan(&id)
			f.sources[id] = true
			return err
		}, append([]any{project}, sources...)...)
		if err != nil {
			return f, err
		}
	}
	if len(skills) > 0 {
		cond, args, err := flowSkills(ctx, db, flow)
		if err != nil {
			return f, err
		}
		err = scanAll(ctx, db, "SELECT s.id, s.name, "+cond+" FROM skills s WHERE s.kind = ? AND s.project_id = ? AND s.id IN "+placeholders(len(skills)), func(rows *sql.Rows) error {
			var id int64
			var p pickFacts
			err := rows.Scan(&id, &p.name, &p.usable)
			f.skills[id] = p
			return err
		}, append(append(args, kindSkill, project), skills...)...)
		if err != nil {
			return f, err
		}
	}
	if len(lookup) > 0 {
		cond, args, err := flowStructs(ctx, db, flow)
		if err != nil {
			return f, err
		}
		err = scanAll(ctx, db, "SELECT f.id, f.name, f.deleted_at IS NOT NULL, "+cond+`, EXISTS (SELECT 1 FROM objects o
				WHERE o.flow_id = f.id AND o.parent_id IS NULL AND o.owner_id IS NULL AND o.store_id = o.id)
			FROM flows f WHERE f.is_struct AND f.project_id = ? AND f.id IN `+placeholders(len(lookup)), func(rows *sql.Rows) error {
			var id int64
			var s lookupFacts
			err := rows.Scan(&id, &s.name, &s.trashed, &s.usable, &s.shared)
			f.lookup[id] = s
			return err
		}, append(append(args, project), lookup...)...)
		if err != nil {
			return f, err
		}
	}
	if len(credentials) > 0 {
		cond, args, err := flowCredentials(ctx, db, flow)
		if err != nil {
			return f, err
		}
		err = scanAll(ctx, db, "SELECT c.id, c.name, "+cond+", c.secret <> '' FROM credentials c WHERE c.project_id = ? AND c.id IN "+placeholders(len(credentials)), func(rows *sql.Rows) error {
			var id int64
			var p pickFacts
			err := rows.Scan(&id, &p.name, &p.usable, &p.secret)
			f.credentials[id] = p
			return err
		}, append(append(args, project), credentials...)...)
		if err != nil {
			return f, err
		}
	}
	if f.signIn {
		err := scanAll(ctx, db, "SELECT DISTINCT ur.name FROM user_roles ur JOIN users u ON u.id = ur.user_id WHERE u.removed_at IS NULL AND ur.project_id = ?", func(rows *sql.Rows) error {
			var name string
			err := rows.Scan(&name)
			f.roles[roleKey(name)] = true
			return err
		}, project)
		if err != nil {
			return f, err
		}
	}
	claude := withModel && runsClaude(boards)
	if withModel && (needsDefaultModel(boards) || claude) {
		if f.defaultModel, err = defaultModel(ctx, db, project); err != nil {
			return f, err
		}
		if claude {
			if f.claudeDefault, err = claudeDefaultModel(ctx, db, project); err != nil {
				return f, err
			}
		}
		f.modelKnown = true
		if f.defaultModel == "" || claude {
			// The worker's pi config may have a default, and the worker
			// says which coding agents it offers; not asked, nothing is
			// said of either.
			var models agentModels
			wctx, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			if callWorker(wctx, http.MethodGet, workerURL+"/models", nil, &models) == nil {
				if f.defaultModel == "" && inherits {
					f.defaultModel = models.Default
				}
				if claude {
					f.harnesses = offeredHarnesses(models.Harnesses)
					added, err := modelProviders(ctx, db, project)
					if err != nil {
						return f, err
					}
					f.claude = claudeProvidersOf(added, hostProvidersFor(wctx, inherits))
				}
			} else if f.defaultModel == "" && inherits {
				f.modelKnown = false
			}
		}
	}
	return f, nil
}

// Whether an agent process of the boards has no model of its own.
func needsDefaultModel(boards []snapshot) bool {
	for _, b := range boards {
		if slices.ContainsFunc(b.Processes, func(p process) bool { return p.Kind == kindAgent && p.Model == "" }) {
			return true
		}
	}
	return false
}

// Whether an agent process of the boards runs with Claude Code.
func runsClaude(boards []snapshot) bool {
	for _, b := range boards {
		if slices.ContainsFunc(b.Processes, func(p process) bool { return p.Kind == kindAgent && p.Settings.Harness == harnessClaude }) {
			return true
		}
	}
	return false
}

// The board as it is, and the version the flow published, if any.
func problemBoards(ctx context.Context, db *sql.DB, flow int64) (board snapshot, published *int64, publishedBoard *snapshot, err error) {
	err = inTx(ctx, db, func(tx *sql.Tx) error {
		var err error
		board, err = takeSnapshot(ctx, tx, flow)
		return err
	})
	if err != nil {
		return board, nil, nil, err
	}
	var body []byte
	err = db.QueryRowContext(ctx, `SELECT f.published_version_id, v.snapshot FROM flows f
		LEFT JOIN flow_versions v ON v.id = f.published_version_id WHERE f.id = ?`, flow).Scan(&published, &body)
	if err != nil || body == nil {
		return board, published, nil, err
	}
	var s snapshot
	if err := json.Unmarshal(body, &s); err != nil {
		return board, published, nil, err
	}
	return board, published, &s, nil
}

// What the problems route answers: the board's problems, and the version
// published's errors.
type flowProblems struct {
	Problems  []problem         `json:"problems"`
	Published *publishedProblem `json:"published"`
	// The behaviours turned on that run the flow, which its board says it
	// runs as; see behaviours.go.
	Behaviours []boardBehaviour `json:"behaviours"`
}

// A behaviour turned on running the flow, as its board says it runs as one:
// its struct, null when whoever asks doesn't see it, its name, and what
// fires it.
type boardBehaviour struct {
	Struct *int64   `json:"struct"`
	Name   string   `json:"name"`
	States []string `json:"states"`
	Fields []string `json:"fields"`
}

type publishedProblem struct {
	Version int64     `json:"version"`
	Errors  []problem `json:"errors"`
}

// Why a run of the board, or of the version published with published, is
// refused, listing its errors; "" when it isn't. A struct runs nothing,
// which its own refusal says.
func refuseRun(ctx context.Context, db *sql.DB, r *http.Request, flow int64, published bool) (string, error) {
	board, version, publishedBoard, err := problemBoards(ctx, db, flow)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	what := "The board"
	if published && publishedBoard != nil {
		board, what = *publishedBoard, fmt.Sprintf("Version %d, the one published,", *version)
	}
	facts, err := loadProblemFacts(ctx, db, r, "", flow, false, board)
	if err != nil {
		return "", err
	}
	errs := problemErrors(boardProblems(board, facts))
	if len(errs) == 0 {
		return "", nil
	}
	lines := []string{what + " can't run:"}
	for _, p := range errs {
		lines = append(lines, "- "+p.Message)
	}
	return strings.Join(lines, "\n"), nil
}

func registerProblemRoutes(mux *http.ServeMux, db *sql.DB, workerURL string) {
	// What is wrong with the flow's board as it is, and with the version
	// it published.
	mux.HandleFunc("GET /api/flows/{id}/problems", func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil {
			http.Error(w, "invalid id", http.StatusBadRequest)
			return
		}
		ctx := r.Context()
		board, version, publishedBoard, err := problemBoards(ctx, db, id)
		if errors.Is(err, sql.ErrNoRows) {
			http.Error(w, "flow not found", http.StatusNotFound)
			return
		}
		if err != nil {
			serverError(w, err)
			return
		}
		boards := []snapshot{board}
		if publishedBoard != nil {
			boards = append(boards, *publishedBoard)
		}
		facts, err := loadProblemFacts(ctx, db, r, workerURL, id, true, boards...)
		if err != nil {
			serverError(w, err)
			return
		}
		out := flowProblems{Problems: boardProblems(board, facts), Behaviours: []boardBehaviour{}}
		bs, err := flowBehaviours(ctx, db, id)
		if err != nil {
			serverError(w, err)
			return
		}
		for _, b := range bs {
			bb := boardBehaviour{Name: b.structName, States: b.states, Fields: b.fields}
			if access, err := flowAccess(ctx, db, requestUser(r), b.structID); err != nil {
				serverError(w, err)
				return
			} else if access != "" {
				bb.Struct = &b.structID
			}
			out.Behaviours = append(out.Behaviours, bb)
		}
		if publishedBoard != nil {
			out.Published = &publishedProblem{Version: *version, Errors: problemErrors(boardProblems(*publishedBoard, facts))}
			if out.Published.Errors == nil {
				out.Published.Errors = []problem{}
			}
		}
		writeJSON(w, http.StatusOK, out)
	})
}

// What is wrong with the objects following a reference (see references.go):
// one that can't follow, or follows what no picked record holds, gets no
// record, so what takes it never runs; a process generating it without
// taking it would write over the record blind. One following another
// shared struct's copy runs hold no record of, so a process waiting for it
// waits for one a process generates, though it goes with that copy to
// whatever takes the copy.
func (c *problemCheck) followed() {
	for _, o := range c.s.Objects {
		if o.Follows == nil {
			continue
		}
		if !followsRecord(o) || c.f.module {
			c.onObject(problemError, "follow", o, "%s follows a reference, but only a shared struct's copy on a job flow's top board that isn't a list or picking a record follows one: stop it following.", quote(o.Name))
			continue
		}
		var of *snapshotObject
		for i := range c.s.Objects {
			if c.s.Objects[i].ID == o.Follows.Object {
				of = &c.s.Objects[i]
			}
		}
		// A run follows the reference of the record it picked, or of what it
		// is given as it starts: an object on the top board no process
		// generates.
		// Or of another shared struct's copy, which it only goes with.
		givenOne := of != nil && givenHolder(*of)
		goesWith := of != nil && of.Store != nil && of.Pick == nil && of.Parent == nil && of.Owner == nil && !of.Many
		if of == nil || !(picksRecord(*of) || givenOne || goesWith) {
			c.onObject(problemError, "follow", o, "%s follows a reference of an object holding no one record, so it has none to follow: follow a shared struct's copy, or an object runs start with.", quote(o.Name))
			continue
		}
		if givenOne && c.generated[of.ID] {
			c.onObject(problemError, "follow", o, "%s follows %s's %s, but a process generates %s, and a run follows only what it starts with: give %s to runs as they start (Run with inputs, the API, a webhook) rather than generating it.",
				quote(o.Name), quote(of.Name), quote(o.Follows.Attribute), quote(of.Name), quote(of.Name))
			continue
		}
		if !slices.ContainsFunc(c.s.Attributes, func(a attribute) bool {
			return a.Object == of.ID && a.Name == o.Follows.Attribute && a.Ref != nil && *a.Ref == *o.Store
		}) {
			c.onObject(problemError, "follow", o, "%s follows %s's %s, which doesn't refer to %s's records: make it a reference to them in its struct, or follow another.",
				quote(o.Name), quote(of.Name), quote(o.Follows.Attribute), quote(o.Name))
			continue
		}
		if goesWith {
			// A process taking it plainly waits for one another process
			// generates; one changing what it takes generates none for
			// itself.
			for _, p := range c.s.Processes {
				if !slices.ContainsFunc(c.links[p.ID], func(l snapshotLink) bool {
					return l.Object == o.ID && l.Direction == directionInput && l.Query == nil
				}) || c.generatedElsewhere(o.ID, p.ID) {
					continue
				}
				if slices.ContainsFunc(c.links[p.ID], func(l snapshotLink) bool { return l.Object == of.ID && l.Direction == directionInput }) {
					c.onProcess(problemWarning, "follow-wait", p, "%s waits for %s, which runs don't hold, as %s picks no record: %s goes with %s, which %s takes, so it needn't take %s.",
						quote(p.Name), quote(o.Name), quote(of.Name), quote(o.Name), quote(of.Name), quote(p.Name), quote(o.Name))
					continue
				}
				c.onProcess(problemWarning, "follow-wait", p, "%s waits for %s, which runs don't hold, as %s picks no record: %s goes with %s to whatever takes %s, so have %s take %s instead.",
					quote(p.Name), quote(o.Name), quote(of.Name), quote(o.Name), quote(of.Name), quote(of.Name), quote(p.Name), quote(of.Name))
			}
			continue
		}
		for _, p := range c.s.Processes {
			var takes, queries, yields bool
			for _, l := range c.links[p.ID] {
				if l.Object != o.ID {
					continue
				}
				switch {
				case l.Direction == directionOutput:
					yields = true
				case l.Query != nil:
					queries = true
				default:
					takes = true
				}
			}
			if yields && !takes && !queries {
				c.onProcess(problemError, "follow-change", p, "%s generates %s without taking it, but each run follows one %s record: link %s to it so it sees what it changes.",
					quote(p.Name), quote(o.Name), quote(o.Name), quote(o.Name))
			}
		}
	}
}

// Whether runs may hold a generated object as they start: one picking or
// following a record does, and a shared struct's copy does in a run a
// person or a task board started on one of its records, which needs the
// flow to query its store (record_runs.go). Any other is had only once a
// process generates it, after the branch is named.
func (c *problemCheck) heldAtStart(o snapshotObject) bool {
	if o.Pick != nil || followsAtStart(o, c.s.Objects) {
		return true
	}
	if o.Store == nil {
		return false
	}
	for _, ls := range c.links {
		for _, l := range ls {
			if l.Query == nil || l.Query.lookup() {
				continue
			}
			for _, q := range c.s.Objects {
				if q.ID == l.Object && q.Store != nil && *q.Store == *o.Store {
					return true
				}
			}
		}
	}
	return false
}

// Whether a process other than the one given generates the object, as
// generatesOutput tells.
func (c *problemCheck) generatedElsewhere(o, except int64) bool {
	for _, q := range c.s.Processes {
		if q.ID == except {
			continue
		}
		for _, l := range c.links[q.ID] {
			if l.Object != o || l.Direction != directionOutput {
				continue
			}
			states := c.linkStates[l.ID]
			if generatesOutput(q.Kind, l.State != 0 || len(states) > 0, len(states) > 0, c.takes(q.ID, o)) {
				return true
			}
		}
	}
	return false
}

// Whether a run a person or a task board starts on a record holds the
// object, following a reference of another shared struct's copy, as it
// starts: that copy is held so, and the record goes with it as the branch
// is named (withStartRecord).
func (c *problemCheck) followedAtStart(o snapshotObject) bool {
	i := slices.IndexFunc(c.s.Objects, func(of snapshotObject) bool { return of.ID == o.Follows.Object })
	return i >= 0 && c.heldAtStart(c.s.Objects[i])
}

// The flow's rule naming its runs' branches after what they work on (see
// branch_names.go): each value must be one runs hold as they start, else
// they work on branches of their own: one a process generates is held
// at the start only as heldAtStart has it.
func (c *problemCheck) branchRule() {
	if c.s.Settings == nil || c.s.Settings.Branch == "" || len(c.s.Settings.Repositories) == 0 {
		return
	}
	rule := c.s.Settings.Branch
	parts, err := parseBranchRule(rule)
	if err != nil {
		return
	}
	for _, p := range parts {
		if p.object == "" {
			continue
		}
		o, a := ruleObject(c.s, p)
		switch {
		case o == nil:
			c.add(problemWarning, "branch", nil, nil, "The branch %s names %s, which isn't an object on the top board, so runs work on branches of their own: fix it in the flow settings.",
				rule, quote(p.object))
		case p.attribute != "" && a == nil:
			c.onObject(problemWarning, "branch", *o, "The branch %s names %s's %s, which it doesn't have, so runs work on branches of their own: fix it in the flow settings.",
				rule, quote(o.Name), quote(p.attribute))
		case o.Many:
			c.onObject(problemWarning, "branch", *o, "The branch %s names %s, a list, which holds no one value to name it after, so runs work on branches of their own: name an object holding one.",
				rule, quote(o.Name))
		case followsRecord(*o) && !followsAtStart(*o, c.s.Objects) && !c.followedAtStart(*o):
			c.onObject(problemWarning, "branch", *o, "The branch %s names %s, which runs don't hold as they start, as it only goes with the record it follows a reference of to the steps taking that, so runs work on branches of their own: name an object runs start with instead, such as the record they pick.",
				rule, quote(o.Name))
		case c.generated[o.ID] && !c.heldAtStart(*o):
			c.onObject(problemWarning, "branch", *o, "The branch %s names %s, which a process generates, but a run's branch is named from what it starts with, so runs work on branches of their own: name an object runs start with instead, such as the record they pick, or give %s to runs as they start (Run with inputs, the API, a webhook).",
				rule, quote(o.Name), quote(o.Name))
		}
	}
}
