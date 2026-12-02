package cards

import (
	"reflect"
	"testing"
	"time"
)

func fwMustTime(t *testing.T, value string) time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339, value)
	if err != nil {
		t.Fatal(err)
	}
	return at
}

func TestPutUpsertsByOldCardAndInstant(t *testing.T) {
	r := New()
	at := fwMustTime(t, "2026-02-01T03:50:00+08:00")
	if err := r.Put(Replacement{OldCard: "old", NewCard: "new", At: at}); err != nil {
		t.Fatal(err)
	}
	// Identical replay is stored once.
	if err := r.Put(Replacement{OldCard: "old", NewCard: "new", At: at.Add(0)}); err != nil {
		t.Fatal(err)
	}
	if len(r.Replacements) != 1 {
		t.Fatalf("expected one link, got %#v", r.Replacements)
	}
	// Same old card and instant with a corrected new card replaces.
	corrected := at.UTC()
	if err := r.Put(Replacement{OldCard: "old", NewCard: "newer", At: corrected}); err != nil {
		t.Fatal(err)
	}
	if got := r.Replacements[0].NewCard; got != "newer" {
		t.Fatalf("correction = %q, want newer", got)
	}
	if _, found := r.Find("old", at); !found {
		t.Fatal("Find did not locate the link")
	}
}

func TestPutRejectsInvalidLinks(t *testing.T) {
	r := New()
	at := time.Now()
	cases := []Replacement{
		{OldCard: "", NewCard: "new", At: at},
		{OldCard: "old", NewCard: "", At: at},
		{OldCard: "same", NewCard: "same", At: at},
		{OldCard: "old", NewCard: "new", At: time.Time{}},
	}
	for i, rep := range cases {
		if err := r.Put(rep); err == nil {
			t.Errorf("case %d: expected validation error for %#v", i, rep)
		}
	}
	if len(r.Replacements) != 0 {
		t.Fatalf("invalid links were stored: %#v", r.Replacements)
	}
}

func TestResolveGateAndStreamBoundaries(t *testing.T) {
	at := fwMustTime(t, "2026-02-01T03:50:00+08:00") // 2026-01-31T19:50:00Z
	links := []Replacement{{OldCard: "old", NewCard: "new", At: at}}

	cases := []struct {
		name    string
		card    string
		at      time.Time
		stream  string
		blocked bool
		issue   string
	}{
		{name: "old tap before reissue stays on old stream", card: "old", at: at.Add(-time.Minute), stream: "old"},
		{name: "old tap exactly at reissue is not blocked", card: "old", at: at, stream: "old"},
		{name: "old tap after reissue is held", card: "old", at: at.Add(time.Minute), stream: "old", blocked: true, issue: IssueCardReplaced},
		{name: "new tap before reissue cannot inherit", card: "new", at: at.Add(-time.Minute), stream: "new"},
		{name: "new tap exactly at reissue merges", card: "new", at: at, stream: "old"},
		{name: "new tap after reissue merges", card: "new", at: at.Add(5 * time.Minute), stream: "old"},
		{name: "unrelated card is its own stream", card: "stranger", at: at.Add(time.Hour), stream: "stranger"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Resolve(links, tc.card, tc.at)
			if got.Stream != tc.stream || got.Blocked != tc.blocked || got.Issue != tc.issue {
				t.Fatalf("Resolve = %+v, want stream %q blocked %v issue %q", got, tc.stream, tc.blocked, tc.issue)
			}
		})
	}
}

func TestResolveChainedReissues(t *testing.T) {
	t1 := fwMustTime(t, "2026-02-01T03:50:00+08:00")
	t2 := fwMustTime(t, "2026-02-01T05:00:00+08:00")
	links := []Replacement{
		{OldCard: "a", NewCard: "b", At: t1},
		{OldCard: "b", NewCard: "c", At: t2},
	}
	// b continues a between the two reissues.
	if got := Resolve(links, "b", t1.Add(time.Minute)); got.Stream != "a" || got.Blocked {
		t.Fatalf("b mid-chain resolution = %+v", got)
	}
	// b after its own replacement is held.
	if got := Resolve(links, "b", t2.Add(time.Minute)); !got.Blocked || got.Issue != IssueCardReplaced {
		t.Fatalf("retired b resolution = %+v", got)
	}
	// c at/after its issue walks the whole chain to the original card.
	if got := Resolve(links, "c", t2); got.Stream != "a" || got.Blocked {
		t.Fatalf("c at issue resolution = %+v, want stream a", got)
	}
	if got := Resolve(links, "c", t2.Add(10*time.Minute)); got.Stream != "a" {
		t.Fatalf("c later resolution = %+v, want stream a", got)
	}
	// c before its own issue cannot cross the second hop.
	if got := Resolve(links, "c", t2.Add(-time.Minute)); got.Stream != "c" {
		t.Fatalf("c before issue resolution = %+v, want stream c", got)
	}
	// a after the first reissue is held even though a is the chain root.
	if got := Resolve(links, "a", t1.Add(time.Second)); !got.Blocked {
		t.Fatalf("retired a resolution = %+v", got)
	}
}

func TestGroupConnectsChain(t *testing.T) {
	links := []Replacement{
		{OldCard: "a", NewCard: "b", At: fwMustTime(t, "2026-01-01T00:00:00Z")},
		{OldCard: "b", NewCard: "c", At: fwMustTime(t, "2026-02-01T00:00:00Z")},
	}
	got := Group(links, "c")
	want := map[string]bool{"a": true, "b": true, "c": true}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Group(c) = %v, want %v", got, want)
	}
	if got := Group(links, "lonely"); !got["lonely"] || len(got) != 1 {
		t.Fatalf("Group(lonely) = %v", got)
	}
}
