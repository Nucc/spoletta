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

// An object can pick a shared record: a copy of a shared struct's object on
// a flow's top board stands for the one record each run works on, such as
// "the pull request this run reviews". As a run starts it takes that record,
// the one it was started on (a person's Run… on a record, a task board), or
// else the one the pick selects of the store: in a state, whose fields hold
// a rule, the newest or the oldest. The record is then the object's value in
// the run, as an object given from outside is (see api.go), so every process
// linked to it gets the same record as it was when the run took it, however
// the store changes meanwhile, and a query of the store isn't needed.
//
// The run holds the record while it goes: no other run picks it, and a task
// board counts the run as going on it (see taskboard_play.go). Taking it is
// claimed under a lock of the record's row, so two runs starting at once
// take two records. A run finding none free isn't started.
//
// A process taking the object and generating it, OPM's effect, changes that
// record, whatever its unique attribute says (see shared.go): fields the step
// left as it was handed keep what the store holds now, so another's edit to
// them meanwhile stays, and a state someone else moved it to meanwhile fails
// the step rather than being moved back. A process only generating the
// object would change it blind, so the board refuses that (see problems.go);
// a flow adding new records generates another copy of the struct.
//
// Picking is a job flow's: a procedure's or a struct's object picks nothing,
// nor does an object inside a flow process or making up another. A run of a
// flow process or a subflow is the run it is in's, whose record its steps
// change too.

// How a run picks its record: in one of States, any when empty, whose
// fields hold Where, the latest written first unless Oldest. State is the
// one state picks named before they could name several, read as States.
type objectPick struct {
	States []string `json:"states,omitempty" yaml:"states,omitempty"`
	State  string   `json:"state,omitempty" yaml:"state,omitempty"`
	Where  string   `json:"where,omitempty" yaml:"where,omitempty"`
	Oldest bool     `json:"oldest,omitempty" yaml:"oldest,omitempty"`
}

// The states the pick takes records in, none for any.
func (p *objectPick) states() []string {
	if len(p.States) == 0 && p.State != "" {
		return []string{p.State}
	}
	return p.States
}

// Whether the pick takes a record in state.
func (p *objectPick) takesState(state string) bool {
	ss := p.states()
	return len(ss) == 0 || slices.Contains(ss, state)
}

// The pick's states as words, such as open or todo.
func (p *objectPick) statesWords() string {
	return strings.Join(p.states(), " or ")
}

// The pick with its states in States alone, each once, as it is stored.
func (p *objectPick) normal() *objectPick {
	if p == nil {
		return nil
	}
	n := *p
	n.States = nil
	for _, s := range p.states() {
		if s != "" && !slices.Contains(n.States, s) {
			n.States = append(n.States, s)
		}
	}
	n.State = ""
	return &n
}

// The pick as stored: null for none.
func storedPick(p *objectPick) any {
	if p == nil {
		return nil
	}
	b, _ := json.Marshal(p.normal())
	return string(b)
}

// A stored pick; nil for none.
func pickOf(stored []byte) (*objectPick, error) {
	if len(stored) == 0 {
		return nil, nil
	}
	var p objectPick
	return &p, json.Unmarshal(stored, &p)
}

// The pick as queries selecting the one record it takes, one per state it
// takes records in (one of any state for none), so the Records page, task
// boards and Run… on a record read it as they read queries, any of which
// selecting a record is enough.
func (p *objectPick) queries() []linkQuery {
	ss := p.states()
	if len(ss) == 0 {
		ss = []string{""}
	}
	qs := make([]linkQuery, 0, len(ss))
	for _, s := range ss {
		qs = append(qs, linkQuery{State: s, Where: p.Where, Limit: 1, Oldest: p.Oldest})
	}
	return qs
}

// What's wrong with the pick alone, if anything.
func (p *objectPick) problem() string {
	if _, err := parseRule(p.Where); err != nil {
		return "the pick's rule: " + err.Error()
	}
	return ""
}

