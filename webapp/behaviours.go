package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

// A shared struct's behaviours: what happens whenever one of its records
// changes, wherever the change came from, a run of any flow, a person's
// decision or a hand edit on the Records page. Each runs a flow on the
// record, such as one moving the Jira issue a ticket stands for to In
// Progress once the ticket enters in progress, or one updating the issue's
// summary once the ticket's changes, so another system the struct mirrors
// hears of the change without every flow moving tickets having to tell it.
// A behaviour fires as its record enters one of the states it names, or as
// one of the fields it names changes, or, naming neither, on any change; a
// record's first change, adding it, fires none, as a behaviour updates what
// the other system has already.
//
// A behaviour changes nothing here. It only tells another system, so its
// flow may yield nothing stored or shared, and pick and follow no record
// (behaviourProblems). A behaviour turned on runs only the version its flow
// published, so editing the board changes nothing it does: turning it on
// needs a version published that it can run, and while it is on the flow
// neither publishes a version it couldn't run nor stops publishing
// (publishVersion, behaviourUnpublishRefusal), its board holds what keeps
// it from running as one as errors, which Run refuses too (problems.go),
// its board says it runs as one, and its runs check again as they start.
// Its runs, and every run inside them, store nothing whatever their boards
// say (finishStep), as a trial's don't. So a behaviour never fires another, nor itself, and leaves
// a record's state, its history and a task board's view of it be. What the
// other system then sends back, a webhook's run writing the record as the
// other system has it, writes the same, which notes no change and fires
// nothing (record_changes.go).
//
// OPM reads it as an event link from the struct's state to a process its
// object exhibits: the flow uses the record, an instrument, and affects
// what is outside the system. So it is drawn where the struct is used: the
// OPL of every board with a copy of the struct says what triggers it, and
// the copy's panel lists them.
//
// Each change firing a behaviour is a firing (behaviour_firings), noted in
// the transaction writing the record, so it goes back with a write that
// fails. It waits a moment for the record to settle, as the state a step's
// rules or an agent's decision give a record after the step wrote it is
// the same change, then starts once no earlier firing of the behaviour on
// the record is waiting or going, so the other system hears of changes in
// the order they came, as each moves an issue a step along its workflow.
// Its run is given the record as the change left it, the copy of the
// struct on its flow's top board holding it from the start, in its state,
// as an object given over the API is (api.go), so a process with an event
// link from that state runs. Every replica looks each second, each firing
// claimed under a lock of its row as its run is recorded, so one replica
// starts it, once, and one stopping loses nothing.
//
// A behaviour's runs are its maker's, whoever added it or last changed
// the flow it runs or turned it on, as they are in its project now
// (memberAs), on the flow's published version, as a webhook's are; nobody's
// without sign-in. A firing that can't start, as its maker may no longer
// run the flow, its flow is in the trash or publishes no version, is
// skipped saying why, which the
// record's history shows beside the change, as it shows each run a change
// started. Behaviours aren't in versions or setup files.
//
// A person may also run behaviours on records by hand, from the Records
// page, to bring the other system up to date with records it missed or
// got wrong, such as after the behaviour was added or while it was off.
// Each behaviour ticked fires on each record ticked whatever fires it, a
// firing marked by hand, with who asked (fireByHand). Whoever may change
// the struct may, as editing a record by hand would fire it anyway, and
// its runs are the behaviour's as any firing's, so the other system hears
// from the same account. It waits behind the firings on its record noted
// before it, as any firing does, and is due at once, nothing settling; as
// its run starts it names the record's latest change, whose record it is
// given, so its run brings the record as it stands then, in its state,
// and the record's history lists it under that change. The changes the
// record takes meanwhile neither take it back nor make it wait again.

// How a firing stands: waiting to start, started as a run, or skipped.
const (
	firingPending = "pending"
	firingStarted = "started"
	firingSkipped = "skipped"
)

// How long a firing waits for its record to settle, as SQL adds it to now:
// the state a step's rules or an agent's decision give the record it wrote
// is noted in the same change moments later.
const behaviourSettle = "INTERVAL 2 SECOND"

// How many of a behaviour's latest firings its list shows.
const behaviourLatest = 5

// How many firings, a run each, a person asks for at once at most: the
// records ticked times the behaviours.
const maxHandFirings = 1000

// A behaviour as its struct's panel lists it.
type behaviour struct {
	ID     int64 `json:"id"`
	Struct int64 `json:"struct"`
	Flow   int64 `json:"flow"`
	// The flow's name, empty when whoever asks doesn't see it (hidden).
	FlowName string `json:"flowName"`
	Hidden   bool   `json:"hidden"`
	// The states a record entering fires it, and the fields one changing
	// does; neither, any change.
	States  []string `json:"states"`
	Fields  []string `json:"fields"`
	Enabled bool     `json:"enabled"`
	// Whose its runs are, by name; empty without sign-in.
	By string `json:"by"`
	// Why its firings wouldn't start now, or its flow couldn't run as one,
	// if so.
	Problem string `json:"problem,omitempty"`
	// Its latest firings, the latest first.
	Latest []behaviourFiring `json:"latest"`
}

// A firing of a behaviour, as the struct's panel and a record's history
// show it.
type behaviourFiring struct {
	ID        int64 `json:"id"`
	Behaviour int64 `json:"behaviour"`
	// The flow it runs, null with an empty name when whoever asks doesn't
	// see it.
	Flow     *int64 `json:"flow"`
	FlowName string `json:"flowName"`
	Record   int64  `json:"record"`
	Change   int64  `json:"change"`
	// Whether a person asked for it on the Records page rather than the
	// change firing it, and who, by name, empty without sign-in.
	ByHand  bool   `json:"byHand"`
	FiredBy string `json:"firedBy,omitempty"`
	// pending, started or skipped, with why it was skipped.
	Status string `json:"status"`
	Reason string `json:"reason,omitempty"`
	// Its run once started, and how the run stands.
	Run       *int64    `json:"run"`
	RunStatus string    `json:"runStatus,omitempty"`
	At        time.Time `json:"at"`
}

// A record as a change left it.
type recordVersion struct {
	content, state string
}

// Whether a change of a record from before to after fires a behaviour of
// the states and fields named: entering one of the states, one of the
// fields changing, or, naming neither, anything changing.
func firesOn(states, fields []string, before, after recordVersion) bool {
	if len(states) == 0 && len(fields) == 0 {
		return before.state != after.state || !sameContent(before.content, after.content)
	}
	if before.state != after.state && slices.Contains(states, after.state) {
		return true
	}
	if len(fields) > 0 {
		for _, c := range fieldChanges(&before.content, after.content, nil) {
			if c.Name != "" && slices.Contains(fields, c.Name) {
				return true
			}
		}
	}
	return false
}

