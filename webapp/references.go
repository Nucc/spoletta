package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

// Records of one shared struct can refer to another's: a pull request names
// the ticket it is for. A struct's attribute refers to another shared
// struct's records (object_attributes.ref_id, that struct's object), holding
// the unique value of the one it means, such as the ticket's key, so what
// agents, scripts, setup files and searches already say of a record says it
// here too. A write naming a record the store doesn't hold is refused: a
// step writing it fails, a person's edit is turned away; a value left empty
// refers to nothing.
//
// An object on a job flow's top board, a copy of the struct referred to, can
// follow such a reference from an object picking a record (objects.follows),
// standing for the record the picked one names: "the ticket of the pull
// request this run works on". As the run starts and takes the picked record
// (see picks.go) it follows the reference and takes the record it names too,
// recorded in taken_records marked followed, so every process linked to the
// object gets that record, a process taking and generating it writes it by
// id, failing if someone else moved or deleted it meanwhile, and a run taken
// over or re-run has it as it had. A followed record isn't held: several
// runs may follow one ticket at once, each pull request's, and the conflict
// check stops one undoing another; no pick passes it by, and a task board
// doesn't count the run as going on it.
//
// The line may also lead from another shared struct's copy, one a process
// reads however it comes by its record, such as by a query. Runs then hold
// no ticket of their own; the line only says which objects go together.
//
// Related objects go together: a step taking an object gets what relates
// to it through such a line too, as an input of its own whose role is
// related, though its process isn't linked to it (related). Taking the Pull
// Request, it gets the Ticket its ticket names; taking the Ticket, the Pull
// Request naming it. Each as the run holds it, where it holds the record
// from its start or holds the object holding the reference, else read from
// the store: the records what the step takes names, or those naming it.
// Only one step away along a line, and nothing the step takes already.
//
// The other way round, a record's dialog lists the records referring to it
// (GET /api/structs/{id}/records/{record}/references), and its struct's
// Records page the latest of them in a column for each struct and
// attribute referring to it (referringColumns), read from their content,
// so a reference written before its record was there counts once it is.

// The reference an object follows: Attribute of Object's record, Object
// another object on the same board holding one record.
type objectFollow struct {
	Object    int64  `json:"object" yaml:"-"`
	Attribute string `json:"attribute" yaml:"attribute"`
}

// The follow as stored: null for none.
func storedFollow(f *objectFollow) any {
	if f == nil {
		return nil
	}
	b, _ := json.Marshal(f)
	return string(b)
}

// A stored follow; nil for none.
func followOf(stored []byte) (*objectFollow, error) {
	if len(stored) == 0 {
		return nil, nil
	}
	var f objectFollow
	return &f, json.Unmarshal(stored, &f)
}

// Whether the object stands for the record a reference names: a shared
// struct's copy following one.
func followsRecord(o snapshotObject) bool {
	return o.Follows != nil && o.Pick == nil && o.Store != nil && o.Parent == nil && o.Owner == nil && !o.Many
}

// Whether a run takes a record for the object as it starts by following a
// reference: of the record it picks, or of what it is given as it starts.
// One following another shared struct's copy is held by no run, and only
// goes with that copy to the steps taking it.
func followsAtStart(o snapshotObject, objects []snapshotObject) bool {
	if !followsRecord(o) {
		return false
	}
	i := slices.IndexFunc(objects, func(of snapshotObject) bool { return of.ID == o.Follows.Object })
	return i >= 0 && (picksRecord(objects[i]) || givenHolder(objects[i]))
}

// Whether the object is one a run is given as it starts that another may
// follow a reference of: a plain object on the top board, neither a person
// nor a list.
func givenHolder(of snapshotObject) bool {
	return of.Store == nil && of.Parent == nil && of.Owner == nil && !of.Human && !of.Many
}

// Whether a run holds a record for the object from its start, picked or
// followed.
func holdsRecord(o snapshotObject, objects []snapshotObject) bool {
	return picksRecord(o) || followsAtStart(o, objects)
}

// What's wrong with an attribute referring to ref's records, if anything:
// ref must be a shared struct's object, and a reference isn't the record's
// own key.
func checkRef(ctx context.Context, db querier, u *user, ref *int64, unique bool) (string, error) {
	if ref == nil {
		return "", nil
	}
	if unique {
		return "an attribute referring to records can't be unique too", nil
	}
	var shared sql.NullBool
	var flow int64
	err := db.QueryRowContext(ctx, `SELECT o.store_id = o.id, f.id FROM objects o JOIN flows f ON f.id = o.flow_id
		WHERE o.id = ? AND f.is_struct AND f.deleted_at IS NULL AND o.parent_id IS NULL AND o.owner_id IS NULL`, *ref).Scan(&shared, &flow)
	if errors.Is(err, sql.ErrNoRows) {
		return "an attribute refers to the records of a struct", nil
	}
	if err != nil {
		return "", err
	}
	// A struct the person doesn't see is none to them.
	if access, err := flowAccess(ctx, db, u, flow); err != nil || access == "" {
		if err != nil {
			return "", err
		}
		return "an attribute refers to the records of a struct", nil
	}
	if !shared.Bool {
		return "the struct isn't shared, so it keeps no records to refer to", nil
	}
	return "", nil
}

// The attribute of a struct's object called name, if it is one referring to
// records: its id and the struct's object referred to.
func refAttribute(ctx context.Context, db querier, object int64, name string) (int64, int64, error) {
	var id int64
	var ref sql.NullInt64
	err := db.QueryRowContext(ctx, "SELECT id, ref_id FROM object_attributes WHERE object_id = ? AND name = ?", object, name).Scan(&id, &ref)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, 0, nil
	}
	return id, ref.Int64, err
}

