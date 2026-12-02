package httpapi_test

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"fareweave/internal/cards"
	"fareweave/internal/clearing"
	"fareweave/internal/events"
	"fareweave/internal/httpapi"
	"fareweave/internal/journey"
)

func fwCardSampleSteps(t *testing.T) []step {
	t.Helper()
	raw, err := os.ReadFile("../../samples/card-replacement.json")
	if err != nil {
		t.Fatal(err)
	}
	var steps []step
	if err := json.Unmarshal(raw, &steps); err != nil {
		t.Fatal(err)
	}
	return steps
}

type fwCardView struct {
	Card         string              `json:"card"`
	Stream       string              `json:"stream"`
	Replacements []cards.Replacement `json:"replacements"`
}

func fwCardHasIssue(issues []journey.Issue, tapID, code string) bool {
	for _, issue := range issues {
		if issue.TapID == tapID && issue.Code == code {
			return true
		}
	}
	return false
}

// TestCardReplacementSampleScenario replays samples/card-replacement.json and
// verifies inheritance, the old-card gate, one-journey clearing and restart
// durability.
func TestCardReplacementSampleScenario(t *testing.T) {
	file := filepath.Join(t.TempDir(), "state.json")
	h := httpapi.New(open(t, file), fixedNow)
	steps := fwCardSampleSteps(t)
	if len(steps) != 21 {
		t.Fatalf("sample has %d steps, want 21", len(steps))
	}

	for i := 0; i <= 4; i++ {
		request(t, h, steps[i], http.StatusNoContent)
	}
	request(t, h, steps[5], http.StatusCreated)   // original paid board on gold-0001
	request(t, h, steps[6], http.StatusNoContent) // reissue gold-0001 -> gold-0002

	links := parse[[]cards.Replacement](t, request(t, h, steps[7], http.StatusOK))
	if len(links) != 1 || links[0].OldCard != "gold-0001" || links[0].NewCard != "gold-0002" {
		t.Fatalf("unexpected replacement list: %+v", links)
	}

	for i := 8; i <= 11; i++ {
		request(t, h, steps[i], http.StatusCreated)
	}

	newView := parse[journey.Result](t, request(t, h, steps[12], http.StatusOK))
	if len(newView.Journeys) != 1 {
		t.Fatalf("new card view: %+v issues %+v", newView.Journeys, newView.Issues)
	}
	j := newView.Journeys[0]
	if j.ID != "cr-board" || j.Card != "gold-0001" {
		t.Fatalf("merged journey identity = %q card %q", j.ID, j.Card)
	}
	if len(j.Legs) != 2 {
		t.Fatalf("want two cross-card legs, got %d", len(j.Legs))
	}
	check(t, "cross-card leg weights", []int{j.Legs[0].Weight, j.Legs[1].Weight}, []int{2, 1})
	if j.Legs[0].Board.Tap.Card != "gold-0001" || j.Legs[0].Alight.Tap.Card != "gold-0002" {
		t.Fatalf("first leg must bridge cards: %+v", j.Legs[0])
	}
	if j.Legs[1].Board.Tap.Card != "gold-0002" {
		t.Fatalf("transfer leg must be on the new card: %+v", j.Legs[1])
	}
	if len(newView.Issues) != 1 || !fwCardHasIssue(newView.Issues, "cr-old-rogue", cards.IssueCardReplaced) {
		t.Fatalf("expected only card_replaced for cr-old-rogue, got %+v", newView.Issues)
	}

	oldBody := request(t, h, steps[13], http.StatusOK)
	newBody := request(t, h, steps[12], http.StatusOK)
	check(t, "old and new card views agree", string(oldBody), string(newBody))

	storedBoard := parse[events.Assignment](t, request(t, h, steps[14], http.StatusOK))
	check(t, "old card evidence keeps original card", storedBoard.Tap.Card, "gold-0001")

	jan := parse[clearing.Report](t, request(t, h, steps[15], http.StatusOK))
	check(t, "January totals", jan.Totals, clearing.Allocation{"alder": 500})
	if len(jan.Postings) != 1 || jan.Postings[0].JourneyID != "cr-board" {
		t.Fatalf("January postings: %+v", jan.Postings)
	}
	check(t, "January issues", len(jan.Issues), 0)

	janReceipt := request(t, h, steps[16], http.StatusOK)
	repeatJan := request(t, h, steps[16], http.StatusOK)
	check(t, "repeat January close returns receipt", string(repeatJan), string(janReceipt))

	feb := parse[clearing.Report](t, request(t, h, steps[17], http.StatusOK))
	check(t, "February delta", feb.Totals, clearing.Allocation{"alder": -167, "birch": 167})
	if len(feb.Postings) != 1 {
		t.Fatalf("expected one journey posting, got %+v", feb.Postings)
	}
	p := feb.Postings[0]
	check(t, "single journey id", p.JourneyID, "cr-board")
	check(t, "origin stays January", p.OriginCycle, "2026-01")
	check(t, "target across both cards", p.Target, clearing.Allocation{"alder": 333, "birch": 167})
	check(t, "previously posted", p.PreviouslyPaid, clearing.Allocation{"alder": 500})
	check(t, "delta", p.Delta, clearing.Allocation{"alder": -167, "birch": 167})
	if !fwCardHasIssue(feb.Issues, "cr-old-rogue", cards.IssueCardReplaced) {
		t.Fatalf("February report must carry pending-verification issue: %+v", feb.Issues)
	}
	request(t, h, steps[18], http.StatusOK)

	rec := parse[clearing.Reconciliation](t, request(t, h, steps[19], http.StatusOK))
	check(t, "February activity", rec.Activity, clearing.Allocation{"alder": -167, "birch": 167})
	check(t, "February opening", rec.Opening, clearing.Allocation{"alder": 500})
	check(t, "February closing", rec.Closing, clearing.Allocation{"alder": 333, "birch": 167})
	check(t, "reconciliation difference", len(rec.Difference), 0)

	view := parse[fwCardView](t, request(t, h, steps[20], http.StatusOK))
	check(t, "new card stream root", view.Stream, "gold-0001")
	check(t, "card view edges", len(view.Replacements), 1)

	// Restart from the same ledger: replacement and frozen receipts survive.
	h = httpapi.New(open(t, file), fixedNow)
	linksAfter := parse[[]cards.Replacement](t, request(t, h, steps[7], http.StatusOK))
	check(t, "replacement durable", len(linksAfter), 1)
	rebuilt := parse[journey.Result](t, request(t, h, steps[12], http.StatusOK))
	if len(rebuilt.Journeys) != 1 || len(rebuilt.Journeys[0].Legs) != 2 {
		t.Fatalf("journey did not survive restart: %+v", rebuilt)
	}
	immutable := request(t, h, step{Method: "GET", Path: "/cycles/2026-01"}, http.StatusOK)
	check(t, "January receipt immutable after restart", string(immutable), string(janReceipt))
}