// Notes the firings of the behaviours of store's struct that the change of
// record, from before to after, fires, in project, in tx, which holds the
// record's row: one waiting a moment for each. Before is nil for the
// record's first change, which fires none. Again, the change was noted
// before and now takes in more of the same step, so its firings waiting
// wait again, those it no longer fires go, and one it fires now that it
// didn't before, or that already started on less of it, is added.
func fireBehaviours(ctx context.Context, tx *sql.Tx, project, store, record, change int64, before *recordVersion, after recordVersion, again bool) error {
	type row struct {
		id             int64
		states, fields []string
	}
	var bs []row
	err := scanAll(ctx, tx, `SELECT b.id, b.states, b.fields FROM behaviours b
			JOIN flows s ON s.id = b.struct_id AND s.deleted_at IS NULL JOIN flows f ON f.id = b.flow_id AND f.deleted_at IS NULL
		WHERE b.struct_id = (SELECT o.flow_id FROM objects o WHERE o.id = ?) AND b.project_id = ? AND b.enabled ORDER BY b.id`,
		func(rows *sql.Rows) error {
			var b row
			var states, fields []byte
			if err := rows.Scan(&b.id, &states, &fields); err != nil {
				return err
			}
			if err := json.Unmarshal(states, &b.states); err != nil {
				return err
			}
			if err := json.Unmarshal(fields, &b.fields); err != nil {
				return err
			}
			bs = append(bs, b)
			return nil
		}, store, project)
	if err != nil {
		return err
	}
	for _, b := range bs {
		fires := before != nil && firesOn(b.states, b.fields, *before, after)
		// A firing a person asked for names the change it was asked on, but
		// the change didn't fire it, so it stays whatever the change takes in.
		if again {
			if !fires {
				if _, err := tx.ExecContext(ctx, "DELETE FROM behaviour_firings WHERE change_id = ? AND behaviour_id = ? AND status = ? AND NOT by_hand", change, b.id, firingPending); err != nil {
					return err
				}
				continue
			}
			// Asked rather than counted from the update, which MySQL counts
			// as none when it leaves the time as it was.
			var waiting bool
			if err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM behaviour_firings WHERE change_id = ? AND behaviour_id = ? AND status = ? AND NOT by_hand)",
				change, b.id, firingPending).Scan(&waiting); err != nil {
				return err
			}
			if waiting {
				if _, err := tx.ExecContext(ctx, "UPDATE behaviour_firings SET due_at = CURRENT_TIMESTAMP(3) + "+behaviourSettle+" WHERE change_id = ? AND behaviour_id = ? AND status = ? AND NOT by_hand",
					change, b.id, firingPending); err != nil {
					return err
				}
				continue
			}
		} else if !fires {
			continue
		}
		// In the record's project, which is the behaviour's.
		if _, err := tx.ExecContext(ctx, "INSERT INTO behaviour_firings (project_id, behaviour_id, record_id, change_id, due_at) VALUES (?, ?, ?, ?, CURRENT_TIMESTAMP(3) + "+behaviourSettle+")",
			project, b.id, record, change); err != nil {
			return err
		}
	}
	return nil
}

// Takes back the firings waiting on a change that went, as the record
// came back to how it was before the step making it, the one before. Those
// a person asked for stay, naming that one now, as the record stands so
// again; they name the latest as they start anyway (startFiring).
func unfireBehaviours(ctx context.Context, tx *sql.Tx, change, before int64) error {
	if _, err := tx.ExecContext(ctx, "DELETE FROM behaviour_firings WHERE change_id = ? AND status = ? AND NOT by_hand", change, firingPending); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, "UPDATE behaviour_firings SET change_id = ? WHERE change_id = ? AND status = ? AND by_hand", before, change, firingPending)
	return err
}

// Notes a firing of each of the behaviours on each of the records of store
// named that isn't deleted, as the person user asks on the Records page,
// whatever fires them, saying how many records they were noted on. Each
// names the record's latest change, read under a lock of its row, as a
// change is noted, so it comes after the firings that change and those
// before it noted, and is due now, as nothing is settling. The behaviours are the
// struct's, checked by the caller.
func fireByHand(ctx context.Context, db *sql.DB, store int64, records, behaviours []int64, user *int64) (int, error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var live []int64
	err = scanAll(ctx, tx, "SELECT id FROM shared_records WHERE object_id = ? AND deleted_at IS NULL AND id IN "+placeholders(len(records))+" ORDER BY id FOR UPDATE",
		func(rows *sql.Rows) error {
			var id int64
			err := rows.Scan(&id)
			live = append(live, id)
			return err
		}, append([]any{store}, int64Args(records)...)...)
	if err != nil || len(live) == 0 {
		return 0, err
	}
	// Record by record, each behaviour in the order it was added, so the
	// sweep starts them so. A record with no change, which every write
	// notes, gets none. In the record's project, which is the behaviour's.
	args := append([]any{user}, int64Args(behaviours)...)
	args = append(args, int64Args(live)...)
	res, err := tx.ExecContext(ctx, `INSERT INTO behaviour_firings (project_id, behaviour_id, record_id, change_id, by_hand, fired_by)
		SELECT r.project_id, b.id, r.id, c.id, TRUE, ? FROM shared_records r
			JOIN record_changes c ON c.id = (SELECT MAX(l.id) FROM record_changes l WHERE l.record_id = r.id)
			JOIN behaviours b ON b.project_id = r.project_id AND b.id IN `+placeholders(len(behaviours))+`
		WHERE r.id IN `+placeholders(len(live))+` ORDER BY r.id, b.id`, args...)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	return int(n) / len(behaviours), tx.Commit()
}

// Whether run, or the run at its top, was started by a behaviour, so it
// stores nothing.
func behaviourRun(ctx context.Context, db querier, run int64) (bool, error) {
	top, err := topRun(ctx, db, run)
	if err != nil {
		return false, err
	}
	var started bool
	err = db.QueryRowContext(ctx, "SELECT behaviour_id IS NOT NULL FROM runs WHERE id = ?", top).Scan(&started)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return started, err
}

// Something keeping a board from running as a behaviour of a struct, with
// the process or object it is about.
type behaviourProblem struct {
	msg             string
	process, object *int64
}