// What's wrong with the object following f, if anything: a shared struct's
// copy on a job flow's top board follows a reference to its struct, held by
// another object on that board holding one record: a shared struct's copy,
// picking it or not, or an object runs are given.
func checkFollow(ctx context.Context, db querier, object int64, f *objectFollow) (string, error) {
	if f == nil {
		return "", nil
	}
	if strings.TrimSpace(f.Attribute) == "" {
		return "name the attribute holding the reference", nil
	}
	var flow int64
	var store, pick sql.NullInt64
	var top, many, structOrModule, picks bool
	err := db.QueryRowContext(ctx, `SELECT o.flow_id, o.store_id, o.parent_id IS NULL AND o.owner_id IS NULL, o.many, f.is_struct OR f.module, o.pick IS NOT NULL
		FROM objects o JOIN flows f ON f.id = o.flow_id WHERE o.id = ?`, object).Scan(&flow, &store, &top, &many, &structOrModule, &picks)
	if errors.Is(err, sql.ErrNoRows) {
		return "object not found", nil
	}
	if err != nil {
		return "", err
	}
	switch {
	case !store.Valid:
		return "only a shared struct's object follows a reference", nil
	case structOrModule:
		return "only a job flow's object follows a reference; a procedure's runs are given what they take", nil
	case !top:
		return "only an object on the flow's top board follows a reference", nil
	case many:
		return "a list follows no reference; it names one record", nil
	case picks:
		return "an object picking a record follows no reference too; stop it picking first", nil
	case f.Object == object:
		return "an object follows a reference another object holds", nil
	}
	var ofFlow int64
	var ofTop, ofMany, ofPlain bool
	err = db.QueryRowContext(ctx, `SELECT flow_id, parent_id IS NULL AND owner_id IS NULL, many, store_id,
		store_id IS NULL AND NOT human AND NOT many FROM objects WHERE id = ?`, f.Object).
		Scan(&ofFlow, &ofTop, &ofMany, &pick, &ofPlain)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && ofFlow != flow) {
		return "the object holding the reference isn't on the flow's board", nil
	}
	if err != nil {
		return "", err
	}
	// The reference is an attribute of the shared record's struct, or of
	// the object a run is given itself.
	holder := f.Object
	switch {
	case ofTop && pick.Valid && !ofMany:
		holder = pick.Int64
	case ofTop && ofPlain:
	default:
		return "follow a reference of another object on the top board holding one record: a shared struct's copy, or an object runs are given as they start", nil
	}
	_, ref, err := refAttribute(ctx, db, holder, f.Attribute)
	if err != nil {
		return "", err
	}
	if ref != store.Int64 {
		return fmt.Sprintf("the object holding it has no attribute %s referring to this struct's records", quote(f.Attribute)), nil
	}
	return "", nil
}

// The sentence saying which record the object stands for, such as Ticket is
// the Jira Ticket record that Pull Request's ticket names.
func followPhrase(object, of string, f *objectFollow) string {
	return fmt.Sprintf("%s is the record that %s's %s names.", object, of, f.Attribute)
}

// The value a record's field holds as a reference, "" for none.
func refValue(content, field string) string {
	fields, err := jsonObject(content)
	if err != nil {
		return ""
	}
	raw, ok := fields[field]
	if !ok {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return strings.TrimSpace(s)
	}
	var n json.Number
	if json.Unmarshal(raw, &n) == nil {
		return n.String()
	}
	return ""
}