// What's wrong with the object picking, if anything: only a shared struct's
// copy on a job flow's top board picks, in one of its states.
func checkPick(ctx context.Context, db querier, object int64, p *objectPick) (string, error) {
	if p == nil {
		return "", nil
	}
	if msg := p.problem(); msg != "" {
		return msg, nil
	}
	var shared, top, many, structOrModule bool
	err := db.QueryRowContext(ctx, `SELECT o.store_id IS NOT NULL, o.parent_id IS NULL AND o.owner_id IS NULL, o.many, f.is_struct OR f.module
		FROM objects o JOIN flows f ON f.id = o.flow_id WHERE o.id = ?`, object).Scan(&shared, &top, &many, &structOrModule)
	if errors.Is(err, sql.ErrNoRows) {
		return "object not found", nil
	}
	if err != nil {
		return "", err
	}
	switch {
	case !shared:
		return "only a shared struct's object picks a record", nil
	case structOrModule:
		return "only a job flow's object picks a record; a procedure's runs are given what they take", nil
	case !top:
		return "only an object on the flow's top board picks a record", nil
	case many:
		return "a list picks no record; each run works on one", nil
	}
	for _, st := range p.states() {
		var n int
		if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM object_states WHERE object_id = ? AND name = ?", object, st).Scan(&n); err != nil {
			return "", err
		}
		if n == 0 {
			return fmt.Sprintf("the object has no state %s", quote(st)), nil
		}
	}
	return "", nil
}

// The sentence saying which record each run works on, such as the earliest
// stored record of "Ticket" in open.
func pickPhrase(object string, p *objectPick) string {
	which := "latest"
	if p.Oldest {
		which = "earliest"
	}
	s := fmt.Sprintf("Each run works on the %s stored record of %s", which, object)
	if len(p.states()) > 0 {
		s += " in " + p.statesWords()
	}
	if p.Where != "" {
		s += " where " + p.Where
	}
	return s + ", which no other run takes meanwhile."
}