// The copy of the store's struct on the board's top board that a
// behaviour's run gives the record to, if there is exactly one.
func behaviourCopy(s snapshot, store int64) (snapshotObject, int) {
	var found []snapshotObject
	for _, o := range s.Objects {
		if o.Store != nil && *o.Store == store && o.Parent == nil && o.Owner == nil {
			found = append(found, o)
		}
	}
	if len(found) != 1 {
		return snapshotObject{}, len(found)
	}
	return found[0], 1
}

// What keeps the board from running as a behaviour of the store's struct,
// named structName, which changes nothing here: the record goes to its one
// copy of the struct on the top board, which is one record and taken
// plainly, as the run is handed it; and nothing on any of its boards yields
// what is stored or shared, or picks or follows a record.
func behaviourProblems(s snapshot, store int64, structName string) []behaviourProblem {
	var out []behaviourProblem
	add := func(process, object *int64, format string, args ...any) {
		out = append(out, behaviourProblem{msg: fmt.Sprintf(format, args...), process: process, object: object})
	}
	as := fmt.Sprintf("As a behaviour of %s", quote(structName))
	record, n := behaviourCopy(s, store)
	switch {
	case n == 0:
		add(nil, nil, "%s, the flow is handed the record that changed, but has no copy of %s on its top board to hold it: add one, and link what tells the other system to it.", as, quote(structName))
	case n > 1:
		add(nil, nil, "%s, the flow is handed the record that changed, but has %d copies of %s on its top board, so which holds it isn't clear: keep one.", as, n, quote(structName))
	case record.Many:
		add(nil, &record.ID, "%s, the flow is handed one record, but %s is a list here: make it one.", as, quote(record.Name))
	}
	procs := map[int64]process{}
	for _, p := range s.Processes {
		procs[p.ID] = p
	}
	objs := map[int64]snapshotObject{}
	for _, o := range s.Objects {
		objs[o.ID] = o
	}
	// What it would change first, the worst of it; then what it would take
	// that it isn't handed.
	for _, l := range s.Links {
		p, ok := procs[l.Process]
		o, has := objs[l.Object]
		if !ok || !has || l.Direction != directionOutput {
			continue
		}
		switch {
		case o.Store != nil:
			add(&p.ID, &o.ID, "%s, the flow may change nothing here, but %s yields %s, which is shared: a behaviour only tells another system, so take it rather than yield it.", as, quote(p.Name), quote(o.Name))
		case o.Persistent:
			add(&p.ID, &o.ID, "%s, the flow may change nothing here, but %s yields %s, which is stored: a behaviour only tells another system, so stop storing it.", as, quote(p.Name), quote(o.Name))
		}
	}
	for _, o := range s.Objects {
		switch {
		case o.Pick != nil:
			add(nil, &o.ID, "%s, the flow is handed the record that changed, so %s picks none: stop it picking.", as, quote(o.Name))
		case o.Follows != nil:
			add(nil, &o.ID, "%s, the flow takes no other record, so %s follows no reference: stop it following one.", as, quote(o.Name))
		}
	}
	for _, l := range s.Links {
		p, ok := procs[l.Process]
		if ok && l.Direction == directionInput && l.Query != nil && n == 1 && l.Object == record.ID {
			add(&p.ID, &record.ID, "%s, the flow is handed the record that changed in %s, but %s queries it, reading other records: link it plainly.", as, quote(record.Name), quote(p.Name))
		}
	}
	return out
}

// Why a behaviour of a flow publishing no version doesn't run: it runs only
// the version published.
const behaviourUnpublished = "its flow publishes no version, and a behaviour runs only the version its flow published, so that editing the board changes nothing it does: publish one first"

// A behaviour turned on that runs a flow, of a struct live and shared: the
// struct, its store and name, and what fires it.
type flowBehaviour struct {
	id, structID, store int64
	structName          string
	states, fields      []string
}

// The behaviours turned on that run the flow, in the order they were added.
func flowBehaviours(ctx context.Context, q rowsQuerier, flow int64) ([]flowBehaviour, error) {
	var out []flowBehaviour
	err := scanAll(ctx, q, `SELECT b.id, b.struct_id, o.id, s.name, b.states, b.fields FROM behaviours b
			JOIN flows s ON s.id = b.struct_id AND s.deleted_at IS NULL
			JOIN objects o ON o.flow_id = b.struct_id AND o.parent_id IS NULL AND o.owner_id IS NULL AND o.store_id = o.id
		WHERE b.flow_id = ? AND b.enabled ORDER BY b.id`, func(rows *sql.Rows) error {
		var b flowBehaviour
		var states, fields []byte
		if err := rows.Scan(&b.id, &b.structID, &b.store, &b.structName, &states, &fields); err != nil {
			return err
		}
		if err := json.Unmarshal(states, &b.states); err != nil {
			return err
		}
		if err := json.Unmarshal(fields, &b.fields); err != nil {
			return err
		}
		out = append(out, b)
		return nil
	}, flow)
	return out, err
}

// Why the flow can't publish the version, if it can't: a behaviour turned
// on runs the version published, which then may change nothing here
// either.
func behaviourPublishRefusal(ctx context.Context, tx *sql.Tx, flow, version int64) (string, error) {
	bs, err := flowBehaviours(ctx, tx, flow)
	if err != nil || len(bs) == 0 {
		return "", err
	}
	var body []byte
	var s snapshot
	if err := tx.QueryRowContext(ctx, "SELECT snapshot FROM flow_versions WHERE id = ?", version).Scan(&body); err != nil {
		return "", err
	}
	if err := json.Unmarshal(body, &s); err != nil {
		return "", err
	}
	for _, b := range bs {
		if msg := behaviourProblemText(s, b.store, b.structName); msg != "" {
			return fmt.Sprintf("%s It can't be published while the behaviour is on, as the behaviour runs the version published: turn the behaviour off in the panel of %s first.", msg, quote(b.structName)), nil
		}
	}
	return "", nil
}

// Why the flow can't stop publishing a version, if it can't: a behaviour
// turned on runs the version published, and the board as it is may be
// halfway through an edit.
func behaviourUnpublishRefusal(ctx context.Context, q rowsQuerier, flow int64) (string, error) {
	bs, err := flowBehaviours(ctx, q, flow)
	if err != nil || len(bs) == 0 {
		return "", err
	}
	name := quote(bs[0].structName)
	return fmt.Sprintf("A behaviour of %s runs the version this flow published, so the flow keeps one: turn the behaviour off in the panel of %s first.", name, name), nil
}