// The values a record's field holds as references: one, or each of a list
// of them, such as the tickets a pull request closes; empty ones left out.
func refValues(content, field string) []string {
	fields, err := jsonObject(content)
	if err != nil {
		return nil
	}
	raw, ok := fields[field]
	if !ok {
		return nil
	}
	var list []json.RawMessage
	if json.Unmarshal(raw, &list) != nil {
		list = []json.RawMessage{raw}
	}
	var out []string
	for _, item := range list {
		one, _ := json.Marshal(map[string]json.RawMessage{"v": item})
		if v := refValue(string(one), "v"); v != "" && !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out
}

// What an attribute referring to records holds as handed in, with a JSON
// array of values written as a string made the array it spells out. Such
// an attribute has no type, so an agent's tool can't say it takes an array
// rather than a string, and models told it holds one value "or a JSON array
// of them for several" have handed in "[\"https://…/pull/7\"]", which as
// one value names no record, so the step's write was refused (danglingIn).
// Anything else, a string holding one value among them, is as handed in.
func unquotedRefs(v json.RawMessage) json.RawMessage {
	var s string
	if json.Unmarshal(v, &s) != nil {
		return v
	}
	s = strings.TrimSpace(s)
	items, err := jsonArray(s)
	if err != nil {
		return v
	}
	for _, item := range items {
		if _, ok := jsonNumber(item); !ok && (item[0] != '"' || json.Unmarshal(item, new(string)) != nil) {
			return v
		}
	}
	return json.RawMessage(indentJSON(s))
}

// The record of store a reference names: the one holding value as one of
// its unique values; 0 if none does.
func referredRecord(ctx context.Context, db rowQuerier, store int64, value string, lock bool) (int64, error) {
	attrs, err := uniqueAttributes(ctx, db, store)
	if err != nil {
		return 0, err
	}
	raw, _ := json.Marshal(value)
	hash, ok := keyOf(raw)
	if !ok {
		return 0, nil
	}
	q := "SELECT k.record_id FROM shared_keys k JOIN shared_records sr ON sr.id = k.record_id AND sr.deleted_at IS NULL WHERE k.object_id = ? AND k.attribute_id = ? AND k.value_hash = ?"
	if lock {
		q += " FOR UPDATE"
	}
	for _, a := range attrs {
		var record int64
		err := db.QueryRowContext(ctx, q, store, a.ID, hash).Scan(&record)
		if err == nil {
			return record, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return 0, err
		}
	}
	// A number written as one names the record holding it as a number.
	if _, err := strconv.ParseFloat(value, 64); err == nil {
		if hash, ok := keyOf(json.RawMessage(value)); ok {
			for _, a := range attrs {
				var record int64
				err := db.QueryRowContext(ctx, q, store, a.ID, hash).Scan(&record)
				if err == nil {
					return record, nil
				}
				if !errors.Is(err, sql.ErrNoRows) {
					return 0, err
				}
			}
		}
	}
	return 0, nil
}

// The attributes of a store referring to records, each with the store it
// refers to.
type refField struct {
	name  string
	store int64
}

func refFields(ctx context.Context, db rowQuerier, store int64) ([]refField, error) {
	var fields []refField
	err := scanAll(ctx, db, "SELECT name, ref_id FROM object_attributes WHERE object_id = ? AND ref_id IS NOT NULL ORDER BY id", func(rows *sql.Rows) error {
		var f refField
		err := rows.Scan(&f.name, &f.store)
		fields = append(fields, f)
		return err
	}, store)
	return fields, err
}

// Why content can't be written to store in project, if a reference it holds
// names no record: "" when each names one or is empty.
func danglingRefs(ctx context.Context, db rowQuerier, project, store int64, content string) (string, error) {
	fields, err := refFields(ctx, db, store)
	if err != nil || len(fields) == 0 {
		return "", err
	}
	return danglingIn(ctx, db, project, fields, content)
}

// The attributes of an object on the board, not a shared struct's, that
// refer to records, such as the key of the ticket a run is given.
func boardRefFields(s snapshot, object int64) []refField {
	var fields []refField
	for _, a := range s.Attributes {
		if a.Object == object && a.Ref != nil {
			fields = append(fields, refField{name: a.Name, store: *a.Ref})
		}
	}
	return fields
}

// Why what the object holds in project, one value or each of a list, can't
// be: a reference in it names no record; "" when each names one or is
// empty.
func danglingValue(ctx context.Context, db rowQuerier, project int64, fields []refField, content string) (string, error) {
	if len(fields) == 0 {
		return "", nil
	}
	for _, item := range itemsOf(stripFence(content)) {
		if msg, err := danglingIn(ctx, db, project, fields, item); err != nil || msg != "" {
			return msg, err
		}
	}
	return "", nil
}

// What an object holds, one by one: each item of a list, or the one value.
func itemsOf(content string) []string {
	raw, err := jsonArray(content)
	if err != nil {
		return []string{content}
	}
	items := make([]string, len(raw))
	for i, r := range raw {
		items[i] = string(r)
	}
	return items
}

// A reference naming no record: the attribute holding it, the value it
// names and the name of the struct no record of holds it. With no value,
// the attribute refers to another project's struct, whose records nothing
// here reaches.
type dangling struct {
	field refField
	value string
	of    string
}

func (d dangling) String() string {
	if d.value == "" {
		return fmt.Sprintf("%s refers to the records of another project's struct, which this project can't reach", d.field.name)
	}
	return fmt.Sprintf("%s names %s, but no %s record holds it", d.field.name, quote(d.value), quote(d.of))
}

// The first reference among fields that content holds in project naming no
// record; nil when each names one or is empty.
func firstDangling(ctx context.Context, db rowQuerier, project int64, fields []refField, content string) (*dangling, error) {
	for _, f := range fields {
		values := refValues(content, f.name)
		if len(values) == 0 {
			continue
		}
		if of, err := objectProject(ctx, db, f.store); err != nil {
			return nil, err
		} else if of != 0 && of != project {
			return &dangling{field: f}, nil
		}
		for _, v := range values {
			record, err := referredRecord(ctx, db, f.store, v, false)
			if err != nil {
				return nil, err
			}
			if record == 0 {
				var name string
				if err := db.QueryRowContext(ctx, "SELECT name FROM objects WHERE id = ?", f.store).Scan(&name); err != nil && !errors.Is(err, sql.ErrNoRows) {
					return nil, err
				}
				return &dangling{field: f, value: v, of: name}, nil
			}
		}
	}
	return nil, nil
}

// Why content can't be held in project, if a reference among fields names
// no record, or refers to another project's struct, whose records nothing
// here reaches.
func danglingIn(ctx context.Context, db rowQuerier, project int64, fields []refField, content string) (string, error) {
	d, err := firstDangling(ctx, db, project, fields, content)
	if d == nil || err != nil {
		return "", err
	}
	return d.String(), nil
}

// A *recordConflict failing the step of a run in project writing content to
// store if a reference it holds, or an item of it does, names no record.
func refusedRefs(ctx context.Context, db rowQuerier, project, store int64, content string) error {
	for _, item := range itemsOf(content) {
		msg, err := danglingRefs(ctx, db, project, store, item)
		if err != nil {
			return err
		}
		if msg != "" {
			return &recordConflict{"The step's records weren't written: " + msg + "."}
		}
	}
	return nil
}

// A *recordConflict failing the step if what it generated of an object on
// the board, not a shared struct's, holds a reference naming no record.
func refusedOutputs(ctx context.Context, tx *sql.Tx, b *runBoard, stepID int64) error {
	type out struct {
		object  int64
		content string
	}
	var outs []out
	err := scanAll(ctx, tx, "SELECT object_ref, content FROM run_objects WHERE step_id = ? ORDER BY id", func(rows *sql.Rows) error {
		var o out
		err := rows.Scan(&o.object, &o.content)
		outs = append(outs, o)
		return err
	}, stepID)
	if err != nil {
		return err
	}
	for _, o := range outs {
		if b.store(o.object) != 0 {
			continue
		}
		msg, err := danglingValue(ctx, tx, b.project, boardRefFields(b.snapshot, o.object), o.content)
		if err != nil {
			return err
		}
		if msg != "" {
			return &recordConflict{fmt.Sprintf("The step's %s wasn't kept: %s.", quote(b.objects[o.object].Name), msg)}
		}
	}
	return nil
}

// Why what an agent handed in, objects by id, would be refused once its
// step is done, as finishStep refuses a reference naming no record
// (refusedOutputs, and refusedRefs for a shared struct's records), said
// while the agent can still fix it in its session (followContract): its
// tool can't tell which values name records, and models have handed in the
// whole record, owner/repo#7 for a url, or the other keys of the object
// written into the reference as JSON, after which the step failed and its
// work was lost. It names the object and the key as the prompt does, cuts a
// long value short, and says again what the reference holds, with the value
// of the record the step was given (describeRefs). "" when each reference
// names a record, or the run keeps nothing its steps generate, a trial's or
// a behaviour's, where finishStep checks none; a struct of another project,
// or one gone, is finishStep's to refuse or leave, as no answer of the
// agent's changes that.
func (c *outputContract) unkept(ctx context.Context, db rowQuerier, b *runBoard, runID int64, objects map[int64]string) (string, error) {
	var trial bool
	if err := db.QueryRowContext(ctx, "SELECT trial_of IS NOT NULL FROM runs WHERE id = ?", runID).Scan(&trial); err != nil || trial {
		return "", err
	}
	if quiet, err := behaviourRun(ctx, db, runID); err != nil || quiet {
		return "", err
	}
	objectKeys := toolKeys(len(c.shaped), func(i int) string { return c.shaped[i].name })
	for i, o := range c.shaped {
		content, ok := objects[o.id]
		if !ok {
			continue
		}
		fields := boardRefFields(b.snapshot, o.id)
		if store := b.store(o.id); store != 0 {
			project, err := objectProject(ctx, db, store)
			if err != nil {
				return "", err
			}
			if project != b.project {
				continue
			}
			if fields, err = refFields(ctx, db, store); err != nil {
				return "", err
			}
		}
		if len(fields) == 0 {
			continue
		}
		for n, item := range itemsOf(stripFence(content)) {
			d, err := firstDangling(ctx, db, b.project, fields, item)
			if err != nil {
				return "", err
			}
			if d == nil || d.value == "" {
				continue
			}
			// One object alone is the arguments themselves, under no key.
			where := quote(o.name)
			if len(c.shaped) > 1 {
				where = keyFor(o.name, objectKeys[i])
			}
			if o.many {
				where = fmt.Sprintf("item %d of %s", n+1, where)
			}
			key := quote(d.field.name)
			keys := toolKeys(len(o.fields), func(i int) string { return o.fields[i].name })
			if k := slices.IndexFunc(o.fields, func(f field) bool { return f.name == d.field.name }); k >= 0 {
				key = keyFor(d.field.name, keys[k])
			}
			msg := fmt.Sprintf("in %s, %s names %s, but no %s record holds it", where, key, quote(cutShort(d.value, 200)), quote(d.of))
			if w := c.refs[d.field.store]; w != "" {
				msg += ". " + key + " " + strings.ToLower(w[:1]) + strings.TrimSuffix(w[1:], ".")
			}
			return msg, nil
		}
	}
	return "", nil
}

// Tells an agent what each attribute it hands in referring to records
// holds, which its name and definition may not say: models given a pull
// request whose url is its key, and asked for a review's pull_request, wrote
// owner/repo#16599 or the whole pull request, and the step's write was
// refused (danglingIn). Each is told the struct it names a record of and the
// unique attribute it names it by, and for each record of that struct the
// step was given on its own, not as a query's list, the value it holds
// there, which the agent can copy. A struct of another project, which
// nothing here reaches, isn't described: the write is refused anyway.
func (c *outputContract) describeRefs(ctx context.Context, db rowQuerier, b *runBoard, inputs []runInput) error {
	if c == nil {
		return nil
	}
	var stores []int64
	var collect func([]field)
	collect = func(fs []field) {
		for _, f := range fs {
			if f.ref != 0 && !slices.Contains(stores, f.ref) {
				stores = append(stores, f.ref)
			}
			collect(f.fields)
		}
	}
	for _, o := range c.shaped {
		collect(o.fields)
	}
	for _, store := range stores {
		w, err := refWords(ctx, db, b, store, inputs)
		if err != nil {
			return err
		}
		if w == "" {
			continue
		}
		if c.refs == nil {
			c.refs = map[int64]string{}
		}
		c.refs[store] = w
	}
	return nil
}

// What an attribute referring to store's records holds, as an agent is told
// it: Names a "Pull Request" record by its "url": that value alone, ... The
// "Pull Request" you were given holds "https://…" as its "url". Empty for a
// struct gone, or of another project than the board's run.
func refWords(ctx context.Context, db rowQuerier, b *runBoard, store int64, inputs []runInput) (string, error) {
	var name string
	var project int64
	err := db.QueryRowContext(ctx, "SELECT name, project_id FROM objects WHERE id = ?", store).Scan(&name, &project)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if b.project != 0 && project != b.project {
		return "", nil
	}
	attrs, err := uniqueAttributes(ctx, db, store)
	if err != nil {
		return "", err
	}
	by := "its unique value"
	if len(attrs) > 0 {
		quoted := make([]string, len(attrs))
		for i, a := range attrs {
			quoted[i] = quote(a.Name)
		}
		by = "its " + list(quoted, "or")
	}
	var w strings.Builder
	fmt.Fprintf(&w, "Names a %s record by %s: that value alone, exactly as the record holds it, or a JSON array of them for several; empty for none.", quote(name), by)

	// The records of the struct the step was given, each under the name of
	// its object on the board, one object of fields each.
	names := map[string]bool{}
	for _, o := range b.Objects {
		if o.Store != nil && *o.Store == store {
			names[o.Name] = true
		}
	}
	for _, in := range inputs {
		if !names[in.Name] || in.Role == inputRecords {
			continue
		}
		if _, err := jsonObject(in.Content); err != nil {
			continue
		}
		for _, a := range attrs {
			if v := refValue(in.Content, a.Name); v != "" {
				fmt.Fprintf(&w, " The %s you were given holds %s as its %s.", quote(in.Name), quote(v), quote(a.Name))
				break
			}
		}
	}
	return w.String(), nil
}

// Why what a run in project is given can't be, if a reference in it names
// no record.
func refusedGiven(ctx context.Context, db rowQuerier, project int64, s snapshot, in []givenObject, given map[int64]value) (string, error) {
	for _, g := range in {
		v, ok := given[g.id]
		if !ok {
			continue
		}
		msg, err := danglingValue(ctx, db, project, boardRefFields(s, g.id), v.content)
		if err != nil || msg != "" {
			if msg != "" {
				msg = quote(g.name) + ": " + msg
			}
			return msg, err
		}
	}
	return "", nil
}

// A followed reference that names no record a run can take: empty, or
// naming a record the store doesn't hold. Source says where the reference
// came from, such as the "Pull Request" record this run works on.
func noFollowed(object, source string, f *objectFollow, value string) error {
	if value == "" {
		return &nothingToTake{msg: fmt.Sprintf("%s names no %s in %s, so %s has no record to follow", source, quote(object), f.Attribute, quote(object))}
	}
	return &nothingToTake{msg: fmt.Sprintf("%s names %s in %s, which no %s record holds", source, quote(value), f.Attribute, quote(object))}
}

// Takes the records the objects following a reference stand for, once the
// records the run picked are taken: for each, the record the picked one's
// attribute names, locked while its row is read, but held by no one. A
// *nothingToTake if one names none.
func followRecords(ctx context.Context, tx *sql.Tx, nr *pendingRun, picked map[int64]string, step int64) error {
	for _, o := range nr.board.Objects {
		if !followsAtStart(o, nr.board.Objects) {
			continue
		}
		var of string
		for _, p := range nr.board.Objects {
			if p.ID == o.Follows.Object {
				of = p.Name
			}
		}
		source := fmt.Sprintf("the %s record this run works on", quote(of))
		content, ok := picked[o.Follows.Object]
		if !ok {
			g, given := nr.given[o.Follows.Object]
			if !given {
				return &nothingToTake{msg: fmt.Sprintf("%s follows a reference of %s, which this run neither picked a record for nor was given, so it has none to follow", quote(o.Name), quote(of))}
			}
			content, source = stripFence(g.content), fmt.Sprintf("the %s this run was given", quote(of))
		}
		keys := refValues(content, o.Follows.Attribute)
		if len(keys) > 1 {
			return &nothingToTake{msg: fmt.Sprintf("%s names %d %s records in %s, so the run can't follow one", source, len(keys), quote(o.Name), o.Follows.Attribute)}
		}
		key := ""
		if len(keys) == 1 {
			key = keys[0]
		}
		if key == "" {
			return noFollowed(o.Name, source, o.Follows, key)
		}
		// Only a record of the run's project, whatever the board says.
		if of, err := objectProject(ctx, tx, *o.Store); err != nil {
			return err
		} else if of != 0 && of != nr.project {
			return &nothingToTake{msg: fmt.Sprintf("%s follows a reference to another project's struct, which a run here can't reach", quote(o.Name))}
		}
		record, err := referredRecord(ctx, tx, *o.Store, key, true)
		if err != nil {
			return err
		}
		if record == 0 {
			return noFollowed(o.Name, source, o.Follows, key)
		}
		var state, got string
		if err := tx.QueryRowContext(ctx, "SELECT state, content FROM shared_records WHERE id = ?", record).Scan(&state, &got); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO taken_records (run_id, object_ref, record_id, state, followed, project_id) VALUES (?, ?, ?, ?, TRUE, ?)",
			nr.id, o.ID, record, state, nr.project); err != nil {
			return err
		}
		if err := insertRunObject(ctx, tx, nr.id, step, o.ID, o.Name, state, got); err != nil {
			return err
		}
		v := value{content: got}
		for _, st := range nr.board.States {
			if st.Object == o.ID && st.Name == state {
				v.state = st.ID
			}
		}
		nr.taken[o.ID] = v
	}
	return nil
}

