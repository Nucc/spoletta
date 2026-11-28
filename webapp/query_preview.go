package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Trying a query link's query out before saving it (queries.go): the
// process panel's dialog sends the query as written, with a sample for each
// value it names of what the process takes ({@Incoming.summary}), and is
// answered with the records a step starting now would be handed, in the
// order it would get them, read by the very code a step reads them with,
// and how many the query selected. A run fills its values in from what the
// process takes; here a value given no sample matches any record in a
// search, and gives Most like no words to rank by. A run also leaves out
// the records it holds when it looks records up, which no preview has.
//
// It reads a shared struct's records only for someone who sees the struct,
// as its Records page does, so editing a flow using a struct shows no more
// of its records than they may see there.

// A value a query names, by the object and attribute it is written with,
// each once: key, matched as the step matches them, and as written first.
type queryValueName struct {
	Key  string `json:"key"`
	Name string `json:"name"`
}

// A record a query's preview hands in: its id among its store's records,
// none for a persistent object's stored instance, its state, what it holds,
// and when it ranks them, the words it shares with Most like as filled in.
type previewRecord struct {
	ID      int64           `json:"id,omitempty"`
	State   string          `json:"state"`
	Content json.RawMessage `json:"content"`
	Words   []string        `json:"words,omitempty"`
}

type queryPreview struct {
	// The fields the records have, the object's in the board's order.
	Fields []string         `json:"fields"`
	Values []queryValueName `json:"values"`
	// What the step would be handed, at most the query's limit, and how
	// many the query selected; with more, at least so many.
	Records []previewRecord `json:"records"`
	Matched int             `json:"matched"`
	More    bool            `json:"more"`
	// What is wrong with the query as written, so it selects nothing yet,
	// as a sentence.
	Problem string `json:"problem,omitempty"`
	// Most like has no word to rank by, as filled in, so it selects nothing.
	NoWords bool `json:"noWords,omitempty"`
}

// What a value given no sample is filled in with: a character no sample
// types, which no word holds, so a search's terms naming it are found and
// match any record (anyValue), and Most like takes no word from it.
const unsampled = "\uE000"

// The key of a value a query names, as fillQuery matches it to what the
// process takes: by its object's and attribute's slugs, whatever their case.
func valueKey(p branchPart) string {
	if p.attribute == "" {
		return nameKey(p.object)
	}
	return nameKey(p.object) + "." + nameKey(p.attribute)
}

func nameKey(name string) string { return strings.ToLower(slug(name)) }

// The values the texts name, each once, in order.
func namedValues(texts ...string) ([]branchPart, []queryValueName) {
	var parts []branchPart
	names := []queryValueName{}
	seen := map[string]bool{}
	for _, t := range texts {
		ps, err := parseValueParts(t, queryValueExample)
		if err != nil {
			continue
		}
		for _, p := range ps {
			if p.object == "" || seen[valueKey(p)] {
				continue
			}
			seen[valueKey(p)] = true
			parts = append(parts, p)
			name := "{@" + p.object + "}"
			if p.attribute != "" {
				name = "{@" + p.object + "." + p.attribute + "}"
			}
			names = append(names, queryValueName{Key: valueKey(p), Name: name})
		}
	}
	return parts, names
}

// What the process takes as the samples make it up, for fillQuery: an object
// each value names, holding the samples of its attributes it names, or the
// sample of it whole when it names none; unsampled for a value given none.
func sampledInputs(parts []branchPart, samples map[string]string) []runInput {
	sample := func(p branchPart) string {
		if s, ok := samples[valueKey(p)]; ok && strings.TrimSpace(s) != "" {
			return s
		}
		return unsampled
	}
	var given []runInput
	fields := map[string]map[string]string{}
	for _, p := range parts {
		o := nameKey(p.object)
		if _, ok := fields[o]; !ok {
			fields[o] = map[string]string{}
			given = append(given, runInput{Name: p.object})
		}
		if p.attribute != "" {
			fields[o][p.attribute] = sample(p)
		}
	}
	for i, in := range given {
		var b []byte
		if f := fields[nameKey(in.Name)]; len(f) > 0 {
			b, _ = json.Marshal(f)
		} else {
			b, _ = json.Marshal(sample(branchPart{object: in.Name}))
		}
		given[i].Content = string(b)
	}
	return given
}

// The search with each term naming a value given no sample matching every
// record, as the value might be any, and so its NOT too.
func anyValue(n *searchNode) *searchNode {
	named := func(n *searchNode) bool {
		return n.kind == "term" && strings.Contains(n.test.value+n.test.from+n.test.to, unsampled)
	}
	switch {
	case named(n):
		return allRows
	case n.kind == "not" && named(n.nodes[0]):
		return allRows
	case len(n.nodes) > 0:
		c := *n
		c.nodes = make([]*searchNode, len(n.nodes))
		for i, m := range n.nodes {
			c.nodes[i] = anyValue(m)
		}
		return &c
	}
	return n
}