// What keeps the flow's version published from running as a behaviour of
// store's struct, named structName, or that it publishes none; "" if
// nothing does.
func publishedBehaviourProblem(ctx context.Context, db *sql.DB, flow, store int64, structName string) (string, error) {
	var id *int64
	var board snapshot
	err := inTx(ctx, db, func(tx *sql.Tx) error {
		var err error
		id, board, err = publishedBoard(ctx, tx, flow)
		return err
	})
	switch {
	case err != nil:
		return "", err
	case id == nil:
		return behaviourUnpublished, nil
	}
	return behaviourProblemText(board, store, structName), nil
}

// The first of what keeps the board from running as a behaviour, as one
// sentence; "" if nothing does.
func behaviourProblemText(s snapshot, store int64, structName string) string {
	ps := behaviourProblems(s, store, structName)
	if len(ps) == 0 {
		return ""
	}
	return ps[0].msg
}

// Whom a behaviour's runs are for, or why it starts none: whoever added it,
// as they are in its project, while they may run its flow there; nobody
// without sign-in.
func behaviourRunner(ctx context.Context, db *sql.DB, signIn bool, by sql.NullInt64, project, flow int64) (*int64, string, error) {
	if !signIn {
		return nil, "", nil
	}
	if !by.Valid {
		return nil, "it was added before people signed in, so it is nobody's; whoever may change the struct turns it off and on again", nil
	}
	u, why, err := memberAs(ctx, db, by.Int64, project)
	if err != nil {
		return nil, "", err
	}
	if why != "" {
		return nil, "whoever added it " + why + "; whoever may change the struct turns it off and on again", nil
	}
	access, err := flowAccess(ctx, db, u, flow)
	if err != nil {
		return nil, "", err
	}
	if access != accessEdit {
		return nil, "whoever added it may no longer run its flow; whoever may change the struct turns it off and on again", nil
	}
	return &u.ID, "", nil
}

// Starts the runs of the firings due, every tick, until ctx is done.
func runBehaviours(ctx context.Context, db *sql.DB, eng *engine, tick time.Duration, signIn bool) {
	t := time.NewTicker(tick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := startDueFirings(ctx, db, eng, signIn); err != nil && ctx.Err() == nil {
				log.Printf("behaviours: %v", err)
			}
		}
	}
}

// Whether an earlier firing of the behaviour on the record than the one
// named is waiting or its run going, as a condition on the firing f.
const firingBehind = `EXISTS (SELECT 1 FROM behaviour_firings e LEFT JOIN runs r ON r.id = e.run_id
	WHERE e.behaviour_id = f.behaviour_id AND e.record_id = f.record_id AND e.id < f.id
		AND (e.status = '` + firingPending + `' OR (e.status = '` + firingStarted + `' AND r.status = '` + runRunning + `')))`

// Starts each firing due whose record has no earlier firing of its
// behaviour waiting or going.
func startDueFirings(ctx context.Context, db *sql.DB, eng *engine, signIn bool) error {
	var due []int64
	err := scanAll(ctx, db, `SELECT f.id FROM behaviour_firings f
		WHERE f.status = ? AND f.due_at <= CURRENT_TIMESTAMP(3) AND NOT `+firingBehind+` ORDER BY f.id LIMIT 100`,
		func(rows *sql.Rows) error {
			var id int64
			err := rows.Scan(&id)
			due = append(due, id)
			return err
		}, firingPending)
	if err != nil {
		return err
	}
	for _, id := range due {
		if err := startFiring(ctx, db, eng, signIn, id); err != nil && ctx.Err() == nil {
			log.Printf("behaviours: firing %d couldn't start: %v", id, err)
		}
	}
	return nil
}