func registerPickRoutes(mux *http.ServeMux, db *sql.DB) {
	// Sets which record each run of the object's flow works on, or with null
	// none.
	mux.HandleFunc("PUT /api/objects/{id}/pick", func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil {
			http.Error(w, "invalid id", http.StatusBadRequest)
			return
		}
		var body struct {
			Pick *objectPick `json:"pick"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&body); err != nil {
			http.Error(w, "invalid JSON: "+err.Error(), http.StatusBadRequest)
			return
		}
		body.Pick = body.Pick.normal()
		if msg, err := checkPick(r.Context(), db, id, body.Pick); err != nil {
			serverError(w, err)
			return
		} else if msg != "" {
			http.Error(w, msg, http.StatusBadRequest)
			return
		}
		if _, err := db.ExecContext(r.Context(), "UPDATE objects SET pick = ? WHERE id = ?", storedPick(body.Pick), id); err != nil {
			serverError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

// What a step holding what a run took is called; see takeRecords.
const takenStep = "Taken from the records"

// None of an object's records free for a run to work on: none the pick
// selects, or held says each is held by a run going on.
type nothingToTake struct {
	object string
	pick   *objectPick
	held   bool
	// What to say instead, for a reference followed; see references.go.
	msg string
}

func (n *nothingToTake) Error() string {
	if n.msg != "" {
		return n.msg
	}
	which := quote(n.object) + " record"
	if len(n.pick.states()) > 0 {
		which += " in " + n.pick.statesWords()
	}
	if n.pick.Where != "" {
		which += " where " + n.pick.Where
	}
	if n.held {
		return fmt.Sprintf("every %s has a run working on it", which)
	}
	return fmt.Sprintf("no %s is there to work on", which)
}

// Takes the records a run of the flow works on, as it starts: for each
// object on its top board picking one, the record it was started on if that
// is of the object's store, else the first the pick selects that no run
// going on holds, claimed under a lock of its row. Records them as the
// run's, and as a step of what it was given, so a run taken over or re-run
// has them as it had; and gives them to nr to give its walk. The caller's
// transaction is read committed, so a record another run took before the
// lock was granted shows as held. A *nothingToTake if an object has none.
func takeRecords(ctx context.Context, tx *sql.Tx, flow int64, nr *pendingRun) error {
	var picking []snapshotObject
	for _, o := range nr.board.Objects {
		if picksRecord(o) {
			picking = append(picking, o)
		}
	}
	follows := slices.ContainsFunc(nr.board.Objects, func(o snapshotObject) bool { return followsAtStart(o, nr.board.Objects) })
	if len(picking) == 0 && !follows {
		return nil
	}
	var module bool
	if err := tx.QueryRowContext(ctx, "SELECT module FROM flows WHERE id = ?", flow).Scan(&module); err != nil || module {
		return err
	}
	type took struct {
		object       snapshotObject
		record       int64
		state, value string
	}
	var all []took
	for _, o := range picking {
		record, state, content, err := takeRecord(ctx, tx, nr.project, nr.record, o)
		if err != nil {
			return err
		}
		all = append(all, took{object: o, record: record, state: state, value: content})
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO run_steps (run_id, process_name, kind, prompt, inputs, status, output, error, instructions, finished_at, project_id)
		VALUES (?, ?, ?, '', '[]', ?, '', '', '', CURRENT_TIMESTAMP(3), ?)`,
		nr.id, takenStep, kindInput, stepDone, nr.project)
	if err != nil {
		return err
	}
	step, err := res.LastInsertId()
	if err != nil {
		return err
	}
	nr.taken = map[int64]value{}
	picked := map[int64]string{}
	for _, t := range all {
		picked[t.object.ID] = t.value
		if _, err := tx.ExecContext(ctx, "INSERT INTO taken_records (run_id, object_ref, record_id, state, project_id) VALUES (?, ?, ?, ?, ?)",
			nr.id, t.object.ID, t.record, t.state, nr.project); err != nil {
			return err
		}
		if err := insertRunObject(ctx, tx, nr.id, step, t.object.ID, t.object.Name, t.state, t.value); err != nil {
			return err
		}
		v := value{content: t.value}
		for _, st := range nr.board.States {
			if st.Object == t.object.ID && st.Name == t.state {
				v.state = st.ID
			}
		}
		nr.taken[t.object.ID] = v
	}
	// The records the objects following a reference stand for; see
	// references.go.
	return followRecords(ctx, tx, nr, picked, step)
}

// Whether a run takes a record for the object as it starts.
func picksRecord(o snapshotObject) bool {
	return o.Pick != nil && o.Store != nil && o.Parent == nil && o.Owner == nil && !o.Many
}

// The record a run in project takes for the object picking one: the one it
// was started on, if that is of the object's store, else the first the pick
// selects that no run going on holds; its id, state and content. A run
// started on a record takes it whoever else holds it, as a person picked
// it. Only a record of the project: a pick of another project's store has
// none to take.
func takeRecord(ctx context.Context, tx *sql.Tx, project, on int64, o snapshotObject) (int64, string, string, error) {
	store := *o.Store
	if of, err := objectProject(ctx, tx, store); err != nil {
		return 0, "", "", err
	} else if of != 0 && of != project {
		return 0, "", "", &nothingToTake{msg: fmt.Sprintf("%s picks a record of another project's struct, which a run here can't reach", quote(o.Name))}
	}
	if on != 0 {
		var of int64
		var state, content string
		err := tx.QueryRowContext(ctx, "SELECT object_id, state, content FROM shared_records WHERE id = ? AND project_id = ? AND deleted_at IS NULL FOR UPDATE", on, project).
			Scan(&of, &state, &content)
		if errors.Is(err, sql.ErrNoRows) {
			return 0, "", "", fmt.Errorf("record %d, which the run was started on, was deleted", on)
		}
		if err != nil {
			return 0, "", "", err
		}
		if of == store {
			return on, state, content, nil
		}
	}
	where, err := parseRule(o.Pick.Where)
	if err != nil {
		return 0, "", "", fmt.Errorf("%s picks by a rule that doesn't read: %v", quote(o.Name), err)
	}
	order := "DESC"
	if o.Pick.Oldest {
		order = "ASC"
	}
	q := "SELECT id, content FROM shared_records WHERE object_id = ? AND project_id = ? AND deleted_at IS NULL"
	args := []any{store, project}
	if ss := o.Pick.states(); len(ss) > 0 {
		q += " AND state IN (?" + strings.Repeat(", ?", len(ss)-1) + ")"
		for _, st := range ss {
			args = append(args, st)
		}
	}
	q += " ORDER BY updated_at " + order + ", id " + order
	selects := func(state, content string) bool {
		return o.Pick.takesState(state) && json.Valid([]byte(content)) && (len(where) == 0 || where.holds(content))
	}
	var candidates []int64
	q = strings.Replace(q, "SELECT id, content", "SELECT id, state, content", 1)
	err = scanAll(ctx, tx, q, func(rows *sql.Rows) error {
		var id int64
		var state, content string
		if err := rows.Scan(&id, &state, &content); err != nil {
			return err
		}
		if selects(state, content) {
			candidates = append(candidates, id)
		}
		return nil
	}, args...)
	if err != nil {
		return 0, "", "", err
	}
	// Only the first that looks free is locked, and looked at again once
	// it is, so runs going through the records in different orders seldom
	// wait on each other.
	held := false
	for _, id := range candidates {
		if h, err := recordHeld(ctx, tx, id); err != nil || h {
			if err != nil {
				return 0, "", "", err
			}
			held = true
			continue
		}
		var state, content string
		err := tx.QueryRowContext(ctx, "SELECT state, content FROM shared_records WHERE id = ? AND deleted_at IS NULL FOR UPDATE", id).Scan(&state, &content)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return 0, "", "", err
		}
		if !selects(state, content) {
			continue
		}
		h, err := recordHeld(ctx, tx, id)
		if err != nil {
			return 0, "", "", err
		}
		if h {
			held = true
			continue
		}
		return id, state, content, nil
	}
	return 0, "", "", &nothingToTake{object: o.Name, pick: o.Pick, held: held}
}

