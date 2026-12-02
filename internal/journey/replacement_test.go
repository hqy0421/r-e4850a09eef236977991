package journey_test

import (
	"reflect"
	"testing"
	"time"

	"fareweave/internal/cards"
	"fareweave/internal/events"
	"fareweave/internal/journey"
)

func fwParseTime(t *testing.T, value string) time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339, value)
	if err != nil {
		t.Fatal(err)
	}
	return at
}

func fwJBoard(id, card, run string, at time.Time, stop string, pos int, carrier string, paid int64) events.Assignment {
	return events.Assignment{
		Tap: events.Tap{
			ID: id, Card: card, RunID: run, Vehicle: "veh", Reader: "rdr",
			Code: "code", At: at, Kind: events.Board, Paid: paid,
		},
		Stop: stop, Position: pos, ServiceDay: "2026-01-31", Route: "route", Carrier: carrier,
	}
}

func fwJAlight(id, card, run string, at time.Time, stop string, pos int, carrier string) events.Assignment {
	return events.Assignment{
		Tap: events.Tap{
			ID: id, Card: card, RunID: run, Vehicle: "veh", Reader: "rdr",
			Code: "code", At: at, Kind: events.Alight, Paid: 0,
		},
		Stop: stop, Position: pos, ServiceDay: "2026-01-31", Route: "route", Carrier: carrier,
	}
}

func fwFindIssue(t *testing.T, result journey.Result, tapID, code string) bool {
	t.Helper()
	for _, issue := range result.Issues {
		if issue.TapID == tapID && issue.Code == code {
			return true
		}
	}
	return false
}

func fwReplacementLinks(t *testing.T) []cards.Replacement {
	t.Helper()
	return []cards.Replacement{{
		OldCard: "old-card", NewCard: "new-card",
		At: fwParseTime(t, "2026-02-01T03:50:00+08:00"),
	}}
}

// TestBuildLinkedContinuesOneJourneyAcrossCards is the core inheritance rule:
// the new card completes the old card's leg and joins the transfer leg using
// the original first boarding's 90-minute window; clearing sees one journey.
func TestBuildLinkedContinuesOneJourneyAcrossCards(t *testing.T) {
	first := fwParseTime(t, "2026-02-01T03:32:00+08:00")
	rows := []events.Assignment{
		fwJBoard("cr-board", "old-card", "run-a", first, "north", 0, "alder", 500),
		fwJAlight("cr-alight-a", "new-card", "run-a", fwParseTime(t, "2026-02-01T03:55:00+08:00"), "junction", 2, "alder"),
		fwJBoard("cr-transfer-b", "new-card", "run-b", fwParseTime(t, "2026-02-01T04:08:00+08:00"), "junction", 0, "birch", 0),
		fwJAlight("cr-alight-b", "new-card", "run-b", fwParseTime(t, "2026-02-01T04:24:00+08:00"), "south", 1, "birch"),
	}
	links := fwReplacementLinks(t)

	plain := journey.Build(rows)
	linked := journey.BuildLinked(rows, links)
	if !reflect.DeepEqual(plain, journey.BuildLinked(rows, nil)) {
		t.Fatal("BuildLinked with no links must match Build")
	}

	if len(linked.Journeys) != 1 {
		t.Fatalf("expected exactly one merged journey, got %+v (issues %+v)", linked.Journeys, linked.Issues)
	}
	j := linked.Journeys[0]
	if j.ID != "cr-board" || j.Card != "old-card" {
		t.Fatalf("journey identity = %q card %q, want cr-board / old-card", j.ID, j.Card)
	}
	if !j.FirstAt.Equal(first) {
		t.Fatalf("FirstAt = %v, want original first tap %v", j.FirstAt, first)
	}
	if len(j.Legs) != 2 {
		t.Fatalf("expected two legs across the card change, got %d: %+v", len(j.Legs), j.Legs)
	}
	if got := []int{j.Legs[0].Weight, j.Legs[1].Weight}; !reflect.DeepEqual(got, []int{2, 1}) {
		t.Fatalf("leg weights = %v, want [2 1]", got)
	}
	if j.Legs[0].Board.Tap.Card != "old-card" || j.Legs[0].Alight.Tap.Card != "new-card" {
		t.Fatalf("first leg did not bridge cards: %+v", j.Legs[0])
	}
	if j.Legs[1].Board.Tap.Card != "new-card" || j.Legs[1].Alight == nil {
		t.Fatalf("transfer leg not carried by new card: %+v", j.Legs[1])
	}
	if len(linked.Issues) != 0 {
		t.Fatalf("expected no issues, got %+v", linked.Issues)
	}
}

// TestBuildLinkedHoldsOldCardSwipeAfterReissue: the retired old card's later
// swipe is pending verification and must not steal the new card's alight.
func TestBuildLinkedHoldsOldCardSwipeAfterReissue(t *testing.T) {
	rows := []events.Assignment{
		fwJBoard("cr-board", "old-card", "run-a", fwParseTime(t, "2026-02-01T03:32:00+08:00"), "north", 0, "alder", 500),
		fwJAlight("cr-alight-a", "new-card", "run-a", fwParseTime(t, "2026-02-01T03:55:00+08:00"), "junction", 2, "alder"),
		fwJBoard("cr-transfer-b", "new-card", "run-b", fwParseTime(t, "2026-02-01T04:08:00+08:00"), "junction", 0, "birch", 0),
		fwJAlight("cr-old-rogue", "old-card", "run-b", fwParseTime(t, "2026-02-01T04:20:00+08:00"), "south", 1, "birch"),
		fwJAlight("cr-alight-b", "new-card", "run-b", fwParseTime(t, "2026-02-01T04:24:00+08:00"), "south", 1, "birch"),
	}
	result := journey.BuildLinked(rows, fwReplacementLinks(t))
	if !fwFindIssue(t, result, "cr-old-rogue", cards.IssueCardReplaced) {
		t.Fatalf("expected card_replaced issue for rogue tap, got %+v", result.Issues)
	}
	if len(result.Journeys) != 1 || len(result.Journeys[0].Legs) != 2 {
		t.Fatalf("expected one journey with two legs, got %+v", result.Journeys)
	}
	last := result.Journeys[0].Legs[1]
	if last.Alight == nil || last.Alight.Tap.ID != "cr-alight-b" {
		t.Fatalf("new card alight must close the transfer leg, got %+v", last.Alight)
	}
	for _, j := range result.Journeys {
		for _, leg := range j.Legs {
			if leg.Alight != nil && leg.Alight.Tap.ID == "cr-old-rogue" {
				t.Fatal("blocked old-card tap was attached to a leg")
			}
		}
	}
}