// Starts the run of a firing waiting, claimed by locking its row as the
// run is recorded, so only one replica starts it; or marks it skipped,
// saying why it can't start. One another replica started or skipped, or
// whose record has an earlier firing of its behaviour waiting or going, is
// left be.
func startFiring(ctx context.Context, db *sql.DB, eng *engine, signIn bool, id int64) error {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var behaviourID, record, change, project, structID, flow int64
	var by sql.NullInt64
	var enabled, behind, byHand bool
	var structName string
	err = tx.QueryRowContext(ctx, `SELECT f.behaviour_id, f.record_id, f.change_id, f.by_hand, f.project_id, b.struct_id, b.flow_id, b.created_by, b.enabled, s.name
		FROM behaviour_firings f JOIN behaviours b ON b.id = f.behaviour_id JOIN flows s ON s.id = b.struct_id
		WHERE f.id = ? AND f.status = ? FOR UPDATE OF f`, id, firingPending).
		Scan(&behaviourID, &record, &change, &byHand, &project, &structID, &flow, &by, &enabled, &structName)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := tx.QueryRowContext(ctx, "SELECT "+firingBehind+" FROM behaviour_firings f WHERE f.id = ?", id).Scan(&behind); err != nil || behind {
		return err
	}
	skip := func(why string) error {
		if _, err := tx.ExecContext(ctx, "UPDATE behaviour_firings SET status = ?, reason = ? WHERE id = ?", firingSkipped, clipText(why, 1024), id); err != nil {
			return err
		}
		return tx.Commit()
	}
	if !enabled {
		return skip("the behaviour was turned off before it ran")
	}
	store, msg, err := structStore(ctx, tx, structID)
	if err != nil {
		return err
	}
	if msg != "" {
		return skip(msg)
	}
	who, why, err := behaviourRunner(ctx, db, signIn, by, project, flow)
	if err != nil {
		return err
	}
	if why != "" {
		return skip(why)
	}
	// One a person asked for brings the other system the record as it
	// stands now, its latest change, which it names from now on, so the
	// record's history lists it there.
	var content, state string
	if byHand {
		err = tx.QueryRowContext(ctx, "SELECT id, content, state FROM record_changes WHERE record_id = ? ORDER BY id DESC LIMIT 1", record).Scan(&change, &content, &state)
	} else {
		err = tx.QueryRowContext(ctx, "SELECT content, state FROM record_changes WHERE id = ? AND record_id = ?", change, record).Scan(&content, &state)
	}
	switch {
	case errors.Is(err, sql.ErrNoRows) && byHand:
		return skip("the record has no history to give it")
	case errors.Is(err, sql.ErrNoRows):
		return skip("the change that fired it was undone")
	}
	if err != nil {
		return err
	}
	var deleted bool
	if err := tx.QueryRowContext(ctx, "SELECT deleted_at IS NOT NULL FROM shared_records WHERE id = ?", record).Scan(&deleted); err != nil {
		return err
	}
	if deleted {
		return skip("the record was deleted")
	}
	// Never the board as it is, which newRun takes when nothing is published.
	var published bool
	if err := tx.QueryRowContext(ctx, "SELECT published_version_id IS NOT NULL FROM flows WHERE id = ?", flow).Scan(&published); err != nil {
		return err
	}
	if !published {
		return skip(behaviourUnpublished)
	}
	nr, err := newRun(ctx, tx, flow, nil, who, true)
	switch {
	case errors.Is(err, errProjectArchived):
		return skip(archivedRuns)
	case errors.Is(err, sql.ErrNoRows):
		return skip("its flow is in the trash")
	case err != nil:
		return err
	}
	if msg := behaviourProblemText(nr.board, store, structName); msg != "" {
		// What newRun recorded goes, the version it saved too.
		tx.Rollback()
		_, err := db.ExecContext(ctx, "UPDATE behaviour_firings SET status = ?, reason = ? WHERE id = ? AND status = ?", firingSkipped, clipText(msg, 1024), id, firingPending)
		return err
	}
	copied, _ := behaviourCopy(nr.board, store)
	if _, err := tx.ExecContext(ctx, "UPDATE runs SET behaviour_id = ? WHERE id = ?", behaviourID, nr.id); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO run_steps (run_id, process_name, kind, prompt, inputs, status, output, error, instructions, finished_at, project_id)
		VALUES (?, ?, ?, '', '[]', ?, '', '', '', CURRENT_TIMESTAMP(3), ?)`,
		nr.id, truncate("Given by a behaviour of "+structName, 255), kindInput, stepDone, nr.project)
	if err != nil {
		return err
	}
	step, err := res.LastInsertId()
	if err != nil {
		return err
	}
	if err := insertRunObject(ctx, tx, nr.id, step, copied.ID, copied.Name, state, content); err != nil {
		return err
	}
	given := value{content: content}
	for _, st := range nr.board.States {
		if st.Object == copied.ID && st.Name == state {
			given.state = st.ID
		}
	}
	if _, err := tx.ExecContext(ctx, "UPDATE behaviour_firings SET status = ?, run_id = ?, change_id = ? WHERE id = ?", firingStarted, nr.id, change, id); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	eng.start(nr, flow, map[int64]value{copied.ID: given})
	return nil
}

// The firings of the behaviours named, or on the record named, as u sees
// their flows, in the order they were fired, by the query's condition on
// f, a firing, and its arguments.
func loadFirings(ctx context.Context, db *sql.DB, u *user, where string, args ...any) ([]behaviourFiring, error) {
	var out []behaviourFiring
	err := scanAll(ctx, db, `SELECT f.id, f.behaviour_id, b.flow_id, fl.name, f.record_id, f.change_id, f.by_hand, `+userLabelColumn("f.fired_by")+`,
			f.status, f.reason, f.run_id, COALESCE(r.status, ''), f.created_at
		FROM behaviour_firings f JOIN behaviours b ON b.id = f.behaviour_id JOIN flows fl ON fl.id = b.flow_id LEFT JOIN runs r ON r.id = f.run_id
		WHERE `+where, func(rows *sql.Rows) error {
		var x behaviourFiring
		var flow int64
		if err := rows.Scan(&x.ID, &x.Behaviour, &flow, &x.FlowName, &x.Record, &x.Change, &x.ByHand, &x.FiredBy, &x.Status, &x.Reason, &x.Run, &x.RunStatus, &x.At); err != nil {
			return err
		}
		x.Flow = &flow
		out = append(out, x)
		return nil
	}, args...)
	if err != nil {
		return nil, err
	}
	seen := map[int64]bool{}
	for i := range out {
		f := &out[i]
		ok, known := seen[*f.Flow]
		if !known {
			access, err := flowAccess(ctx, db, u, *f.Flow)
			if err != nil {
				return nil, err
			}
			ok = access != ""
			seen[*f.Flow] = ok
		}
		if !ok {
			f.Flow, f.FlowName = nil, ""
		}
	}
	return out, nil
}

// The behaviours of the struct, as u sees them: each with whose its runs
// are, why its firings wouldn't start now, if so, and its latest firings.
func loadBehaviours(ctx context.Context, db *sql.DB, u *user, signIn bool, structID int64) ([]behaviour, error) {
	type row struct {
		b       behaviour
		by      sql.NullInt64
		project int64
		trashed bool
	}
	var rows []row
	err := scanAll(ctx, db, `SELECT b.id, b.struct_id, b.flow_id, f.name, f.deleted_at IS NOT NULL, b.states, b.fields, b.enabled, b.created_by, `+userLabelColumn("b.created_by")+`, b.project_id
		FROM behaviours b JOIN flows f ON f.id = b.flow_id WHERE b.struct_id = ? ORDER BY b.id`, func(rs *sql.Rows) error {
		var x row
		var states, fields []byte
		if err := rs.Scan(&x.b.ID, &x.b.Struct, &x.b.Flow, &x.b.FlowName, &x.trashed, &states, &fields, &x.b.Enabled, &x.by, &x.b.By, &x.project); err != nil {
			return err
		}
		if err := json.Unmarshal(states, &x.b.States); err != nil {
			return err
		}
		if err := json.Unmarshal(fields, &x.b.Fields); err != nil {
			return err
		}
		rows = append(rows, x)
		return nil
	}, structID)
	if err != nil {
		return nil, err
	}
	out := []behaviour{}
	if len(rows) == 0 {
		return out, nil
	}
	store, msg, err := structStore(ctx, db, structID)
	if err != nil {
		return nil, err
	}
	structName := flowNameOf(ctx, db, structID)
	for _, x := range rows {
		b := x.b
		access, err := flowAccess(ctx, db, u, b.Flow)
		if err != nil {
			return nil, err
		}
		if access == "" {
			b.FlowName, b.Hidden = "", true
		}
		switch {
		case msg != "":
			b.Problem = msg
		case x.trashed:
			b.Problem = "its flow is in the trash, so it runs nothing until the flow is restored"
		default:
			_, why, err := behaviourRunner(ctx, db, signIn, x.by, x.project, b.Flow)
			if err != nil {
				return nil, err
			}
			b.Problem = why
			if why == "" {
				if b.Problem, err = publishedBehaviourProblem(ctx, db, b.Flow, store, structName); err != nil {
					return nil, err
				}
			}
		}
		if b.Latest, err = loadFirings(ctx, db, u, "f.behaviour_id = ? ORDER BY f.id DESC LIMIT ?", b.ID, behaviourLatest); err != nil {
			return nil, err
		}
		if b.Latest == nil {
			b.Latest = []behaviourFiring{}
		}
		out = append(out, b)
	}
	return out, nil
}

// A flow a behaviour of the struct may run, and why it can't be one, if it
// can't.
type behaviourFlow struct {
	ID      int64  `json:"id"`
	Name    string `json:"name"`
	Problem string `json:"problem,omitempty"`
}

// The job flows of the store's project with a copy of its struct on their
// top board, as it is or in the version they published, that u may run,
// by name, each with why it can't be a behaviour, if it can't.
func behaviourFlows(ctx context.Context, db *sql.DB, u *user, store int64, structName string) ([]behaviourFlow, error) {
	project, err := objectProject(ctx, db, store)
	if err != nil {
		return nil, err
	}
	var ids []int64
	err = scanAll(ctx, db, `SELECT f.id FROM flows f WHERE f.project_id = ? AND `+liveFlows+` AND NOT f.is_struct AND NOT f.module AND (
			EXISTS (SELECT 1 FROM objects o WHERE o.flow_id = f.id AND o.store_id = ? AND o.parent_id IS NULL AND o.owner_id IS NULL)
			OR EXISTS (SELECT 1 FROM flow_versions v WHERE v.id = f.published_version_id
				AND JSON_CONTAINS(JSON_EXTRACT(v.snapshot, '$.objects[*].store'), CAST(? AS JSON))))
		ORDER BY f.name, f.id`, func(rows *sql.Rows) error {
		var id int64
		err := rows.Scan(&id)
		ids = append(ids, id)
		return err
	}, project, store, strconv.FormatInt(store, 10))
	if err != nil {
		return nil, err
	}
	out := []behaviourFlow{}
	for _, id := range ids {
		access, err := flowAccess(ctx, db, u, id)
		if err != nil {
			return nil, err
		}
		if access != accessEdit {
			continue
		}
		f := behaviourFlow{ID: id, Name: flowNameOf(ctx, db, id)}
		if f.Problem, err = publishedBehaviourProblem(ctx, db, id, store, structName); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, nil
}

// A behaviour as a request adds or changes it.
type behaviourEdit struct {
	Flow    int64    `json:"flow"`
	States  []string `json:"states"`
	Fields  []string `json:"fields"`
	Enabled *bool    `json:"enabled"`
}

// Checks a behaviour of the struct whose store is given against what the
// struct has and what its flow is, giving it back with its states and
// fields each once in the struct's order, or saying what is wrong with it.
// One turned on, on, needs its flow's version published to run as one; one
// turned off runs nothing, so turning one off is never refused for its
// flow's version.
func checkBehaviour(ctx context.Context, db *sql.DB, structID, store int64, e behaviourEdit, on bool) (behaviourEdit, string, error) {
	var project, of int64
	var isStructFlow, module, trashed bool
	err := db.QueryRowContext(ctx, "SELECT project_id, is_struct, module, deleted_at IS NOT NULL FROM flows WHERE id = ?", e.Flow).
		Scan(&project, &isStructFlow, &module, &trashed)
	if errors.Is(err, sql.ErrNoRows) {
		return e, "name the flow it runs", nil
	}
	if err != nil {
		return e, "", err
	}
	if err := db.QueryRowContext(ctx, "SELECT project_id FROM flows WHERE id = ?", structID).Scan(&of); err != nil {
		return e, "", err
	}
	switch {
	case project != of:
		return e, "name the flow it runs", nil
	case trashed:
		// Only a body naming no flow reaches here with one in the trash.
		return e, "its flow is in the trash: restore it first", nil
	}
	if isStructFlow || module {
		return e, "a behaviour runs a job flow, not a struct or a procedure", nil
	}
	var states []string
	err = scanAll(ctx, db, "SELECT name FROM object_states WHERE object_id = ? ORDER BY id", func(rows *sql.Rows) error {
		var name string
		err := rows.Scan(&name)
		states = append(states, name)
		return err
	}, store)
	if err != nil {
		return e, "", err
	}
	fields, err := recordFields(ctx, db, store)
	if err != nil {
		return e, "", err
	}
	pick := func(what string, named, has []string) ([]string, string) {
		out := []string{}
		for _, n := range named {
			if !slices.Contains(has, n) {
				return nil, fmt.Sprintf("the struct has no %s %s", what, quote(n))
			}
		}
		for _, h := range has {
			if slices.Contains(named, h) && !slices.Contains(out, h) {
				out = append(out, h)
			}
		}
		return out, ""
	}
	var msg string
	if e.States, msg = pick("state", e.States, states); msg != "" {
		return e, msg, nil
	}
	if e.Fields, msg = pick("field", e.Fields, fields); msg != "" {
		return e, msg, nil
	}
	if !on {
		return e, "", nil
	}
	msg, err = publishedBehaviourProblem(ctx, db, e.Flow, store, flowNameOf(ctx, db, structID))
	return e, msg, err
}

// The struct a request's path names and its store, or false once it has
// answered: one that isn't shared keeps no records, so takes no behaviours.
func behaviourStruct(w http.ResponseWriter, r *http.Request, db *sql.DB) (int64, int64, string, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.Error(w, "invalid id", http.StatusBadRequest)
		return 0, 0, "", false
	}
	s, err := isStruct(r.Context(), db, id)
	if err != nil {
		serverError(w, err)
		return 0, 0, "", false
	}
	if !s {
		http.Error(w, "it is not a struct", http.StatusBadRequest)
		return 0, 0, "", false
	}
	store, msg, err := structStore(r.Context(), db, id)
	if err != nil {
		serverError(w, err)
		return 0, 0, "", false
	}
	return id, store, msg, true
}

func registerBehaviourRoutes(mux *http.ServeMux, db *sql.DB, signIn bool) {
	// The struct's behaviours, and the flows whoever asks may pick for one,
	// with why the struct takes none, if it doesn't.
	mux.HandleFunc("GET /api/structs/{id}/behaviours", func(w http.ResponseWriter, r *http.Request) {
		id, store, msg, ok := behaviourStruct(w, r, db)
		if !ok {
			return
		}
		ctx := r.Context()
		bs, err := loadBehaviours(ctx, db, requestUser(r), signIn, id)
		if err != nil {
			serverError(w, err)
			return
		}
		// A copy's panel lists the behaviours alone, ?flows=0.
		flows := []behaviourFlow{}
		if msg == "" && r.URL.Query().Get("flows") != "0" {
			if flows, err = behaviourFlows(ctx, db, requestUser(r), store, flowNameOf(ctx, db, id)); err != nil {
				serverError(w, err)
				return
			}
		}
		writeJSON(w, http.StatusOK, struct {
			Behaviours []behaviour     `json:"behaviours"`
			Flows      []behaviourFlow `json:"flows"`
			Problem    string          `json:"problem,omitempty"`
		}{bs, flows, msg})
	})

	// Adds a behaviour to the struct, {"flow": 1, "states": ["in progress"],
	// "fields": [], "enabled": true}, its runs whoever adds it's.
	mux.HandleFunc("POST /api/structs/{id}/behaviours", func(w http.ResponseWriter, r *http.Request) {
		id, store, msg, ok := behaviourStruct(w, r, db)
		if !ok {
			return
		}
		if msg != "" {
			http.Error(w, msg, http.StatusBadRequest)
			return
		}
		var e behaviourEdit
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&e); err != nil {
			http.Error(w, "invalid JSON: "+err.Error(), http.StatusBadRequest)
			return
		}
		ctx := r.Context()
		enabled := e.Enabled == nil || *e.Enabled
		e, msg, err := checkBehaviour(ctx, db, id, store, e, enabled)
		if err != nil {
			serverError(w, err)
			return
		}
		if msg != "" {
			http.Error(w, msg, http.StatusBadRequest)
			return
		}
		states, _ := json.Marshal(e.States)
		fields, _ := json.Marshal(e.Fields)
		// In the struct's project, which is the request's.
		res, err := db.ExecContext(ctx, `INSERT INTO behaviours (project_id, struct_id, flow_id, states, fields, enabled, created_by)
			SELECT project_id, id, ?, ?, ?, ?, ? FROM flows WHERE id = ?`, e.Flow, states, fields, enabled, requestUserID(r), id)
		if err != nil {
			serverError(w, err)
			return
		}
		added, err := res.LastInsertId()
		if err != nil {
			serverError(w, err)
			return
		}
		auditChange(r, "behaviour.add", "behaviour %d of struct %d, running flow %d", added, id, e.Flow)
		writeBehaviour(w, r, db, signIn, id, added, http.StatusCreated)
	})

	// The behaviour of the struct the path names, or false once it has
	// answered.
	behaviourOf := func(w http.ResponseWriter, r *http.Request) (int64, int64, int64, bool) {
		id, store, _, ok := behaviourStruct(w, r, db)
		if !ok {
			return 0, 0, 0, false
		}
		b, err := strconv.ParseInt(r.PathValue("behaviour"), 10, 64)
		if err != nil {
			http.Error(w, "invalid behaviour", http.StatusBadRequest)
			return 0, 0, 0, false
		}
		var of int64
		err = db.QueryRowContext(r.Context(), "SELECT struct_id FROM behaviours WHERE id = ?", b).Scan(&of)
		if errors.Is(err, sql.ErrNoRows) || err == nil && of != id {
			http.Error(w, "no such behaviour", http.StatusNotFound)
			return 0, 0, 0, false
		}
		if err != nil {
			serverError(w, err)
			return 0, 0, 0, false
		}
		return id, store, b, true
	}

	// Changes a behaviour, as POST adds one, or with {"enabled": false} or
	// true alone turns it off or on as it is; its runs become whoever
	// changes the flow it runs, or turns it on, 's. One turned off fires
	// nothing, and what it fired before is skipped rather than started.
	mux.HandleFunc("PUT /api/structs/{id}/behaviours/{behaviour}", func(w http.ResponseWriter, r *http.Request) {
		id, store, b, ok := behaviourOf(w, r)
		if !ok {
			return
		}
		if _, msg, err := structStore(r.Context(), db, id); err != nil {
			serverError(w, err)
			return
		} else if msg != "" {
			http.Error(w, msg, http.StatusBadRequest)
			return
		}
		var e behaviourEdit
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&e); err != nil {
			http.Error(w, "invalid JSON: "+err.Error(), http.StatusBadRequest)
			return
		}
		ctx := r.Context()
		// Whether it is on once changed: as the body says, else as it was.
		var was bool
		var flowWas int64
		var statesWas, fieldsWas []byte
		if err := db.QueryRowContext(ctx, "SELECT enabled, flow_id, states, fields FROM behaviours WHERE id = ?", b).Scan(&was, &flowWas, &statesWas, &fieldsWas); err != nil {
			serverError(w, err)
			return
		}
		on := was
		if e.Enabled != nil {
			on = *e.Enabled
		}
		var states, fields []string
		if err := json.Unmarshal(statesWas, &states); err != nil {
			serverError(w, err)
			return
		}
		if err := json.Unmarshal(fieldsWas, &fields); err != nil {
			serverError(w, err)
			return
		}
		// A body naming no flow only turns it on or off, as it is, so it
		// names no flow in the trash, which guardFlows would turn away.
		if e.Flow == 0 {
			e.Flow, e.States, e.Fields = flowWas, states, fields
		}
		// Turning one off as it is, the way out of what it holds its flow
		// to, is never refused, whatever became of its flow, in the trash,
		// or of the struct's states and fields since.
		asIs := e.Flow == flowWas && slices.Equal(e.States, states) && slices.Equal(e.Fields, fields)
		if on || !asIs {
			var msg string
			var err error
			if e, msg, err = checkBehaviour(ctx, db, id, store, e, on); err != nil {
				serverError(w, err)
				return
			} else if msg != "" {
				http.Error(w, msg, http.StatusBadRequest)
				return
			}
		}
		err := inTx(ctx, db, func(tx *sql.Tx) error {
			var flow int64
			var enabled bool
			if err := tx.QueryRowContext(ctx, "SELECT flow_id, enabled FROM behaviours WHERE id = ? FOR UPDATE", b).Scan(&flow, &enabled); err != nil {
				return err
			}
			states, _ := json.Marshal(e.States)
			fields, _ := json.Marshal(e.Fields)
			if _, err := tx.ExecContext(ctx, "UPDATE behaviours SET flow_id = ?, states = ?, fields = ?, enabled = ? WHERE id = ?",
				e.Flow, states, fields, on, b); err != nil {
				return err
			}
			if e.Flow != flow || on && !enabled {
				if _, err := tx.ExecContext(ctx, "UPDATE behaviours SET created_by = ? WHERE id = ?", requestUserID(r), b); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			serverError(w, err)
			return
		}
		auditChange(r, "behaviour.change", "behaviour %d of struct %d, running flow %d", b, id, e.Flow)
		writeBehaviour(w, r, db, signIn, id, b, http.StatusOK)
	})

	// Removes a behaviour, with what it fired; its runs going go on, storing
	// nothing.
	mux.HandleFunc("DELETE /api/structs/{id}/behaviours/{behaviour}", func(w http.ResponseWriter, r *http.Request) {
		id, _, b, ok := behaviourOf(w, r)
		if !ok {
			return
		}
		if _, err := db.ExecContext(r.Context(), "DELETE FROM behaviours WHERE id = ?", b); err != nil {
			serverError(w, err)
			return
		}
		auditChange(r, "behaviour.remove", "behaviour %d of struct %d", b, id)
		w.WriteHeader(http.StatusNoContent)
	})

	// Runs behaviours of the struct on records of it a person ticked on the
	// Records page, {"ids": [3, 4], "behaviours": [1]}, every behaviour
	// turned on when it names none, whatever fires them, each run given the
	// record as it stands as it starts, to bring the other system up to
	// date. Only a behaviour turned on that could run now is taken. Its runs
	// are its own, as a hand edit firing it would start them; see
	// fireByHand. Says how many records they were noted on, as runs start
	// once the sweep comes to them.
	mux.HandleFunc("POST /api/structs/{id}/records/behaviours", func(w http.ResponseWriter, r *http.Request) {
		id, store, msg, ok := behaviourStruct(w, r, db)
		if !ok {
			return
		}
		if msg != "" {
			http.Error(w, msg, http.StatusBadRequest)
			return
		}
		var body struct {
			IDs        []int64 `json:"ids"`
			Behaviours []int64 `json:"behaviours"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil {
			http.Error(w, "invalid JSON: "+err.Error(), http.StatusBadRequest)
			return
		}
		if len(body.IDs) == 0 {
			http.Error(w, "name the records to run the behaviours on", http.StatusBadRequest)
			return
		}
		ctx := r.Context()
		bs, err := loadBehaviours(ctx, db, requestUser(r), signIn, id)
		if err != nil {
			serverError(w, err)
			return
		}
		var picked []int64
		for _, b := range bs {
			if len(body.Behaviours) == 0 && b.Enabled || slices.Contains(body.Behaviours, b.ID) {
				picked = append(picked, b.ID)
			}
		}
		for _, n := range body.Behaviours {
			if !slices.Contains(picked, n) {
				http.Error(w, "no such behaviour", http.StatusNotFound)
				return
			}
		}
		if len(picked) == 0 {
			http.Error(w, "the struct has no behaviour turned on", http.StatusBadRequest)
			return
		}
		for _, b := range bs {
			if !slices.Contains(picked, b.ID) {
				continue
			}
			label := quote(b.FlowName)
			if b.Hidden {
				label = "a flow you don't see"
			}
			switch {
			case !b.Enabled:
				http.Error(w, fmt.Sprintf("the behaviour running %s is off: turn it on first", label), http.StatusBadRequest)
				return
			case b.Problem != "":
				http.Error(w, fmt.Sprintf("the behaviour running %s can't run: %s", label, b.Problem), http.StatusBadRequest)
				return
			}
		}
		if n := len(body.IDs) * len(picked); n > maxHandFirings {
			http.Error(w, fmt.Sprintf("that would start %d runs; start at most %d at once, ticking fewer records or behaviours", n, maxHandFirings), http.StatusBadRequest)
			return
		}
		records, err := fireByHand(ctx, db, store, body.IDs, picked, requestUserID(r))
		if err != nil {
			serverError(w, err)
			return
		}
		auditChange(r, "behaviour.fire", "behaviours %v of struct %d run by hand on %d records", picked, id, records)
		writeJSON(w, http.StatusOK, map[string]int{"records": records, "runs": records * len(picked)})
	})
}

