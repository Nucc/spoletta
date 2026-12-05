package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// An attribute is something an OPM object exhibits, such as a ticket's
// subject. Its definition says what it holds. An agent process generating an
// object with attributes must reply with a JSON object holding exactly those
// attributes, so what it generates has a known shape.
type attribute struct {
	ID         int64  `json:"id"`
	Object     int64  `json:"object"`
	Name       string `json:"name"`
	Definition string `json:"definition"`
	// No two values a persistent object stores share this attribute's value.
	Unique bool `json:"unique"`
	// Holds the path of a file the process wrote in its step's files
	// directory, which must exist.
	File bool `json:"file"`
	// What it holds, none for any JSON value, and for text a pattern the
	// whole of it matches; see attribute_types.go.
	Type    string `json:"type,omitempty"`
	Pattern string `json:"pattern,omitempty"`
	// The attribute of a module's object it is a copy of; see modules.go.
	Source *int64 `json:"source,omitempty"`
	// The shared struct's object whose records it refers to, by their
	// unique value; see references.go.
	Ref *int64 `json:"ref,omitempty"`
	// That struct's name as a version was saved, which its diff shows.
	RefName string `json:"refName,omitempty"`
}

// What's wrong with an attribute of the request's project referring to the
// records of ref, as checkRef says, and a struct of another project is none
// to it, whoever asks (see board_projects.go); the attribute is in that
// project, as guardFlows keeps it.
func checkRefHere(r *http.Request, db *sql.DB, ref *int64, unique bool) (string, error) {
	other, err := objectElsewhere(r.Context(), db, requestProject(r), ref)
	if err != nil || other {
		return "an attribute refers to the records of a struct", err
	}
	return checkRef(r.Context(), db, requestUser(r), ref, unique)
}