// TestBuildLinkedKeepsOriginalTransferDeadline: the 90-minute window is
// measured from the original first boarding even when the transfer board is
// presented on the replacement card.
func TestBuildLinkedKeepsOriginalTransferDeadline(t *testing.T) {
	links := fwReplacementLinks(t)

	// 98 minutes after the original first boarding: outside the window.
	late := []events.Assignment{
		fwJBoard("early-board", "old-card", "run-a", fwParseTime(t, "2026-02-01T03:32:00+08:00"), "north", 0, "alder", 500),
		fwJAlight("early-alight", "new-card", "run-a", fwParseTime(t, "2026-02-01T03:55:00+08:00"), "junction", 2, "alder"),
		fwJBoard("late-transfer", "new-card", "run-c", fwParseTime(t, "2026-02-01T05:10:00+08:00"), "junction", 0, "cedar", 0),
	}
	result := journey.BuildLinked(late, links)
	if !fwFindIssue(t, result, "late-transfer", "unqualified_transfer") {
		t.Fatalf("expected unqualified_transfer for late cross-card board, got %+v", result.Issues)
	}
	if len(result.Journeys) != 1 || len(result.Journeys[0].Legs) != 1 {
		t.Fatalf("late transfer must not append a leg: %+v", result.Journeys)
	}

	// Exactly 90 minutes after the first boarding is still within the window.
	boundary := []events.Assignment{
		fwJBoard("edge-board", "old-card", "run-a", fwParseTime(t, "2026-02-01T03:32:00+08:00"), "north", 0, "alder", 500),
		fwJAlight("edge-alight", "new-card", "run-a", fwParseTime(t, "2026-02-01T03:55:00+08:00"), "junction", 2, "alder"),
		fwJBoard("edge-transfer", "new-card", "run-c", fwParseTime(t, "2026-02-01T05:02:00+08:00"), "junction", 0, "cedar", 0),
	}
	ok := journey.BuildLinked(boundary, links)
	if len(ok.Journeys) != 1 || len(ok.Journeys[0].Legs) != 2 {
		t.Fatalf("transfer exactly at 90m must join: journeys=%+v issues=%+v", ok.Journeys, ok.Issues)
	}
}

// TestBuildLinkedEnforcesAlightOrderAcrossCards: an alight on the new card
// that is not farther along the run is rejected, leaving the leg provisional.
func TestBuildLinkedEnforcesAlightOrderAcrossCards(t *testing.T) {
	rows := []events.Assignment{
		fwJBoard("order-board", "old-card", "run-a", fwParseTime(t, "2026-02-01T03:32:00+08:00"), "north", 0, "alder", 500),
		fwJAlight("order-bad-alight", "new-card", "run-a", fwParseTime(t, "2026-02-01T03:55:00+08:00"), "north", 0, "alder"),
	}
	result := journey.BuildLinked(rows, fwReplacementLinks(t))
	if !fwFindIssue(t, result, "order-bad-alight", "invalid_alight_order") {
		t.Fatalf("expected invalid_alight_order, got %+v", result.Issues)
	}
	if !fwFindIssue(t, result, "order-board", "missing_alight") {
		t.Fatalf("unclosed leg should be flagged missing_alight, got %+v", result.Issues)
	}
	leg := result.Journeys[0].Legs[0]
	if leg.Alight != nil || leg.Weight != 1 {
		t.Fatalf("bad alight must not close the leg: %+v", leg)
	}
}

// TestBuildLinkedNewCardBeforeReissueDoesNotInherit: a new-card tap earlier
// than the reissue instant is treated under its own card identity.
func TestBuildLinkedNewCardBeforeReissueDoesNotInherit(t *testing.T) {
	rows := []events.Assignment{
		fwJBoard("old-board", "old-card", "run-a", fwParseTime(t, "2026-02-01T03:32:00+08:00"), "north", 0, "alder", 500),
		fwJAlight("new-early-alight", "new-card", "run-a", fwParseTime(t, "2026-02-01T03:40:00+08:00"), "quay", 1, "alder"),
	}
	result := journey.BuildLinked(rows, fwReplacementLinks(t))
	// The early new-card alight has no board on its own stream.
	if !fwFindIssue(t, result, "new-early-alight", "missing_board") {
		t.Fatalf("pre-issue new-card alight should not merge: %+v", result.Issues)
	}
	if len(result.Journeys) != 1 || result.Journeys[0].ID != "old-board" {
		t.Fatalf("old journey must remain separate: %+v", result.Journeys)
	}
	if result.Journeys[0].Legs[0].Alight != nil {
		t.Fatal("early new-card tap must not close the old leg")
	}
}