func registerQueryPreviewRoutes(mux *http.ServeMux, db *sql.DB) {
	// What the query given would hand the link's process if its step started
	// now, with the samples given for the values it names.
	mux.HandleFunc("POST /api/links/{id}/query/preview", func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil {
			http.Error(w, "invalid id", http.StatusBadRequest)
			return
		}
		var body struct {
			Query   linkQuery         `json:"query"`
			Samples map[string]string `json:"samples"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&body); err != nil {
			http.Error(w, "invalid JSON: "+err.Error(), http.StatusBadRequest)
			return
		}
		ctx := r.Context()
		var direction, kind string
		var object, store, project int64
		var persistent bool
		err = db.QueryRowContext(ctx, `SELECT l.direction, p.kind, l.object_id, o.persistent, COALESCE(o.store_id, 0), p.project_id
			FROM object_links l JOIN processes p ON p.id = l.process_id JOIN objects o ON o.id = l.object_id WHERE l.id = ?`, id).
			Scan(&direction, &kind, &object, &persistent, &store, &project)
		if errors.Is(err, sql.ErrNoRows) {
			http.Error(w, "link not found", http.StatusNotFound)
			return
		}
		if err != nil {
			serverError(w, err)
			return
		}
		if direction != directionInput || (kind != kindAgent && kind != kindScript) || (!persistent && store == 0) {
			http.Error(w, "only an agent's or script's input link to a persistent or shared object queries records", http.StatusBadRequest)
			return
		}
		fieldsOf := object
		if store != 0 {
			var structFlow, structProject int64
			if err := db.QueryRowContext(ctx, "SELECT flow_id, project_id FROM objects WHERE id = ?", store).Scan(&structFlow, &structProject); err != nil {
				serverError(w, err)
				return
			}
			access, err := flowAccess(ctx, db, requestUser(r), structFlow)
			if err != nil {
				serverError(w, err)
				return
			}
			if access == "" || structProject != project {
				http.Error(w, "you don't see the struct whose records this object is, so its records aren't shown", http.StatusForbidden)
				return
			}
			fieldsOf = store
		}
		out := queryPreview{Records: []previewRecord{}}
		if out.Fields, err = recordFields(ctx, db, fieldsOf); err != nil {
			serverError(w, err)
			return
		}
		q := body.Query
		parts, names := namedValues(q.Search, q.Like)
		out.Values = names
		if out.Problem = q.problem(); out.Problem == "" && q.Search != "" && store == 0 {
			out.Problem = searchUnshared
		}
		if out.Problem != "" {
			out.Problem = sentence(out.Problem)
			writeJSON(w, http.StatusOK, out)
			return
		}
		if err := previewRecords(ctx, db, project, object, store, &q, parts, body.Samples, &out); err != nil {
			var p *queryProblem
			if !errors.As(err, &p) {
				serverError(w, err)
				return
			}
			out.Problem = "The " + strings.TrimPrefix(p.msg, "Its ")
		}
		writeJSON(w, http.StatusOK, out)
	})
}

// The records the query hands in, with its values filled in from the
// samples, read as a step reads them but by no run, so leaving out none it
// holds, into out.
func previewRecords(ctx context.Context, db *sql.DB, project, object, store int64, q *linkQuery, parts []branchPart, samples map[string]string, out *queryPreview) error {
	given := sampledInputs(parts, samples)
	search, err := fillQuery(q.Search, given, true)
	if err != nil {
		return err
	}
	like, err := fillQuery(q.Like, given, false)
	if err != nil {
		return err
	}
	var n *searchNode
	if search != "" {
		n = anyValue(parseSearch(search))
	}
	out.NoWords = q.lookup() && len(likeWords(like)) == 0
	res, err := queryRecords(ctx, db, project, 0, object, store, q, n, like, nil)
	if err != nil {
		return err
	}
	out.Matched, out.More = res.matched, res.more
	for _, c := range res.picked {
		rec := previewRecord{ID: c.id, State: c.state, Content: json.RawMessage(c.content)}
		if !json.Valid(rec.Content) {
			rec.Content, _ = json.Marshal(c.content)
		}
		if q.lookup() {
			rec.Words = sharedWords(contentText(c.content), like)
		}
		out.Records = append(out.Records, rec)
	}
	return nil
}

// A message as a sentence: its first letter capital, a full stop at its end.
func sentence(msg string) string {
	r, n := utf8.DecodeRuneInString(msg)
	msg = string(unicode.ToUpper(r)) + msg[n:]
	if !strings.HasSuffix(msg, ".") {
		msg += "."
	}
	return msg
}