func registerAttributeRoutes(mux *http.ServeMux, db *sql.DB) {
	mux.HandleFunc("POST /api/objects/{id}/attributes", func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil {
			http.Error(w, "invalid id", http.StatusBadRequest)
			return
		}
		var a attribute
		if err := json.NewDecoder(r.Body).Decode(&a); err != nil {
			http.Error(w, "invalid JSON: "+err.Error(), http.StatusBadRequest)
			return
		}
		a.Object = id
		if a.Name = strings.TrimSpace(a.Name); a.Name == "" {
			http.Error(w, "name is required", http.StatusBadRequest)
			return
		}
		if !ownObject(w, r, db, id) {
			return
		}
		if msg, err := checkAttribute(r.Context(), db, id, func(o *structObject) {
			o.attrs = append(o.attrs, attribute{ID: 1 << 62, Object: id, Name: a.Name})
		}); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				http.Error(w, "object not found", http.StatusBadRequest)
				return
			}
			serverError(w, err)
			return
		} else if msg != "" {
			http.Error(w, msg, http.StatusBadRequest)
			return
		}
		if a.Unique {
			var owned bool
			if err := db.QueryRowContext(r.Context(), "SELECT owner_id IS NOT NULL FROM objects WHERE id = ?", id).Scan(&owned); err != nil {
				serverError(w, err)
				return
			}
			if owned {
				http.Error(w, "only an object on a board is stored, so only its own attributes can be unique", http.StatusBadRequest)
				return
			}
		}

		if msg, err := checkRefHere(r, db, a.Ref, a.Unique); err != nil {
			serverError(w, err)
			return
		} else if msg != "" {
			http.Error(w, msg, http.StatusBadRequest)
			return
		}
		if msg := checkAttributeType(&a); msg != "" {
			http.Error(w, msg, http.StatusBadRequest)
			return
		}
		res, err := db.ExecContext(r.Context(), `INSERT INTO object_attributes (object_id, name, definition, is_unique, is_file, ref_id, value_type, value_pattern, project_id)
			SELECT id, ?, ?, ?, ?, ?, ?, ?, project_id FROM objects WHERE id = ?`,
			a.Name, a.Definition, a.Unique, a.File, a.Ref, a.Type, a.Pattern, a.Object)
		var added int64
		if err == nil {
			added, err = res.RowsAffected()
		}
		switch {
		case mysqlErrorIs(err, mysqlErrDuplicate):
			http.Error(w, "the object already has an attribute named "+a.Name, http.StatusConflict)
			return
		case mysqlErrorIs(err, mysqlErrForeignKey) || (err == nil && added == 0):
			http.Error(w, "object not found", http.StatusBadRequest)
			return
		case err != nil:
			serverError(w, err)
			return
		}
		if a.ID, err = res.LastInsertId(); err != nil {
			serverError(w, err)
			return
		}
		if !propagateFrom(w, r, db, id, false) {
			return
		}
		writeJSON(w, http.StatusCreated, a)
	})

	mux.HandleFunc("PATCH /api/attributes/{id}", func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil {
			http.Error(w, "invalid id", http.StatusBadRequest)
			return
		}
		var patch struct {
			Name       *string `json:"name"`
			Definition *string `json:"definition"`
			Unique     *bool   `json:"unique"`
			File       *bool   `json:"file"`
			// A struct's object id, or 0 for none; absent keeps it.
			Ref *int64 `json:"ref"`
			// "" for any value; a type other than text drops the pattern.
			Type    *string `json:"type"`
			Pattern *string `json:"pattern"`
		}
		if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
			http.Error(w, "invalid JSON: "+err.Error(), http.StatusBadRequest)
			return
		}
		if patch.Name != nil {
			if *patch.Name = strings.TrimSpace(*patch.Name); *patch.Name == "" {
				http.Error(w, "name must not be empty", http.StatusBadRequest)
				return
			}
		}
		object, err := objectOfAttribute(r.Context(), db, id)
		if err != nil {
			serverError(w, err)
			return
		}
		if !ownObject(w, r, db, object) {
			return
		}
		if patch.Name != nil || isTrue(patch.Unique) {
			var object int64
			var owned bool
			err := db.QueryRowContext(r.Context(), "SELECT a.object_id, o.owner_id IS NOT NULL FROM object_attributes a JOIN objects o ON o.id = a.object_id WHERE a.id = ?", id).
				Scan(&object, &owned)
			if errors.Is(err, sql.ErrNoRows) {
				http.Error(w, "attribute not found", http.StatusNotFound)
				return
			}
			if err != nil {
				serverError(w, err)
				return
			}
			if owned && isTrue(patch.Unique) {
				http.Error(w, "only an object on a board is stored, so only its own attributes can be unique", http.StatusBadRequest)
				return
			}
			if patch.Name != nil {
				msg, err := checkAttribute(r.Context(), db, object, func(o *structObject) {
					for i := range o.attrs {
						if o.attrs[i].ID == id {
							o.attrs[i].Name = *patch.Name
						}
					}
				})
				if err != nil {
					serverError(w, err)
					return
				}
				if msg != "" {
					http.Error(w, msg, http.StatusBadRequest)
					return
				}
			}
		}
		if isTrue(patch.Unique) && patch.Ref == nil {
			var refers bool
			if err := db.QueryRowContext(r.Context(), "SELECT ref_id IS NOT NULL FROM object_attributes WHERE id = ?", id).Scan(&refers); err != nil && !errors.Is(err, sql.ErrNoRows) {
				serverError(w, err)
				return
			}
			if refers {
				http.Error(w, "an attribute referring to records can't be unique too", http.StatusBadRequest)
				return
			}
		}
		// Its type as it will be, checked against whether it will hold a
		// file or refer to records.
		var typed attribute
		err = db.QueryRowContext(r.Context(), "SELECT is_file, ref_id, value_type, value_pattern FROM object_attributes WHERE id = ?", id).
			Scan(&typed.File, &typed.Ref, &typed.Type, &typed.Pattern)
		if errors.Is(err, sql.ErrNoRows) {
			http.Error(w, "attribute not found", http.StatusNotFound)
			return
		}
		if err != nil {
			serverError(w, err)
			return
		}
		// A file or a reference has no type, so becoming one drops it, the
		// text a new attribute starts as too, unless the change names one.
		if patch.File != nil {
			typed.File = *patch.File
			if typed.File && patch.Type == nil {
				typed.Type, typed.Pattern = typeAny, ""
			}
		}
		if patch.Ref != nil {
			typed.Ref = nil
			if *patch.Ref != 0 {
				typed.Ref = patch.Ref
				if patch.Type == nil {
					typed.Type, typed.Pattern = typeAny, ""
				}
			}
		}
		if patch.Type != nil {
			typed.Type = *patch.Type
			if typed.Type != typeText {
				typed.Pattern = ""
			}
		}
		if patch.Pattern != nil {
			typed.Pattern = *patch.Pattern
		}
		if msg := checkAttributeType(&typed); msg != "" {
			http.Error(w, msg, http.StatusBadRequest)
			return
		}
		if patch.Ref != nil {
			var unique bool
			if err := db.QueryRowContext(r.Context(), "SELECT is_unique FROM object_attributes WHERE id = ?", id).Scan(&unique); err != nil {
				serverError(w, err)
				return
			}
			if patch.Unique != nil {
				unique = *patch.Unique
			}
			ref := patch.Ref
			if *ref == 0 {
				ref = nil
			}
			if msg, err := checkRefHere(r, db, ref, unique); err != nil {
				serverError(w, err)
				return
			} else if msg != "" {
				http.Error(w, msg, http.StatusBadRequest)
				return
			}
			if _, err := db.ExecContext(r.Context(), "UPDATE object_attributes SET ref_id = ? WHERE id = ?", ref, id); err != nil {
				serverError(w, err)
				return
			}
		}
		_, err = db.ExecContext(r.Context(),
			"UPDATE object_attributes SET name = COALESCE(?, name), definition = COALESCE(?, definition), is_unique = COALESCE(?, is_unique), is_file = COALESCE(?, is_file), value_type = ?, value_pattern = ? WHERE id = ?",
			patch.Name, patch.Definition, patch.Unique, patch.File, typed.Type, typed.Pattern, id)
		if mysqlErrorIs(err, mysqlErrDuplicate) {
			http.Error(w, "the object already has an attribute named "+*patch.Name, http.StatusConflict)
			return
		}
		if err != nil {
			serverError(w, err)
			return
		}
		if !propagateFrom(w, r, db, object, false) {
			return
		}

		var a attribute
		err = db.QueryRowContext(r.Context(), "SELECT id, object_id, name, definition, is_unique, is_file, ref_id, value_type, value_pattern FROM object_attributes WHERE id = ?", id).
			Scan(&a.ID, &a.Object, &a.Name, &a.Definition, &a.Unique, &a.File, &a.Ref, &a.Type, &a.Pattern)
		if errors.Is(err, sql.ErrNoRows) {
			http.Error(w, "attribute not found", http.StatusNotFound)
			return
		}
		if err != nil {
			serverError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, a)
	})

	mux.HandleFunc("DELETE /api/attributes/{id}", func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil {
			http.Error(w, "invalid id", http.StatusBadRequest)
			return
		}
		object, err := objectOfAttribute(r.Context(), db, id)
		if err != nil {
			serverError(w, err)
			return
		}
		if !ownObject(w, r, db, object) {
			return
		}
		if _, err := db.ExecContext(r.Context(), "DELETE FROM object_attributes WHERE id = ?", id); err != nil {
			serverError(w, err)
			return
		}
		if !propagateFrom(w, r, db, object, false) {
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

// Says what is wrong with the structure of the object's flow once change is
// made to the object, if anything.
func checkAttribute(ctx context.Context, db *sql.DB, object int64, change func(*structObject)) (string, error) {
	s, _, err := structureOf(ctx, db, object)
	if err != nil {
		return "", err
	}
	if o := s[object]; o != nil {
		change(o)
	}
	return s.check(), nil
}

// The attributes of one object, or with object 0 of every object of flow,
// by object id.
func listAttributes(ctx context.Context, db *sql.DB, object, flow int64) (map[int64][]attribute, error) {
	q, arg := "SELECT a.id, a.object_id, a.name, a.definition, a.is_unique, a.is_file, a.source_id, a.ref_id, a.value_type, a.value_pattern FROM object_attributes a WHERE a.object_id = ? ORDER BY a.id", object
	if object == 0 {
		q, arg = "SELECT a.id, a.object_id, a.name, a.definition, a.is_unique, a.is_file, a.source_id, a.ref_id, a.value_type, a.value_pattern FROM object_attributes a JOIN objects o ON o.id = a.object_id WHERE o.flow_id = ? ORDER BY a.id", flow
	}
	rows, err := db.QueryContext(ctx, q, arg)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	attrs := map[int64][]attribute{}
	for rows.Next() {
		var a attribute
		if err := rows.Scan(&a.ID, &a.Object, &a.Name, &a.Definition, &a.Unique, &a.File, &a.Source, &a.Ref, &a.Type, &a.Pattern); err != nil {
			return nil, err
		}
		attrs[a.Object] = append(attrs[a.Object], a)
	}
	return attrs, rows.Err()
}

// The interface of what a process generates, which its output always
// follows: a JSON object with the fields of the object it generates, its
// attributes and the objects it is made of (see structure.go), or
// {"data": ...} when the object has none; for a list of items a JSON array
// of such objects. When it generates several objects, the output holds one
// such JSON object or array per generated object, under the object's name.
//
// An agent can decide which of the states its output link lists an object
// comes out in. Then what it hands in is a JSON object with that output and
// its decisions: for each such object, the state, and instructions for the
// process taking it in that state, if any. An object it takes too it
// reviews, as a human process does: it keeps its content, so the output
// holds no part of it; one it doesn't take it generates in the state it
// decides.
//
// An agent generating an object it was given too, such as a record it moves
// on, need not hand it in whole: each attribute it was given it with may be
// left out, keeping the value it was given (keepGiven), so it can't mistype
// what it never meant to change. Scripts, connectors and people hand in
// every attribute.
type outputContract struct {
	shaped    []shapedObject
	decisions []decidedObject
	// The step's files directory, which file attributes must point inside;
	// empty to leave them unchecked.
	filesDir string
	// What the agent is told an attribute referring to records holds, by
	// the struct's object it refers to; see describeRefs.
	refs map[int64]string
}

type shapedObject struct {
	id       int64
	name     string
	many     bool
	quantity quantity
	fields   []field
	// The object has no fields, so it holds its value under data.
	data bool
	// What an agent was given of the object, by attribute, when it takes it
	// too: each may be left out of what it hands in, keeping this value. Nil
	// when it hands it in whole. See keepGiven.
	given map[string]json.RawMessage
	// Where it was given it, as the prompt names it: the input or the
	// reviewed work of the object's name.
	givenIn string
	// For a list the agent was given items of, such as a query's records:
	// the unique attribute its items go by, and what each item it was given
	// holds, by the value it goes by there. An item handed in under one of
	// those values may leave out the rest, keeping these. See keepGivenItems.
	itemKey    string
	givenItems map[string]map[string]json.RawMessage
	// The attributes the record its run took for it goes by, which stay as
	// given: they are left out of what the agent hands in, so a value it
	// got wrong can't rename the record. See lockTaken.
	locked map[string]bool
}

// An object a process decides the state of, and the states it decides between.
type decidedObject struct {
	id     int64
	name   string
	states []objectState
	// The process takes it too, so it reviews it rather than generating it.
	review bool
}

// What a process decided of an object: one of its link's states, and its
// instructions for the processes taking the object in that state, if any.
type decided struct {
	state        int64
	instructions string
}

// The attribute an object without attributes holds its value in.
const dataAttribute = "data"

// The keys of what a process deciding states hands in.
const (
	outputKey    = "output"
	decisionsKey = "decisions"
	stateKey     = "state"
	// Instructions for the process taking the object in the state decided.
	instructionsKey = "instructions"
)

// Where a step keeps the files it generates, in the volume the worker
// writes them to.
func stepFilesDir(run, step int64) string {
	return filepath.Join(filesRoot, "runs", strconv.FormatInt(run, 10), "steps", strconv.FormatInt(step, 10))
}

// The contract as the worker's submit_output tool takes it. Shape is
// "decisions" when the process only decides on objects it reviews.
type outputSpec struct {
	Shape   string       `json:"shape"`
	Objects []specObject `json:"objects"`
	// The objects the process decides the state of; with any, the output
	// goes under output, next to the decisions.
	Decisions []specDecision `json:"decisions,omitempty"`
}

// An object the agent decides the state of, as one of states.
type specDecision struct {
	Name   string   `json:"name"`
	States []string `json:"states"`
	Review bool     `json:"review"`
}

type specObject struct {
	Name       string          `json:"name"`
	Many       bool            `json:"many"`
	MinItems   int             `json:"minItems,omitempty"`
	MaxItems   *int            `json:"maxItems,omitempty"`
	Attributes []specAttribute `json:"attributes"`
	// The attributes the agent was given it with, which it may leave out;
	// a worker from before them asks for every one, which still passes.
	Optional []string `json:"optional,omitempty"`
}

// An attribute, or an object the object is made of: a JSON object with
// its own attributes, or for a list an array of them.
type specAttribute struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	File        bool   `json:"file"`
	// Its type, and for text the pattern the whole of it matches, anchored.
	Type    string `json:"type,omitempty"`
	Pattern string `json:"pattern,omitempty"`
	// Whether it refers to another struct's records, so the tool takes
	// the value one goes by, or a list of them; a worker from before it
	// takes any value, as it did.
	Ref        bool            `json:"ref,omitempty"`
	Many       bool            `json:"many,omitempty"`
	MinItems   int             `json:"minItems,omitempty"`
	MaxItems   *int            `json:"maxItems,omitempty"`
	Attributes []specAttribute `json:"attributes,omitempty"`
}

// Tool arguments must be a JSON object, so a single list goes under items.
func (c *outputContract) spec() *outputSpec {
	s := &outputSpec{Shape: "objects", Objects: []specObject{}}
	for _, d := range c.decisions {
		s.Decisions = append(s.Decisions, specDecision{Name: d.name, States: d.stateNames(), Review: d.review})
	}
	switch len(c.shaped) {
	case 0:
		s.Shape = "decisions"
	case 1:
		s.Shape = "object"
		if c.shaped[0].many {
			s.Shape = "items"
		}
	}
	for _, o := range c.shaped {
		s.Objects = append(s.Objects, specObject{Name: o.name, Many: o.many, MinItems: o.quantity.min, MaxItems: o.quantity.max, Attributes: c.specFields(o.open()), Optional: o.kept()})
	}
	return s
}

// Lets an agent hand in only what it changes of each object it generates
// and was given too: one object of attributes, neither a list nor a value
// without any, that the process takes, as the step was given it, or as the
// work a reviewer sent back holds it if the step is given that. Each of its
// attributes the step was given a value of may be left out, keeping that
// value; one it wasn't, such as an attribute added since, must be handed in.
// Of a list it takes, it may hand in the items it was given in part; see
// keepGivenItems.
func (c *outputContract) keepGiven(b *runBoard, process int64, inputs []runInput, cr *changeRequest) {
	for i := range c.shaped {
		o := &c.shaped[i]
		if o.data || !b.takes(process, o.id) {
			continue
		}
		if o.many {
			c.keepGivenItems(b, o, inputs)
			continue
		}
		var content, in string
		for _, input := range inputs {
			if input.Name == o.name && input.Role != inputRecords && input.Role != inputRelated {
				content, in = input.Content, "input"
			}
		}
		if cr != nil {
			for _, r := range cr.Reviewed {
				if r.Name == o.name {
					content, in = r.Content, "reviewed"
				}
			}
		}
		values, err := jsonObject(content)
		if err != nil {
			continue
		}
		given := map[string]json.RawMessage{}
		for _, f := range o.fields {
			if v, ok := values[f.name]; ok {
				given[f.name] = v
			}
		}
		if len(given) > 0 {
			o.given, o.givenIn = given, in
		}
	}
}

// Lets an agent hand in only what it changes of the items of a list it
// generates and was given too, such as the records its query selected: a
// list of objects with a unique attribute, by which an item handed in is
// matched to the one it was given. Such an item needs that attribute and
// the keys it changes; the others keep the values it was given, so a model
// can't mistype what it never meant to change. An item going by a value
// the step wasn't given is a new one, handed in whole. Only the attributes
// every item given holds may be left out.
func (c *outputContract) keepGivenItems(b *runBoard, o *shapedObject, inputs []runInput) {
	if len(o.fields) < 2 {
		return
	}
	key := ""
	for _, a := range b.uniqueAttributes(o.id) {
		if slices.ContainsFunc(o.fields, func(f field) bool { return f.name == a.Name && len(f.fields) == 0 && !f.many }) {
			key = a.Name
			break
		}
	}
	if key == "" {
		return
	}
	var content string
	for _, input := range inputs {
		if input.Name == o.name && input.Role != inputRelated {
			content = input.Content
		}
	}
	items, err := jsonArray(stripFence(content))
	if err != nil {
		return
	}
	given := map[string]map[string]json.RawMessage{}
	for _, item := range items {
		values, err := jsonObject(string(item))
		if err != nil {
			continue
		}
		k := keyValue(values[key])
		if k == "" {
			continue
		}
		fields := map[string]json.RawMessage{}
		for _, f := range o.fields {
			if v, ok := values[f.name]; ok {
				fields[f.name] = v
			}
		}
		given[k] = fields
	}
	if len(given) > 0 {
		o.itemKey, o.givenItems = key, given
	}
}

// The value an item goes by as text, a string or a number, however the
// agent wrote it; "" for none or anything else.
func keyValue(v json.RawMessage) string {
	if len(v) == 0 {
		return ""
	}
	one, err := json.Marshal(map[string]json.RawMessage{"v": unquotedJSON(v)})
	if err != nil {
		return ""
	}
	return refValue(string(one), "v")
}

// Keeps what the record a run took for an object goes by out of what the
// agent hands in of it: its unique attributes, as the step was given them.
// A step taking and generating the object writes that record by id
// (writeTaken), so a unique value handed in otherwise, such as a url a model
// wrote with quotes around it or as null, would rename the record under
// everything referring to it. Only objects the agent hands in in part
// (keepGiven), which are those it was given.
func (c *outputContract) lockTaken(ctx context.Context, db querier, b *runBoard, run int64) error {
	for i := range c.shaped {
		o := &c.shaped[i]
		if o.given == nil {
			continue
		}
		if _, ok, err := takenBy(ctx, db, run, o.id); err != nil {
			return err
		} else if !ok {
			continue
		}
		for _, a := range b.uniqueAttributes(o.id) {
			if v, ok := o.given[a.Name]; ok && len(o.fields) > 1 && !emptyJSON(v) {
				if o.locked == nil {
					o.locked = map[string]bool{}
				}
				o.locked[a.Name] = true
			}
		}
	}
	return nil
}

// Whether a JSON value is none: null or the empty string.
func emptyJSON(v json.RawMessage) bool {
	t := strings.TrimSpace(string(v))
	return t == "" || t == "null" || t == `""`
}

// The object's fields the agent hands in: all but those locked.
func (o shapedObject) open() []field {
	if len(o.locked) == 0 {
		return o.fields
	}
	var fs []field
	for _, f := range o.fields {
		if !o.locked[f.name] {
			fs = append(fs, f)
		}
	}
	return fs
}

// The names of the attributes the agent may leave out of the object, in
// their order; none when it hands it in whole.
func (o shapedObject) kept() []string {
	var names []string
	for _, f := range o.open() {
		_, ok := o.given[f.name]
		// Of a list's items, what every item given holds, but what they
		// go by.
		if o.givenItems != nil {
			ok = f.name != o.itemKey
			for _, item := range o.givenItems {
				if _, has := item[f.name]; !has {
					ok = false
				}
			}
		}
		if ok {
			names = append(names, f.name)
		}
	}
	return names
}

// Whether the agent may leave out attributes of any object it hands in;
// not without a contract.
func (c *outputContract) keepsGiven() bool {
	return c != nil && slices.ContainsFunc(c.shaped, func(o shapedObject) bool { return o.given != nil || o.givenItems != nil })
}

func (d decidedObject) stateNames() []string {
	names := make([]string, len(d.states))
	for i, st := range d.states {
		names[i] = st.Name
	}
	return names
}

func (c *outputContract) specFields(fs []field) []specAttribute {
	var as []specAttribute
	for _, f := range fs {
		desc := strings.TrimSpace(f.definition)
		if f.file {
			desc = strings.TrimSpace("The path of a file you wrote in " + c.filesDir + ". " + desc)
		}
		if w := c.refs[f.ref]; f.ref != 0 && w != "" {
			desc = strings.TrimSpace(w + " " + desc)
		}
		sa := specAttribute{Name: f.name, Description: desc, File: f.file, Type: f.kind, Ref: f.ref != 0, Many: f.many, MinItems: f.quantity.min, MaxItems: f.quantity.max, Attributes: c.specFields(f.fields)}
		if w := typeWords(f.kind, f.pattern); w != "" {
			sa.Description = strings.TrimSpace(strings.ToUpper(w[:1]) + w[1:] + ". " + desc)
		}
		if f.pattern != "" {
			sa.Pattern = anchored(f.pattern)
		}
		as = append(as, sa)
	}
	return as
}

func (c *outputContract) hasFiles() bool {
	for _, o := range c.shaped {
		if hasFile(o.fields) {
			return true
		}
	}
	return false
}

func hasFile(fs []field) bool {
	for _, f := range fs {
		if f.file || hasFile(f.fields) {
			return true
		}
	}
	return false
}

// Appends what the agent hands in, through the submit_output tool, to the
// prompt. It goes last, so it binds a revision asked for in a change request
// too.
func (c *outputContract) withContract(prompt string) string {
	var b strings.Builder
	b.WriteString(prompt)
	b.WriteString("\n\n<output_format>\n")
	b.WriteString("Hand in what you generate by calling the submit_output tool once, as your last action; a reply in text is not your result. ")
	// With decisions, the output is one argument of two.
	decides := len(c.decisions) > 0
	// An object it was given it may hand in in part.
	exactly := "exactly "
	if c.keepsGiven() {
		exactly = ""
	}
	switch {
	case decides && len(c.shaped) == 0:
		b.WriteString("Its argument is exactly decisions.\n")
	case decides:
		fmt.Fprintf(&b, "Its arguments are exactly %s and %s. %s is ", outputKey, decisionsKey, outputKey)
	}
	switch {
	case len(c.shaped) == 0:
	case len(c.shaped) > 1 && decides:
		fmt.Fprintf(&b, "a JSON object with one key per object below, each a JSON object with %sthat object's keys, or for a list an array of such objects, one per item.\n", exactly)
	case len(c.shaped) > 1:
		fmt.Fprintf(&b, "Its arguments hold one key per object below, each a JSON object with %sthat object's keys, or for a list an array of such objects, one per item.\n", exactly)
	case c.shaped[0].many && decides:
		fmt.Fprintf(&b, "an array with one JSON object per item, each with %sthe keys below", exactly)
		if c.shaped[0].quantity.min == 0 {
			b.WriteString("; an empty array if there are no items")
		}
		b.WriteString(".\n")
	case c.shaped[0].many && c.shaped[0].quantity.min == 0:
		fmt.Fprintf(&b, "Its argument items is an array with one JSON object per item, each with %sthe keys below; an empty array if there are no items.\n", exactly)
	case c.shaped[0].many:
		fmt.Fprintf(&b, "Its argument items is an array with one JSON object per item, each with %sthe keys below.\n", exactly)
	case decides:
		fmt.Fprintf(&b, "a JSON object with %sthe keys below.\n", exactly)
	default:
		fmt.Fprintf(&b, "Its arguments are %sthe keys below.\n", exactly)
	}
	objectKeys := toolKeys(len(c.shaped), func(i int) string { return c.shaped[i].name })
	for i, o := range c.shaped {
		// One object alone is the arguments themselves, under no key.
		name := quote(o.name)
		if len(c.shaped) > 1 {
			name = keyFor(o.name, objectKeys[i])
		}
		switch {
		case o.many:
			fmt.Fprintf(&b, "\n%s, a list of items%s, each with:\n", name, itemsCount(o.quantity))
		default:
			fmt.Fprintf(&b, "\n%s:\n", name)
		}
		open := o.open()
		c.writeFields(&b, open, "  ")
		if len(o.locked) > 0 {
			var names []string
			for _, f := range o.fields {
				if o.locked[f.name] {
					names = append(names, quote(f.name))
				}
			}
			fmt.Fprintf(&b, "  Its %s is what the record goes by: it stays as you were given it, and isn't yours to hand in.\n", list(names, "and"))
		}
		if o.given != nil {
			left := "Any key you leave out keeps"
			if kept := o.kept(); len(kept) < len(open) {
				// Named by the keys the agent hands them in under.
				keys := toolKeys(len(open), func(i int) string { return open[i].name })
				keyOf := make(map[string]string, len(open))
				for i, f := range open {
					keyOf[f.name] = keys[i]
				}
				quoted := make([]string, len(kept))
				for i, k := range kept {
					quoted[i] = quote(keyOf[k])
				}
				left = "Of its keys, " + strings.Join(quoted, ", ") + " may be left out; one you leave out keeps"
			}
			fmt.Fprintf(&b, "  You were given %s, in the <%s> element of that name: hand in only the keys you change. %s the value it has there.\n", quote(o.name), o.givenIn, left)
		}
		if o.givenItems != nil {
			keys := toolKeys(len(open), func(i int) string { return open[i].name })
			keyOf := make(map[string]string, len(open))
			for i, f := range open {
				keyOf[f.name] = keys[i]
			}
			left := "Any other key you leave out keeps"
			if kept := o.kept(); len(kept) < len(open)-1 {
				quoted := make([]string, len(kept))
				for i, k := range kept {
					quoted[i] = quote(keyOf[k])
				}
				left = "Of its other keys, " + strings.Join(quoted, ", ") + " may be left out; one you leave out keeps"
			}
			fmt.Fprintf(&b, "  You were given items of %s, in the <input> element of that name. For one of those, hand in its %s, exactly as it is there, and only the keys you change. %s the value that item has there. An item you weren't given needs every key.\n",
				quote(o.name), quote(keyOf[o.itemKey]), left)
		}
	}
	if decides {
		fmt.Fprintf(&b, "\n%s holds one key per object below, each a JSON object with %s, the state you decide the object is in, which must be one of those listed, and optionally %s, what the process taking it in that state is to do, such as what to change:\n",
			decisionsKey, quote(stateKey), quote(instructionsKey))
		decisionKeys := toolKeys(len(c.decisions), func(i int) string { return c.decisions[i].name })
		for i, d := range c.decisions {
			fmt.Fprintf(&b, "- %s: one of %s", keyFor(d.name, decisionKeys[i]), strings.Join(d.quotedStates(), ", "))
			if d.review {
				b.WriteString("; you review it as you were given it, so it keeps what it holds")
			}
			b.WriteString("\n")
		}
	}
	if c.hasFiles() {
		fmt.Fprintf(&b, "\nWrite the files you generate in %s, and give their paths.\n", c.filesDir)
	}
	b.WriteString("Keys not listed are not allowed, at any depth. Give each value itself, as its definition says: text as plain text, never JSON written inside a string or with quotes of its own around it, and never a whole object in one key. Where a type is given first, the value must be of that type.\n</output_format>\n")
	return b.String()
}

// Each field, and the keys of a field holding an object, indented below it.
func (c *outputContract) writeFields(b *strings.Builder, fs []field, indent string) {
	keys := toolKeys(len(fs), func(i int) string { return fs[i].name })
	for i, f := range fs {
		key := keyFor(f.name, keys[i])
		def := strings.TrimSpace(f.definition)
		if f.file {
			def = strings.TrimSpace("the path of a file you wrote. " + def)
		}
		if w := c.refs[f.ref]; f.ref != 0 && w != "" {
			def = strings.TrimSpace(strings.ToLower(w[:1]) + w[1:] + " " + def)
		}
		if w := typeWords(f.kind, f.pattern); w != "" {
			def = strings.TrimSpace(w + ". " + def)
		}
		switch {
		case len(f.fields) > 0 && f.many:
			def = "a list of JSON objects" + itemsCount(f.quantity) + ", one per item, each with:"
		case len(f.fields) > 0:
			def = "a JSON object with:"
		case f.many:
			def = "a JSON array of any values" + itemsCount(f.quantity)
		}
		if def == "" {
			fmt.Fprintf(b, "%s- %s\n", indent, key)
		} else {
			fmt.Fprintf(b, "%s- %s: %s\n", indent, key, strings.ReplaceAll(def, "\n", "\n"+indent+"  "))
		}
		c.writeFields(b, f.fields, indent+"  ")
	}
}

// How many items a list must have, in brackets after a space, or nothing
// for any number.
func itemsCount(q quantity) string {
	if w := q.words(); w != "" {
		return " (" + w + ")"
	}
	return ""
}

// The keys the submit_output tool gives the names of n siblings (an object's
// attributes, the objects, the decisions), as the worker's output-spec.ts
// works them out (keysOf), which this mirrors: models take only letters,
// digits, _, . and - in a key, at most 64 (Anthropic's refuse the tool
// otherwise), so each name has what they don't take made _, rune by rune, is
// cut to 64, is "field" if that leaves nothing, and is numbered _2, _3, …
// apart from the keys before it. The worker turns the call's keys back to
// the names, so the output keeps them. The worker's testdata/tool_keys.json
// holds both rules to the same keys (TestToolKeysFixture, and the worker's
// scripts/output-schema.ts).
func toolKeys(n int, name func(int) string) []string {
	keys := make([]string, n)
	taken := map[string]bool{}
	for i := range keys {
		base := toolKeyChars.ReplaceAllString(name(i), "_")
		if len(base) > 64 {
			base = base[:64]
		}
		if base == "" {
			base = "field"
		}
		key := base
		for k := 2; taken[key]; k++ {
			suffix := fmt.Sprintf("_%d", k)
			key = base[:min(len(base), 64-len(suffix))] + suffix
		}
		taken[key] = true
		keys[i] = key
	}
	return keys
}

var toolKeyChars = regexp.MustCompile(`[^a-zA-Z0-9_.-]`)

// A key as the prompt names it, with the name it stands for when it differs,
// as the problems the tool sends back name it (keyFor in output-spec.ts):
// "Root_cause" (for "Root cause").
func keyFor(name, key string) string {
	if key == name {
		return quote(name)
	}
	return fmt.Sprintf("%s (for %s)", quote(key), quote(name))
}

func quote(s string) string {
	// As written, so a rule's >= reads as >= rather than \u003e=; what
	// shows a message in a page escapes it there.
	var b strings.Builder
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	_ = e.Encode(s)
	return strings.TrimSuffix(b.String(), "\n")
}

// Checks a reply of a process deciding states against the contract. Returns
// the reply as indented JSON in its order, what each shaped object holds and
// what it decided of each object; or says what is wrong with it. A reply of
// a process deciding nothing is checked by parse.
func (c *outputContract) parseDecisions(reply string) (string, map[int64]string, map[int64]decided, error) {
	if len(c.decisions) == 0 {
		out, contents, err := c.parse(reply)
		return out, contents, nil, err
	}
	fields, err := jsonObject(stripFence(reply))
	if err != nil {
		return "", nil, nil, err
	}
	var keys []string
	if len(c.shaped) > 0 {
		keys = append(keys, outputKey)
	}
	keys = append(keys, decisionsKey)
	if err := exactKeys(fields, keys); err != nil {
		return "", nil, nil, err
	}
	var parts []json.RawMessage
	contents := map[int64]string{}
	if len(c.shaped) > 0 {
		var out string
		if out, contents, err = c.parse(string(fields[outputKey])); err != nil {
			return "", nil, nil, fmt.Errorf("%s: %w", quote(outputKey), err)
		}
		parts = append(parts, json.RawMessage(out))
	}
	ds, err := jsonObject(string(fields[decisionsKey]))
	if err != nil {
		return "", nil, nil, fmt.Errorf("%s: %w", quote(decisionsKey), err)
	}
	names := make([]string, len(c.decisions))
	for i, d := range c.decisions {
		names[i] = d.name
	}
	if err := exactKeys(ds, names); err != nil {
		return "", nil, nil, fmt.Errorf("%s: %w", quote(decisionsKey), err)
	}
	decisions := map[int64]decided{}
	shown := make([]json.RawMessage, len(c.decisions))
	for i, d := range c.decisions {
		got, shape, err := d.parse(ds[d.name])
		if err != nil {
			return "", nil, nil, fmt.Errorf("%s %s: %w", quote(decisionsKey), quote(d.name), err)
		}
		decisions[d.id] = got
		shown[i] = shape
	}
	parts = append(parts, json.RawMessage(ordered(names, shown)))
	return ordered(keys, parts), contents, decisions, nil
}

// One decision: a JSON object with one of the object's states, and maybe
// instructions. Returns it, and it as indented JSON.
func (d decidedObject) parse(v json.RawMessage) (decided, json.RawMessage, error) {
	fields, err := jsonObject(string(v))
	if err != nil {
		return decided{}, nil, err
	}
	keys := []string{stateKey}
	if _, ok := fields[instructionsKey]; ok {
		keys = append(keys, instructionsKey)
	}
	if err := exactKeys(fields, keys); err != nil {
		return decided{}, nil, err
	}
	var name string
	if err := json.Unmarshal(fields[stateKey], &name); err != nil {
		return decided{}, nil, fmt.Errorf("%s must be the name of a state, as a string", quote(stateKey))
	}
	var got decided
	for _, st := range d.states {
		if st.Name == name {
			got.state = st.ID
		}
	}
	if got.state == 0 {
		return decided{}, nil, fmt.Errorf("%s is %s, which isn't one of %s", quote(stateKey), quote(name), strings.Join(d.quotedStates(), ", "))
	}
	if raw, ok := fields[instructionsKey]; ok {
		if err := json.Unmarshal(raw, &got.instructions); err != nil {
			return decided{}, nil, fmt.Errorf("%s must be a string", quote(instructionsKey))
		}
		got.instructions = strings.TrimSpace(got.instructions)
	}
	values := []json.RawMessage{json.RawMessage(quote(name))}
	if len(keys) > 1 {
		values = append(values, json.RawMessage(quote(got.instructions)))
	}
	return got, json.RawMessage(ordered(keys, values)), nil
}

func (d decidedObject) quotedStates() []string {
	states := make([]string, len(d.states))
	for i, st := range d.states {
		states[i] = quote(st.Name)
	}
	return states
}

// Checks a reply against the contract. Returns the reply as indented JSON
// with the attributes in their order, and what each shaped object holds; or
// says what is wrong with it.
func (c *outputContract) parse(reply string) (string, map[int64]string, error) {
	contents := map[int64]string{}
	if len(c.shaped) == 1 {
		o := c.shaped[0]
		out, err := c.shapeObject(o, stripFence(reply))
		if err != nil {
			return "", nil, err
		}
		contents[o.id] = out
		return out, contents, nil
	}
	fields, err := jsonObject(stripFence(reply))
	if err != nil {
		return "", nil, err
	}

	keys := make([]string, len(c.shaped))
	for i, o := range c.shaped {
		keys[i] = o.name
	}
	if err := exactKeys(fields, keys); err != nil {
		return "", nil, err
	}
	parts := make([]json.RawMessage, len(c.shaped))
	for i, o := range c.shaped {
		out, err := c.shapeObject(o, string(fields[o.name]))
		if err != nil {
			return "", nil, fmt.Errorf("%q: %w", o.name, err)
		}
		contents[o.id] = out
		parts[i] = json.RawMessage(out)
	}
	return ordered(keys, parts), contents, nil
}

// The object's part of a reply, checked and with its fields in order: a
// JSON object, or for a list a JSON array of them.
func (c *outputContract) shapeObject(o shapedObject, s string) (string, error) {
	if o.given != nil {
		return c.shapeChanged(o, s)
	}
	if o.givenItems != nil {
		return c.shapeChangedItems(o, s)
	}
	out, err := c.shapeValue(field{name: o.name, many: o.many, quantity: o.quantity, fields: o.fields}, json.RawMessage(s), true)
	return string(out), err
}

// An object an agent was given and handed in only what it changed of: the
// keys it handed in checked, as any object's, and those it left out as it
// was given them, unchecked, since a file it was given lies in an earlier
// step's files directory, so the object goes on whole. A part handed in is
// checked whole.
func (c *outputContract) shapeChanged(o shapedObject, s string) (string, error) {
	values, err := jsonObject(s)
	if err != nil {
		return "", err
	}
	// What the record goes by stays as given, whatever was handed in.
	for k := range o.locked {
		delete(values, k)
	}
	present := maps.Clone(values)
	for k, v := range o.given {
		if _, ok := present[k]; !ok {
			present[k] = v
		}
	}
	keys := make([]string, len(o.fields))
	for i, f := range o.fields {
		keys[i] = f.name
	}
	if err := exactKeys(present, keys); err != nil {
		return "", err
	}
	out := make([]json.RawMessage, len(o.fields))
	for i, f := range o.fields {
		v, ok := values[f.name]
		if !ok {
			out[i] = o.given[f.name]
			continue
		}
		if out[i], err = c.shapeValue(f, v, false); err != nil {
			return "", fmt.Errorf("%s: %w", quote(f.name), err)
		}
	}
	return ordered(keys, out), nil
}

// A list an agent was given items of and handed in: each item going by a
// value one it was given goes by is taken as that item changed (as
// shapeChanged takes one object), the keys it left out as it was given
// them; any other is a new item, checked whole.
func (c *outputContract) shapeChangedItems(o shapedObject, s string) (string, error) {
	items, err := jsonArray(s)
	if err != nil {
		return "", err
	}
	if err := o.quantity.check(len(items)); err != nil {
		return "", err
	}
	parts := make([]string, len(items))
	for i, item := range items {
		var out string
		values, err := jsonObject(string(item))
		if err == nil {
			one := o
			one.many, one.givenItems, one.locked = false, nil, nil
			if given, ok := o.givenItems[keyValue(values[o.itemKey])]; ok {
				one.given = given
				out, err = c.shapeChanged(one, string(item))
			} else {
				var whole json.RawMessage
				whole, err = c.shapeItem(field{name: o.name, fields: o.fields}, item, true)
				out = string(whole)
			}
		}
		if err != nil {
			return "", fmt.Errorf("item %d: %w", i+1, err)
		}
		parts[i] = out
	}
	return indentJSON("[" + strings.Join(parts, ",") + "]"), nil
}

// A field's value, checked: for a list a JSON array of its items, each a
// JSON object with its fields in order if it has any. Whole, an object
// without fields is a JSON object too, holding data.
func (c *outputContract) shapeValue(f field, v json.RawMessage, whole bool) (json.RawMessage, error) {
	if !f.many {
		return c.shapeItem(f, v, whole)
	}
	items, err := jsonArray(string(v))
	if err != nil {
		return nil, err
	}
	if err := f.quantity.check(len(items)); err != nil {
		return nil, err
	}
	parts := make([]string, len(items))
	for i, item := range items {
		out, err := c.shapeItem(f, item, whole)
		if err != nil {
			return nil, fmt.Errorf("item %d: %w", i+1, err)
		}
		parts[i] = string(out)
	}
	return json.RawMessage(indentJSON("[" + strings.Join(parts, ",") + "]")), nil
}

func (c *outputContract) shapeItem(f field, v json.RawMessage, whole bool) (json.RawMessage, error) {
	switch {
	case f.file:
		// A file's path is kept whole, so it means the same to every process.
		path, err := c.checkFile(v)
		if err != nil {
			return nil, err
		}
		return json.RawMessage(quote(path)), nil
	case len(f.fields) > 0 || whole:
		fields, err := jsonObject(string(v))
		if err != nil {
			return nil, err
		}
		out, err := c.shape(fields, f.fields)
		return json.RawMessage(out), err
	default:
		v = unquotedJSON(v)
		if f.ref != 0 {
			v = unquotedRefs(v)
		}
		if err := checkTyped(f.kind, f.pattern, v); err != nil {
			return nil, err
		}
		return v, nil
	}
}

// A string holding a string written as JSON, quotes and all, such as
// "\"EXAMPLE-1\"" for EXAMPLE-1, as the string it holds, however many
// times it was written so; any other value as it is. The worker's tool
// does the same as an agent hands it in (unquoted in output-spec.ts); here
// it holds whatever worker ran the step, and for a script's output too. A
// value meant to be wholly in quotes loses them, which is rarer than this.
func unquotedJSON(v json.RawMessage) json.RawMessage {
	for {
		var s string
		if json.Unmarshal(v, &s) != nil {
			return v
		}
		t := strings.TrimSpace(s)
		var inner string
		if len(t) < 2 || t[0] != '"' || t[len(t)-1] != '"' || json.Unmarshal([]byte(t), &inner) != nil {
			return v
		}
		v, _ = json.Marshal(inner)
	}
}

func jsonArray(s string) ([]json.RawMessage, error) {
	var items []json.RawMessage
	dec := json.NewDecoder(strings.NewReader(s))
	if err := dec.Decode(&items); err != nil || items == nil {
		return nil, errors.New("it is not a JSON array")
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("it has text after the JSON array")
	}
	return items, nil
}

func indentJSON(s string) string {
	var out bytes.Buffer
	if err := json.Indent(&out, []byte(s), "", "  "); err != nil {
		return s
	}
	return out.String()
}

// A reply may come wrapped in a Markdown code fence.
func stripFence(s string) string {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "```") || !strings.HasSuffix(s, "```") || len(s) < 6 {
		return s
	}
	s = strings.TrimSuffix(s[3:], "```")
	if nl := strings.IndexByte(s, '\n'); nl >= 0 {
		s = s[nl+1:]
	}
	return strings.TrimSpace(s)
}