// The most records a step gets of what relates to one object it takes, the
// first named or, naming it, the latest.
const relatedShown = 20

// What relates through a reference line to the objects the process takes,
// given, which its step gets with them, each an input whose role is
// related: for an object holding a reference another follows, the record
// it names; for one following a reference, the object holding it. Only on
// a job flow's top board, where such lines are; nothing for an object given
// already or that names, or is named by, nothing.
func (w *walk) related(id int64, given []runInput) ([]runInput, error) {
	if w.board != nil {
		return nil, nil
	}
	w.mu.Lock()
	byName := map[string]int64{}
	for o, name := range w.objects {
		byName[name] = o
	}
	w.mu.Unlock()
	took := map[string]bool{}
	for _, in := range given {
		took[in.Name] = true
	}
	var out []runInput
	add := func(in runInput, ok bool, err error) error {
		if ok {
			out = append(out, in)
			took[in.Name] = true
		}
		return err
	}
	for _, in := range given {
		x, ok := w.fr.rb.objects[byName[in.Name]]
		if !ok || x.Parent != nil || x.Owner != nil {
			continue
		}
		// What it names.
		for _, y := range w.fr.rb.Objects {
			if !followsRecord(y) || y.Follows.Object != x.ID || took[w.objectName(y.ID)] {
				continue
			}
			if err := add(w.namedBy(x, y, in)); err != nil {
				return nil, err
			}
		}
		// What names it.
		if followsRecord(x) {
			if y, ok := w.fr.rb.objects[x.Follows.Object]; ok && !took[w.objectName(y.ID)] {
				if err := add(w.naming(x, y, in)); err != nil {
					return nil, err
				}
			}
		}
	}
	return out, nil
}