// Whether a run going on holds the record: one that took it, or was started
// on it.
func recordHeld(ctx context.Context, db querier, record int64) (bool, error) {
	var held bool
	err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM taken_records t JOIN runs r ON r.id = t.run_id WHERE t.record_id = ? AND NOT t.followed AND r.status = ?)
		OR EXISTS (SELECT 1 FROM runs WHERE record_id = ? AND status = ?)`, record, runRunning, record, runRunning).Scan(&held)
	return held, err
}

// The record a run took for the object, if it or a run it is in did: the
// run that took it, the record and the state that run last left it in.
func takenBy(ctx context.Context, db querier, run, object int64) (t takenRecord, ok bool, err error) {
	for {
		err = db.QueryRowContext(ctx, "SELECT run_id, record_id, state FROM taken_records WHERE run_id = ? AND object_ref = ?", run, object).
			Scan(&t.run, &t.record, &t.state)
		if err == nil {
			return t, true, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return t, false, err
		}
		var parent sql.NullInt64
		if err := db.QueryRowContext(ctx, "SELECT parent_run_id FROM runs WHERE id = ?", run).Scan(&parent); err != nil || !parent.Valid {
			if errors.Is(err, sql.ErrNoRows) {
				err = nil
			}
			return t, false, err
		}
		run = parent.Int64
	}
}

// A record a run took.
type takenRecord struct {
	run, record int64
	state       string
}

// A record a step would change that changed under its run: deleted, or
// moved on by someone else. The step fails, saying so, and writes nothing.
type recordConflict struct{ msg string }

func (c *recordConflict) Error() string { return c.msg }

// Writes what a step changed of the record its run took for the object:
// the fields it changed from what it was handed, over what the record holds
// now, so another's edit to the others stays, moving it into state unless
// that is none. A *recordConflict if the record was deleted, or is no longer
// in the state the run last left it in.
func writeTaken(ctx context.Context, tx *sql.Tx, b *runBoard, t takenRecord, object int64, by recordChanger, attrs []attribute, content, state string) error {
	name := quote(b.objects[object].Name)
	store := b.store(object)
	var now, at string
	err := tx.QueryRowContext(ctx, "SELECT content, state FROM shared_records WHERE id = ? AND object_id = ? AND deleted_at IS NULL FOR UPDATE", t.record, store).Scan(&now, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return &recordConflict{fmt.Sprintf("The %s record this run works on (#%d) was deleted meanwhile, so what the step changed of it wasn't written.", name, t.record)}
	}
	if err != nil {
		return err
	}
	if at != t.state {
		return &recordConflict{fmt.Sprintf("The %s record this run works on (#%d) was moved from %s to %s by someone else meanwhile, so the step didn't write it.",
			name, t.record, stateWords(t.state), stateWords(at))}
	}
	var handed string
	var inputs []byte
	if err := tx.QueryRowContext(ctx, "SELECT inputs FROM run_steps WHERE id = ?", by.step).Scan(&inputs); err != nil {
		return err
	}
	var ins []runInput
	if json.Unmarshal(inputs, &ins) == nil {
		for _, in := range ins {
			if in.Name == b.objects[object].Name {
				handed = in.Content
			}
		}
	}
	if err := updateRecord(ctx, tx, store, t.record, by, attrs, keepKeys(attrs, now, changedFields(handed, now, content)), state, true); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "UPDATE taken_records t JOIN shared_records sr ON sr.id = t.record_id SET t.state = sr.state WHERE t.run_id = ? AND t.object_ref = ?",
		t.run, object)
	return err
}

// The content with the record's unique values as now holds them, where it
// holds any: a step changes the record its run took, never what it goes by,
// which everything referring to it names it by. An agent isn't asked for
// them (lockTaken); this holds for a script's output too. content itself
// unless both are JSON objects.
func keepKeys(attrs []attribute, now, content string) string {
	is, err := jsonObject(now)
	if err != nil {
		return content
	}
	will, err := jsonObject(content)
	if err != nil {
		return content
	}
	kept := false
	for _, a := range attrs {
		if v, ok := is[a.Name]; a.Unique && ok && !emptyJSON(v) && !sameJSON(v, will[a.Name]) {
			will[a.Name], kept = v, true
		}
	}
	if !kept {
		return content
	}
	b, err := json.Marshal(will)
	if err != nil {
		return content
	}
	return string(b)
}

// A state's name as a sentence says it.
func stateWords(state string) string {
	if state == "" {
		return "no state"
	}
	return state
}

// What content changed of handed, over now: the fields content holds a
// value of other than handed's, with now's for the others. content itself
// unless all three are JSON objects.
func changedFields(handed, now, content string) string {
	was, err := jsonObject(handed)
	if err != nil {
		return content
	}
	is, err := jsonObject(now)
	if err != nil {
		return content
	}
	will, err := jsonObject(content)
	if err != nil {
		return content
	}
	for k, v := range will {
		if old, ok := was[k]; !ok || !sameJSON(old, v) {
			is[k] = v
		}
	}
	b, err := json.Marshal(is)
	if err != nil {
		return content
	}
	return string(b)
}

// Moves the record the step's run took for the object, if it took one, into
// state, as a person decided, noting it as the step's change of it, by
// whoever decided; see recordDecision and record_changes.go.
func moveTaken(ctx context.Context, db *sql.DB, run, step, object int64, state string) error {
	t, ok, err := takenBy(ctx, db, run, object)
	if err != nil || !ok || state == "" {
		return err
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// When it was written moves on only if its state does, compared before
	// it is set, as MySQL assigns left to right.
	if _, err := tx.ExecContext(ctx, `UPDATE shared_records SET updated_at = IF(state = ?, updated_at, CURRENT_TIMESTAMP(3)), state = ?, run_id = ?, step_id = ?,
		edited_by = NULL, edited_at = NULL WHERE id = ? AND deleted_at IS NULL`, state, state, run, step, t.record); err != nil {
		return err
	}
	by, err := stepChanger(ctx, tx, step)
	if err != nil {
		return err
	}
	if err := noteRecordChange(ctx, tx, t.record, by, changeWritten); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE taken_records SET state = ? WHERE run_id = ? AND object_ref = ?", state, t.run, object); err != nil {
		return err
	}
	return tx.Commit()
}

// Keeps the state the step left the record its run took for the object in,
// once it is over, as the run's; see recordState.
func noteTaken(ctx context.Context, db *sql.DB, step, object int64) error {
	var run int64
	if err := db.QueryRowContext(ctx, "SELECT run_id FROM run_steps WHERE id = ?", step).Scan(&run); err != nil {
		return err
	}
	t, ok, err := takenBy(ctx, db, run, object)
	if err != nil || !ok {
		return err
	}
	_, err = db.ExecContext(ctx, `UPDATE taken_records t JOIN shared_records sr ON sr.id = t.record_id SET t.state = sr.state
		WHERE t.run_id = ? AND t.object_ref = ? AND sr.step_id = ?`, t.run, object, step)
	return err
}

// A step's result as finishing it went: failed, saying why, if a record its
// run took changed meanwhile, as a step's own failure is.
func conflicted(res runResult, err error) (runResult, error) {
	var c *recordConflict
	if errors.As(err, &c) {
		res.OK, res.Error = false, c.msg
		return res, nil
	}
	return res, err
}