// Answers with the struct's behaviour as its panel lists it.
func writeBehaviour(w http.ResponseWriter, r *http.Request, db *sql.DB, signIn bool, structID, id int64, status int) {
	bs, err := loadBehaviours(r.Context(), db, requestUser(r), signIn, structID)
	if err != nil {
		serverError(w, err)
		return
	}
	for _, b := range bs {
		if b.ID == id {
			writeJSON(w, status, b)
			return
		}
	}
	http.Error(w, "no such behaviour", http.StatusNotFound)
}

// The OPL sentences saying what triggers each behaviour of store's struct
// turned on, for the board of a copy of it, by its quoted name: the flow
// it runs named when u sees it, or nobody signs in; nil u, an agent's
// prompt, names every one.
func behaviourSentences(ctx context.Context, db *sql.DB, u *user, signIn bool) func(store int64, name string) []string {
	cache := map[int64][]string{}
	return func(store int64, name string) []string {
		if s, ok := cache[store]; ok {
			return s
		}
		var out []string
		_ = scanAll(ctx, db, `SELECT b.flow_id, f.name, b.states, b.fields FROM behaviours b
				JOIN flows f ON f.id = b.flow_id AND f.deleted_at IS NULL JOIN flows s ON s.id = b.struct_id AND s.deleted_at IS NULL
			WHERE b.struct_id = (SELECT o.flow_id FROM objects o WHERE o.id = ?) AND b.enabled ORDER BY b.id`, func(rows *sql.Rows) error {
			var flow int64
			var flowName string
			var states, fields []byte
			var b struct{ states, fields []string }
			if err := rows.Scan(&flow, &flowName, &states, &fields); err != nil {
				return err
			}
			if json.Unmarshal(states, &b.states) != nil || json.Unmarshal(fields, &b.fields) != nil {
				return nil
			}
			what := "a behaviour of its struct, " + quote(flowName) + ","
			if signIn && u != nil {
				if access, err := flowAccess(ctx, db, u, flow); err != nil || access == "" {
					what = "a behaviour of its struct,"
				}
			}
			const tail = " which tells another system and changes nothing here."
			quoted := func(names []string) string {
				q := make([]string, len(names))
				for i, n := range names {
					q[i] = quote(n)
				}
				return strings.Join(q, " or ")
			}
			if len(b.states) > 0 {
				out = append(out, fmt.Sprintf("%s entering %s triggers %s%s", name, quoted(b.states), what, tail))
			}
			if len(b.fields) > 0 {
				out = append(out, fmt.Sprintf("A change of %s's %s triggers %s%s", name, quoted(b.fields), what, tail))
			}
			if len(b.states) == 0 && len(b.fields) == 0 {
				out = append(out, fmt.Sprintf("Any change of %s triggers %s%s", name, what, tail))
			}
			return nil
		}, store)
		cache[store] = out
		return out
	}
}