func jsonObject(s string) (map[string]json.RawMessage, error) {
	var fields map[string]json.RawMessage
	dec := json.NewDecoder(strings.NewReader(s))
	if err := dec.Decode(&fields); err != nil || fields == nil {
		return nil, errors.New("it is not a JSON object")
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("it has text after the JSON object")
	}
	return fields, nil
}

// The fields as indented JSON, in their order, each checked.
func (c *outputContract) shape(values map[string]json.RawMessage, fs []field) (string, error) {
	keys := make([]string, len(fs))
	for i, f := range fs {
		keys[i] = f.name
	}
	if err := exactKeys(values, keys); err != nil {
		return "", err
	}
	out := make([]json.RawMessage, len(fs))
	for i, f := range fs {
		v, err := c.shapeValue(f, values[f.name], false)
		if err != nil {
			return "", fmt.Errorf("%s: %w", quote(f.name), err)
		}
		out[i] = v
	}
	return ordered(keys, out), nil
}

// Checks that a file attribute's value is the path of a file in the step's
// files directory, and returns the path, made absolute if it was relative to
// that directory.
func (c *outputContract) checkFile(value json.RawMessage) (string, error) {
	var path string
	if err := json.Unmarshal(value, &path); err != nil || path == "" {
		return "", errors.New("it must be the path of a file, as a string")
	}
	if c.filesDir == "" {
		return path, nil
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(c.filesDir, path)
	}
	root, err := filepath.EvalSymlinks(c.filesDir)
	if err != nil {
		return "", fmt.Errorf("%s doesn't exist", path)
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", fmt.Errorf("%s doesn't exist", path)
	}
	if rel, err := filepath.Rel(root, real); err != nil || rel == "." || !filepath.IsLocal(rel) {
		return "", fmt.Errorf("%s isn't in %s", path, c.filesDir)
	}
	if info, err := os.Stat(real); err != nil || !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s isn't a file", path)
	}
	return filepath.Clean(path), nil
}