// The object's name on the walk's board.
func (w *walk) objectName(o int64) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.objects[o]
}

// The object as the run holds it now, as a related input, if it does.
func (w *walk) heldRelated(o int64) (runInput, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	v, ok := w.values[o]
	if !ok {
		return runInput{}, false
	}
	return runInput{Name: w.objects[o], State: w.stateNames[v.state], Content: v.content, Role: inputRelated}, true
}

// The records an input holds: a query's list, else the one it is.
func recordsOf(in runInput) []string {
	if in.Role != inputRecords {
		return []string{stripFence(in.Content)}
	}
	list, err := jsonArray(in.Content)
	if err != nil {
		return nil
	}
	out := make([]string, len(list))
	for i, r := range list {
		out[i] = string(r)
	}
	return out
}

// Whether the store is another project's than the run's, which a run
// doesn't reach, whatever its board says.
func (w *walk) elsewhere(store int64) (bool, error) {
	project, err := objectProject(w.ctx, w.e.db, store)
	return err == nil && project != 0 && project != w.fr.project, err
}

// The y records that x, taken as in, names in the attribute y follows: the
// one the run took for y as it started, if it holds x as it started too,
// else read from y's store by what in names, at most relatedShown. One
// record when in is one naming one, else a list of them.
func (w *walk) namedBy(x, y snapshotObject, in runInput) (runInput, bool, error) {
	if in.Role != inputRecords && followsAtStart(y, w.fr.rb.Objects) {
		if r, ok := w.heldRelated(y.ID); ok {
			return r, true, nil
		}
	}
	var keys []string
	for _, c := range recordsOf(in) {
		for _, k := range refValues(c, y.Follows.Attribute) {
			if !slices.Contains(keys, k) {
				keys = append(keys, k)
			}
		}
	}
	if len(keys) == 0 {
		return runInput{}, false, nil
	}
	if other, err := w.elsewhere(*y.Store); err != nil || other {
		return runInput{}, false, err
	}
	type found struct{ state, content string }
	var records []found
	r := runInput{Name: w.objectName(y.ID), Role: inputRelated}
	for _, k := range keys {
		// At least so many, as it reads no further.
		if len(records) == relatedShown {
			r.Matched, r.MatchedMore = relatedShown, true
			break
		}
		record, err := referredRecord(w.ctx, w.e.db, *y.Store, k, false)
		if err != nil {
			return runInput{}, false, err
		}
		if record == 0 {
			continue
		}
		var f found
		if err := w.e.db.QueryRowContext(w.ctx, "SELECT state, content FROM shared_records WHERE id = ?", record).Scan(&f.state, &f.content); err != nil {
			return runInput{}, false, err
		}
		records = append(records, f)
	}
	switch {
	case len(records) == 0:
		return runInput{}, false, nil
	case in.Role != inputRecords && len(keys) == 1:
		r.State, r.Content = records[0].state, records[0].content
		return r, true, nil
	}
	list := make([]json.RawMessage, len(records))
	for i, f := range records {
		list[i] = json.RawMessage(f.content)
	}
	b, err := json.Marshal(list)
	r.Content = string(b)
	return r, true, err
}

