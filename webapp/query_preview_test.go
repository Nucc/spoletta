package main

import (
	"slices"
	"testing"
)

// A preview fills a query's values in from samples as a run fills them in
// from what the process takes, and a value given no sample matches any
// record in a search and gives Most like no word.
func TestPreviewFillsSamples(t *testing.T) {
	q := linkQuery{Search: `@summary:{@Incoming.summary} -@owner:{@incoming.Owner} state:open`, Like: "{@Incoming.summary} {@Note}"}
	parts, names := namedValues(q.Search, q.Like)
	var keys []string
	for _, n := range names {
		keys = append(keys, n.Key+"="+n.Name)
	}
	if want := []string{"incoming.summary={@Incoming.summary}", "incoming.owner={@incoming.Owner}", "note={@Note}"}; !slices.Equal(keys, want) {
		t.Fatalf("values %v, want %v", keys, want)
	}

	given := sampledInputs(parts, map[string]string{"incoming.summary": `Login "SSO" times out`, "note": "slow checkout"})
	search, err := fillQuery(q.Search, given, true)
	if err != nil {
		t.Fatal(err)
	}
	if want := `@summary:"Login \"SSO\" times out" -@owner:"` + unsampled + `" state:open`; search != want {
		t.Errorf("search filled in %q, want %q", search, want)
	}
	like, err := fillQuery(q.Like, given, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := likeWords(like); !slices.Equal(got, []string{"login", "sso", "times", "out", "slow", "checkout"}) {
		t.Errorf("like filled in %q, its words %v", like, got)
	}

	// Without samples, Most like has no word.
	like, err = fillQuery(q.Like, sampledInputs(parts, nil), false)
	if err != nil || len(likeWords(like)) != 0 {
		t.Errorf("like without samples %q (%v), want no words", like, err)
	}
}

func TestAnyValue(t *testing.T) {
	row := map[int][]string{}
	tb := newSearchTable()
	summary := tb.facet(".summary", facet{Key: "@summary", Label: "summary", Kind: "field", Field: "summary"})
	state := tb.facet("state", facet{Key: "state", Label: "State"})
	row[summary] = []string{"Login times out"}
	row[state] = []string{"closed"}
	s := tb.search()
	for _, c := range []struct {
		search string
		want   bool
	}{
		{`@summary:"` + unsampled + `"`, true},
		{`-@summary:"` + unsampled + `"`, true},
		{`"` + unsampled + `"`, true},
		{`@summary:"` + unsampled + `" state:open`, false},
		{`@summary:"` + unsampled + `" OR state:open`, true},
		{`@summary:"nothing like it"`, false},
		{`@summary:"login times out" state:closed`, true},
	} {
		if got := s.matches(anyValue(parseSearch(c.search)), row); got != c.want {
			t.Errorf("%q matches %v, want %v", c.search, got, c.want)
		}
	}
}

func TestSharedWords(t *testing.T) {
	if got := sharedWords("Login times out on the SSO page", "SSO login page is slow, login"); !slices.Equal(got, []string{"sso", "login", "page"}) {
		t.Errorf("shared words %v", got)
	}
	if got := sharedWords("Checkout is blank", "login"); len(got) != 0 {
		t.Errorf("shared words %v, want none", got)
	}
}