// TestCardReplacementEndpointContractAndReplay covers the publish endpoints,
// idempotent replay, conflict and the alternate field/path spellings.
func TestCardReplacementEndpointContractAndReplay(t *testing.T) {
	h := httpapi.New(open(t, filepath.Join(t.TempDir(), "state.json")), fixedNow)

	canonical := map[string]any{
		"old_card": "card-a", "new_card": "card-b",
		"at": "2026-03-01T10:00:00Z",
	}
	body, _ := json.Marshal(canonical)
	created := parse[cards.Replacement](t, request(t, h, step{
		Method: "POST", Path: "/cards/replacements", Body: body,
	}, http.StatusCreated))
	check(t, "created old", created.OldCard, "card-a")
	check(t, "created new", created.NewCard, "card-b")

	// Identical replay returns the stored link with 200.
	replayed := request(t, h, step{Method: "POST", Path: "/cards/replacements", Body: body}, http.StatusOK)
	replayedLink := parse[cards.Replacement](t, replayed)
	if !replayedLink.At.Equal(created.At) || replayedLink.NewCard != created.NewCard {
		t.Fatalf("replay link %+v does not match %+v", replayedLink, created)
	}

	// Same natural key, different new card is a conflict.
	conflictBody, _ := json.Marshal(map[string]any{
		"old_card": "card-a", "new_card": "card-c", "at": "2026-03-01T10:00:00Z",
	})
	request(t, h, step{Method: "POST", Path: "/cards/replacements", Body: conflictBody}, http.StatusConflict)

	// Tolerant field spellings on the action alias route.
	aliasBody, _ := json.Marshal(map[string]any{
		"old": "card-x", "new": "card-y", "replaced_at": "2026-03-02T10:00:00Z",
	})
	request(t, h, step{Method: "POST", Path: "/cards/replace", Body: aliasBody}, http.StatusCreated)

	// Path-style publish with camelCase time alias.
	pathBody, _ := json.Marshal(map[string]any{
		"newCard": "card-z", "effectiveAt": "2026-03-03T10:00:00Z",
	})
	request(t, h, step{Method: "PUT", Path: "/cards/card-x/replacement", Body: pathBody}, http.StatusNoContent)
	edges := parse[[]cards.Replacement](t, request(t, h, step{
		Method: "GET", Path: "/cards/card-x/replacements",
	}, http.StatusOK))
	if len(edges) != 2 {
		t.Fatalf("card-x should have two links, got %+v", edges)
	}

	// The /catalog prefix alias accepts the canonical contract too.
	catalogBody, _ := json.Marshal(map[string]any{
		"oldCard": "cat-old", "newCard": "cat-new", "at": "2026-04-01T00:00:00Z",
	})
	request(t, h, step{Method: "PUT", Path: "/catalog/replacements", Body: catalogBody}, http.StatusNoContent)
	catalogLinks := parse[[]cards.Replacement](t, request(t, h, step{
		Method: "GET", Path: "/catalog/replacements",
	}, http.StatusOK))
	found := false
	for _, link := range catalogLinks {
		if link.OldCard == "cat-old" && link.NewCard == "cat-new" {
			found = true
		}
	}
	if !found {
		t.Fatalf("/catalog/replacements alias missing link: %+v", catalogLinks)
	}

	// Validation failures are 400.
	badBody, _ := json.Marshal(map[string]any{"old_card": "", "new_card": "x", "at": "2026-04-01T00:00:00Z"})
	request(t, h, step{Method: "PUT", Path: "/cards/replacements", Body: badBody}, http.StatusBadRequest)
	request(t, h, step{Method: "PUT", Path: "/cards/replacements", Body: []byte("{not-json")}, http.StatusBadRequest)

	// Collection view object and bare array agree.
	collection := parse[struct {
		Replacements []cards.Replacement `json:"replacements"`
	}](t, request(t, h, step{Method: "GET", Path: "/cards"}, http.StatusOK))
	if len(collection.Replacements) != len(catalogLinks) {
		t.Fatalf("GET /cards has %d links, bare collection has %d", len(collection.Replacements), len(catalogLinks))
	}
}