// The y records naming x, taken as in, in the attribute x follows: y as
// the run holds it, if it holds it and in is the one x it holds, else read
// from y's store by x's unique values, the latest first, a list of at most
// relatedShown.
func (w *walk) naming(x, y snapshotObject, in runInput) (runInput, bool, error) {
	if in.Role != inputRecords {
		if r, ok := w.heldRelated(y.ID); ok {
			return r, true, nil
		}
	}
	if y.Store == nil {
		return runInput{}, false, nil
	}
	var keys []string
	for _, c := range recordsOf(in) {
		for _, a := range w.fr.rb.uniqueAttributes(x.ID) {
			if k := refValue(c, a.Name); k != "" && !slices.Contains(keys, k) {
				keys = append(keys, k)
			}
		}
	}
	if len(keys) == 0 {
		return runInput{}, false, nil
	}
	if other, err := w.elsewhere(*y.Store); err != nil || other {
		return runInput{}, false, err
	}
	path := "$." + strconv.Quote(x.Follows.Attribute)
	args := []any{*y.Store, w.fr.project, path}
	for _, k := range keys {
		args = append(args, k)
	}
	list, _ := json.Marshal(keys)
	args = append(args, path, path, string(list), relatedShown+1)
	var records []json.RawMessage
	err := scanAll(w.ctx, w.e.db, `SELECT content FROM shared_records WHERE object_id = ? AND project_id = ? AND deleted_at IS NULL AND JSON_VALID(content)
			AND (CAST(JSON_UNQUOTE(JSON_EXTRACT(content, ?)) AS CHAR) IN `+placeholders(len(keys))+`
				OR (JSON_TYPE(JSON_EXTRACT(content, ?)) = 'ARRAY' AND JSON_OVERLAPS(JSON_EXTRACT(content, ?), CAST(? AS JSON))))
		ORDER BY updated_at DESC, id DESC LIMIT ?`, func(rows *sql.Rows) error {
		var c string
		err := rows.Scan(&c)
		records = append(records, json.RawMessage(c))
		return err
	}, args...)
	if err != nil || len(records) == 0 {
		return runInput{}, false, err
	}
	r := runInput{Name: w.objectName(y.ID), Role: inputRelated}
	if len(records) > relatedShown {
		records = records[:relatedShown]
		r.Matched, r.MatchedMore = relatedShown, true
	}
	b, err := json.Marshal(records)
	r.Content = string(b)
	return r, true, err
}

// A record referring to another, as its dialog lists them.
type referringRecord struct {
	ID      int64           `json:"id"`
	Content json.RawMessage `json:"content"`
	State   string          `json:"state"`
	// Whether a run is going on it.
	Going bool `json:"going"`
}

// The records of one struct referring to a record by one attribute.
type referringGroup struct {
	Struct    int64  `json:"struct"`
	Name      string `json:"name"`
	Attribute string `json:"attribute"`
	// The value they hold naming the record, to search for them by.
	Key     string            `json:"key"`
	Records []referringRecord `json:"records"`
	// Whether more refer to it than are listed.
	More bool `json:"more"`
}

// How many referring records of each kind a dialog lists at most.
const referringShown = 200

// An attribute of another shared struct referring to a store's records,
// such as a pull request's ticket: the struct, its object keeping its
// records, and the attribute's name.
type referringField struct {
	flow, object int64
	name, attr   string
}

// The attributes referring to the records of store, of the structs of
// project the person sees, nobody signing in too, by the struct's name.
func referringFields(ctx context.Context, db *sql.DB, u *user, store, project int64) ([]referringField, error) {
	see, args := visibleFlows(u)
	var fields []referringField
	err := scanAll(ctx, db, `SELECT f.id, o.id, f.name, a.name FROM object_attributes a JOIN objects o ON o.id = a.object_id AND o.store_id = o.id
		JOIN flows f ON f.id = o.flow_id AND f.is_struct WHERE a.ref_id = ? AND f.project_id = ? AND `+see+` ORDER BY f.name, a.id`, func(rows *sql.Rows) error {
		var x referringField
		err := rows.Scan(&x.flow, &x.object, &x.name, &x.attr)
		fields = append(fields, x)
		return err
	}, append([]any{store, project}, args...)...)
	return fields, err
}

// The records referring to the record of store, by struct and attribute,
// of the structs of its project the person sees, nobody signing in too.
func referringRecords(ctx context.Context, db *sql.DB, u *user, store, record int64) ([]referringGroup, error) {
	project, err := objectProject(ctx, db, store)
	if err != nil {
		return nil, err
	}
	var keys []string
	var content string
	if err := db.QueryRowContext(ctx, "SELECT content FROM shared_records WHERE id = ?", record).Scan(&content); err != nil {
		return nil, err
	}
	attrs, err := uniqueAttributes(ctx, db, store)
	if err != nil {
		return nil, err
	}
	for _, a := range attrs {
		if v := refValue(content, a.Name); v != "" && !slices.Contains(keys, v) {
			keys = append(keys, v)
		}
	}
	groups := []referringGroup{}
	if len(keys) == 0 {
		return groups, nil
	}
	fields, err := referringFields(ctx, db, u, store, project)
	if err != nil {
		return nil, err
	}
	for _, x := range fields {
		g := referringGroup{Struct: x.flow, Name: x.name, Attribute: x.attr, Key: keys[0], Records: []referringRecord{}}
		path := "$." + strconv.Quote(x.attr)
		in := placeholders(len(keys))
		q := `SELECT sr.id, sr.content, sr.state,
				EXISTS (SELECT 1 FROM runs r WHERE r.record_id = sr.id AND r.status = ?)
				OR EXISTS (SELECT 1 FROM taken_records t JOIN runs r ON r.id = t.run_id WHERE t.record_id = sr.id AND NOT t.followed AND r.status = ?)
			FROM shared_records sr WHERE sr.object_id = ? AND sr.deleted_at IS NULL AND JSON_VALID(sr.content)
				AND (CAST(JSON_UNQUOTE(JSON_EXTRACT(sr.content, ?)) AS CHAR) IN ` + in + `
					OR (JSON_TYPE(JSON_EXTRACT(sr.content, ?)) = 'ARRAY' AND JSON_OVERLAPS(JSON_EXTRACT(sr.content, ?), CAST(? AS JSON))))
			ORDER BY sr.updated_at DESC, sr.id DESC LIMIT ?`
		qargs := []any{runRunning, runRunning, x.object, path}
		for _, k := range keys {
			qargs = append(qargs, k)
		}
		list, _ := json.Marshal(keys)
		qargs = append(qargs, path, path, string(list))
		qargs = append(qargs, referringShown+1)
		err := scanAll(ctx, db, q, func(rows *sql.Rows) error {
			var rr referringRecord
			var c string
			if err := rows.Scan(&rr.ID, &c, &rr.State, &rr.Going); err != nil {
				return err
			}
			rr.Content = json.RawMessage(c)
			g.Records = append(g.Records, rr)
			return nil
		}, qargs...)
		if err != nil {
			return nil, err
		}
		if len(g.Records) > referringShown {
			g.Records, g.More = g.Records[:referringShown], true
		}
		groups = append(groups, g)
	}
	return groups, nil
}