func exactKeys(fields map[string]json.RawMessage, keys []string) error {
	want := map[string]bool{}
	var missing, extra []string
	for _, k := range keys {
		want[k] = true
		if _, ok := fields[k]; !ok {
			missing = append(missing, quote(k))
		}
	}
	for k := range fields {
		if !want[k] {
			extra = append(extra, quote(k))
		}
	}
	slices.Sort(extra)
	var problems []string
	if len(missing) > 0 {
		problems = append(problems, "it lacks "+strings.Join(missing, ", "))
	}
	if len(extra) > 0 {
		problems = append(problems, "it has keys not asked for: "+strings.Join(extra, ", "))
	}
	if len(problems) > 0 {
		return errors.New(strings.Join(problems, "; "))
	}
	return nil
}

// A JSON object with the keys in the given order; json.Marshal would sort them.
func ordered(keys []string, values []json.RawMessage) string {
	var b bytes.Buffer
	b.WriteString("{")
	for i, k := range keys {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString(quote(k))
		b.WriteString(":")
		b.Write(values[i])
	}
	b.WriteString("}")
	var out bytes.Buffer
	if err := json.Indent(&out, b.Bytes(), "", "  "); err != nil {
		return b.String()
	}
	return out.String()
}

// Asks again after a reply that broke the contract. Runs don't keep a
// session, so the prompt goes again with the rejected reply and why.
func withRetry(prompt, reply string, err error) string {
	return fmt.Sprintf("%s\n\nYou already replied to this, but your reply did not follow <output_format>: %s. Reply again following it exactly.\n\n<rejected_reply>\n%s\n</rejected_reply>\n",
		prompt, err, reply)
}