// TestCardReplacementAfterClosedCycle verifies the narrative ordering where
// the old card's paid journey is closed in January, the card is lost and
// reissued afterwards, and the new card's February continuation still settles
// as the same single journey with a carrier adjustment.
func TestCardReplacementAfterClosedCycle(t *testing.T) {
	h := httpapi.New(open(t, filepath.Join(t.TempDir(), "state.json")), fixedNow)

	put := func(path string, body map[string]any, want int) {
		t.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		request(t, h, step{Method: http.MethodPut, Path: path, Body: raw}, want)
	}
	post := func(path string, body map[string]any, want int) []byte {
		t.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		return request(t, h, step{Method: http.MethodPost, Path: path, Body: raw}, want)
	}

	put("/catalog/aliases", map[string]any{"code": "dock-n", "stop": "north", "from": "2025-01-01T00:00:00+08:00"}, http.StatusNoContent)
	put("/catalog/aliases", map[string]any{"code": "dock-x", "stop": "junction", "from": "2025-01-01T00:00:00+08:00"}, http.StatusNoContent)
	put("/catalog/aliases", map[string]any{"code": "dock-s", "stop": "south", "from": "2025-01-01T00:00:00+08:00"}, http.StatusNoContent)
	put("/catalog/runs", map[string]any{
		"id": "A-0131", "route": "N7", "carrier": "alder", "vehicle": "N27",
		"start": "2026-02-01T03:20:00+08:00", "end": "2026-02-01T04:00:00+08:00",
		"stops": []string{"north", "quay", "junction"},
	}, http.StatusNoContent)
	put("/catalog/runs", map[string]any{
		"id": "B-0201", "route": "S4", "carrier": "birch", "vehicle": "S42",
		"start": "2026-02-01T04:05:00+08:00", "end": "2026-02-01T04:30:00+08:00",
		"stops": []string{"junction", "south"},
	}, http.StatusNoContent)

	post("/taps", map[string]any{
		"id": "late-board", "card": "lp-old", "run_id": "A-0131", "vehicle": "N27",
		"reader": "N27-front", "code": "dock-n", "at": "2026-02-01T03:32:00+08:00",
		"kind": "board", "paid_cents": 500,
	}, http.StatusCreated)

	janPreview := parse[clearing.Report](t, request(t, h, step{Method: "GET", Path: "/cycles/2026-01/preview"}, http.StatusOK))
	check(t, "january before reissue totals", janPreview.Totals, clearing.Allocation{"alder": 500})
	janReceipt := post("/cycles/2026-01/close", map[string]any{}, http.StatusOK)

	// The reissue is published only after January is frozen.
	put("/cards/replacements", map[string]any{
		"old_card": "lp-old", "new_card": "lp-new", "at": "2026-02-01T03:50:00+08:00",
	}, http.StatusNoContent)

	post("/taps", map[string]any{
		"id": "late-a-alight", "card": "lp-new", "run_id": "A-0131", "vehicle": "N27",
		"reader": "N27-rear", "code": "dock-x", "at": "2026-02-01T03:55:00+08:00",
		"kind": "alight", "paid_cents": 0,
	}, http.StatusCreated)
	post("/taps", map[string]any{
		"id": "late-b-board", "card": "lp-new", "run_id": "B-0201", "vehicle": "S42",
		"reader": "S42-front", "code": "dock-x", "at": "2026-02-01T04:08:00+08:00",
		"kind": "board", "paid_cents": 0,
	}, http.StatusCreated)
	post("/taps", map[string]any{
		"id": "late-rogue", "card": "lp-old", "run_id": "B-0201", "vehicle": "S42",
		"reader": "S42-rear", "code": "dock-s", "at": "2026-02-01T04:20:00+08:00",
		"kind": "alight", "paid_cents": 0,
	}, http.StatusCreated)
	post("/taps", map[string]any{
		"id": "late-b-alight", "card": "lp-new", "run_id": "B-0201", "vehicle": "S42",
		"reader": "S42-rear", "code": "dock-s", "at": "2026-02-01T04:24:00+08:00",
		"kind": "alight", "paid_cents": 0,
	}, http.StatusCreated)

	built := parse[journey.Result](t, request(t, h, step{Method: "GET", Path: "/journeys/lp-new"}, http.StatusOK))
	if len(built.Journeys) != 1 || built.Journeys[0].ID != "late-board" {
		t.Fatalf("new card must inherit the frozen journey id: %+v", built.Journeys)
	}
	check(t, "late cross-card weights", []int{built.Journeys[0].Legs[0].Weight, built.Journeys[0].Legs[1].Weight}, []int{2, 1})
	if !fwCardHasIssue(built.Issues, "late-rogue", cards.IssueCardReplaced) || len(built.Issues) != 1 {
		t.Fatalf("expected single card_replaced issue, got %+v", built.Issues)
	}

	feb := parse[clearing.Report](t, request(t, h, step{Method: "GET", Path: "/cycles/2026-02/preview"}, http.StatusOK))
	check(t, "february delta after late reissue", feb.Totals, clearing.Allocation{"alder": -167, "birch": 167})
	if len(feb.Postings) != 1 || feb.Postings[0].JourneyID != "late-board" {
		t.Fatalf("must adjust the original journey only: %+v", feb.Postings)
	}
	check(t, "february target", feb.Postings[0].Target, clearing.Allocation{"alder": 333, "birch": 167})

	post("/cycles/2026-02/close", map[string]any{}, http.StatusOK)
	frozenJan := request(t, h, step{Method: "GET", Path: "/cycles/2026-01"}, http.StatusOK)
	check(t, "january receipt stays frozen", string(frozenJan), string(janReceipt))
}