func registerReferenceRoutes(mux *http.ServeMux, db *sql.DB) {
	// Sets the reference the object follows, or with null none.
	mux.HandleFunc("PUT /api/objects/{id}/follows", func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil {
			http.Error(w, "invalid id", http.StatusBadRequest)
			return
		}
		var body struct {
			Follows *objectFollow `json:"follows"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&body); err != nil {
			http.Error(w, "invalid JSON: "+err.Error(), http.StatusBadRequest)
			return
		}
		if msg, err := checkFollow(r.Context(), db, id, body.Follows); err != nil {
			serverError(w, err)
			return
		} else if msg != "" {
			http.Error(w, msg, http.StatusBadRequest)
			return
		}
		if _, err := db.ExecContext(r.Context(), "UPDATE objects SET follows = ? WHERE id = ?", storedFollow(body.Follows), id); err != nil {
			serverError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})

	// The records referring to a record, by struct and attribute.
	mux.HandleFunc("GET /api/structs/{id}/records/{record}/references", func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil {
			http.Error(w, "invalid id", http.StatusBadRequest)
			return
		}
		record, err := strconv.ParseInt(r.PathValue("record"), 10, 64)
		if err != nil || record <= 0 {
			http.Error(w, "invalid record", http.StatusBadRequest)
			return
		}
		ctx := r.Context()
		store, msg, err := structStore(ctx, db, id)
		if err != nil {
			serverError(w, err)
			return
		}
		if msg != "" {
			http.Error(w, msg, http.StatusBadRequest)
			return
		}
		var n int
		if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM shared_records WHERE id = ? AND object_id = ? AND deleted_at IS NULL", record, store).Scan(&n); err != nil {
			serverError(w, err)
			return
		}
		if n == 0 {
			http.Error(w, "no such record", http.StatusNotFound)
			return
		}
		groups, err := referringRecords(ctx, db, requestUser(r), store, record)
		if err != nil {
			serverError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, groups)
	})
}

// The fields of a store referring to another struct's records, each with
// that struct's id; only those of the store's project, as no other is
// reached.
func refStructs(ctx context.Context, db rowQuerier, store int64) (map[string]int64, error) {
	refs := map[string]int64{}
	err := scanAll(ctx, db, `SELECT a.name, o.flow_id FROM object_attributes a JOIN objects o ON o.id = a.ref_id AND o.project_id = a.project_id
		WHERE a.object_id = ? ORDER BY a.id`, func(rows *sql.Rows) error {
		var name string
		var flow int64
		err := rows.Scan(&name, &flow)
		refs[name] = flow
		return err
	}, store)
	return refs, err
}

// The records a field refers to, by each of their unique values, for a
// search to reach through it.
type referredTable struct {
	field   string
	records map[string]referred
}

type referred struct {
	state  string
	fields map[string]any
}

// The tables of records the fields of store refer to, read once per field;
// a field referring to another project's struct reaches none.
func referredTables(ctx context.Context, db *sql.DB, store int64) ([]referredTable, error) {
	fields, err := refFields(ctx, db, store)
	if err != nil {
		return nil, err
	}
	project, err := objectProject(ctx, db, store)
	if err != nil {
		return nil, err
	}
	var out []referredTable
	for _, f := range fields {
		if of, err := objectProject(ctx, db, f.store); err != nil {
			return nil, err
		} else if of != project {
			continue
		}
		attrs, err := uniqueAttributes(ctx, db, f.store)
		if err != nil {
			return nil, err
		}
		rt := referredTable{field: f.name, records: map[string]referred{}}
		err = scanAll(ctx, db, "SELECT content, state FROM shared_records WHERE object_id = ? AND deleted_at IS NULL ORDER BY updated_at DESC, id DESC LIMIT ?",
			func(rows *sql.Rows) error {
				var content, state string
				if err := rows.Scan(&content, &state); err != nil {
					return err
				}
				fields, _ := contentValue(content).(map[string]any)
				for _, a := range attrs {
					if v := refValue(content, a.Name); v != "" {
						if _, seen := rt.records[v]; !seen {
							rt.records[v] = referred{state: state, fields: fields}
						}
					}
				}
				return nil
			}, f.store, searchedRows)
		if err != nil {
			return nil, err
		}
		out = append(out, rt)
	}
	return out, nil
}

// How many records of one struct refer to a record by one attribute, in
// all and in each state, as a task board's card counts them.
type referringCount struct {
	Name      string       `json:"name"`
	Attribute string       `json:"attribute"`
	Total     int          `json:"total"`
	States    []stateCount `json:"states"`
}

type stateCount struct {
	State string `json:"state"`
	Count int    `json:"count"`
}

// The records referring to those of a store, counted by the value naming
// each, for every struct the person sees referring to it.
type referringCounts struct {
	// The store's unique attributes, whose values name a record.
	keys   []string
	groups []referringCountGroup
}

type referringCountGroup struct {
	name, attribute string
	byKey           map[string]*referringCount
}

// Counts what refers to the records of store, a query per struct and
// attribute referring to it, of the structs of its project the person
// sees, nobody signing in too.
func countReferring(ctx context.Context, db *sql.DB, u *user, store int64) (*referringCounts, error) {
	rc := &referringCounts{}
	project, err := objectProject(ctx, db, store)
	if err != nil {
		return nil, err
	}
	attrs, err := uniqueAttributes(ctx, db, store)
	if err != nil {
		return nil, err
	}
	for _, a := range attrs {
		rc.keys = append(rc.keys, a.Name)
	}
	fields, err := referringFields(ctx, db, u, store, project)
	if err != nil {
		return nil, err
	}
	for _, x := range fields {
		g := referringCountGroup{name: x.name, attribute: x.attr, byKey: map[string]*referringCount{}}
		// Read whole, as a field may hold a list of references.
		err := scanAll(ctx, db, `SELECT JSON_EXTRACT(content, ?), state FROM shared_records
			WHERE object_id = ? AND deleted_at IS NULL AND JSON_VALID(content) AND JSON_EXTRACT(content, ?) IS NOT NULL`, func(rows *sql.Rows) error {
			var raw, state string
			if err := rows.Scan(&raw, &state); err != nil {
				return err
			}
			one, _ := json.Marshal(map[string]json.RawMessage{"v": json.RawMessage(raw)})
			for _, key := range refValues(string(one), "v") {
				c := g.byKey[key]
				if c == nil {
					c = &referringCount{Name: x.name, Attribute: x.attr, States: []stateCount{}}
					g.byKey[key] = c
				}
				c.Total++
				at := slices.IndexFunc(c.States, func(sc stateCount) bool { return sc.State == state })
				if at < 0 {
					c.States = append(c.States, stateCount{State: state})
					at = len(c.States) - 1
				}
				c.States[at].Count++
			}
			return nil
		}, "$."+strconv.Quote(x.attr), x.object, "$."+strconv.Quote(x.attr))
		if err != nil {
			return nil, err
		}
		for _, c := range g.byKey {
			slices.SortFunc(c.States, func(a, b stateCount) int { return strings.Compare(a.State, b.State) })
		}
		rc.groups = append(rc.groups, g)
	}
	return rc, nil
}

// What refers to the record with content, by struct and attribute.
func (rc *referringCounts) of(content json.RawMessage) []referringCount {
	if rc == nil {
		return nil
	}
	var out []referringCount
	for _, g := range rc.groups {
		for _, k := range rc.keys {
			if c, ok := g.byKey[refValue(string(content), k)]; ok {
				out = append(out, *c)
				break
			}
		}
	}
	return out
}

// What refers to the records a struct's Records page lists, in a column per
// struct and attribute referring to them beside the record's own fields,
// as its own references show in theirs: a ticket's pull requests.
type referringColumn struct {
	Struct    int64  `json:"struct"`
	Name      string `json:"name"`
	Attribute string `json:"attribute"`
	// The struct's first unique attribute, by whose value each record is
	// called and found on its Records page; "" for none.
	KeyField string `json:"keyField"`
	// The records referring to each record listed that any refers to, by
	// its id.
	Records map[string]*referringCell `json:"records"`
}

// The records referring to one record by one attribute: the latest
// written first, at most referringInCell of them, and how many there are.
type referringCell struct {
	Records []referringRef `json:"records"`
	Total   int            `json:"total"`
}

// A record referring to another, as its column names it: by its struct's
// first unique value, "" when it has none, and its state.
type referringRef struct {
	ID    int64  `json:"id"`
	Key   string `json:"key"`
	State string `json:"state"`
}

// How many records referring to a record its cell on the Records page
// lists at most; its dialog lists the rest.
const referringInCell = 10

// The columns of what refers to the records of store, filled in for those
// listed: one for each attribute of a struct of its project the person sees
// referring to them, even if nothing names a record listed, so the page
// keeps its columns as it is searched. Each attribute's latest searchedRows
// records naming any are read once, a list naming each record it holds.
func referringColumns(ctx context.Context, db *sql.DB, u *user, store int64, listed []sharedRecord) ([]referringColumn, error) {
	cols := []referringColumn{}
	project, err := objectProject(ctx, db, store)
	if err != nil {
		return nil, err
	}
	fields, err := referringFields(ctx, db, u, store, project)
	if err != nil || len(fields) == 0 {
		return cols, err
	}
	attrs, err := uniqueAttributes(ctx, db, store)
	if err != nil {
		return nil, err
	}
	// The value a JSON value read on its own holds, as refValue reads a field.
	valueOf := func(raw string) []string {
		one, _ := json.Marshal(map[string]json.RawMessage{"v": json.RawMessage(raw)})
		return refValues(string(one), "v")
	}
	for _, x := range fields {
		col := referringColumn{Struct: x.flow, Name: x.name, Attribute: x.attr, Records: map[string]*referringCell{}}
		// Each referring record is called by its struct's first unique
		// value; with none, a null path reads none.
		var keyPath any
		if keys, err := uniqueAttributes(ctx, db, x.object); err != nil {
			return nil, err
		} else if len(keys) > 0 {
			col.KeyField = keys[0].Name
			keyPath = "$." + strconv.Quote(keys[0].Name)
		}
		path := "$." + strconv.Quote(x.attr)
		byValue := map[string]*referringCell{}
		err := scanAll(ctx, db, `SELECT id, state, JSON_EXTRACT(content, ?), JSON_EXTRACT(content, ?) FROM shared_records
			WHERE object_id = ? AND deleted_at IS NULL AND JSON_VALID(content) AND JSON_EXTRACT(content, ?) IS NOT NULL
			ORDER BY updated_at DESC, id DESC LIMIT ?`, func(rows *sql.Rows) error {
			var ref referringRef
			var refs string
			var key sql.NullString
			if err := rows.Scan(&ref.ID, &ref.State, &refs, &key); err != nil {
				return err
			}
			if key.Valid {
				if k := valueOf(key.String); len(k) == 1 {
					ref.Key = k[0]
				}
			}
			for _, v := range valueOf(refs) {
				c := byValue[v]
				if c == nil {
					c = &referringCell{Records: []referringRef{}}
					byValue[v] = c
				}
				c.Total++
				if len(c.Records) < referringInCell {
					c.Records = append(c.Records, ref)
				}
			}
			return nil
		}, path, keyPath, x.object, path, searchedRows)
		if err != nil {
			return nil, err
		}
		// A record listed is named by any of its unique values, the first
		// that something names, as referringCounts.of reads them.
		for _, rec := range listed {
			for _, a := range attrs {
				if c, ok := byValue[refValue(string(rec.Content), a.Name)]; ok {
					col.Records[strconv.FormatInt(rec.ID, 10)] = c
					break
				}
			}
		}
		cols = append(cols, col)
	}
	return cols, nil
}
