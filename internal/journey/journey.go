// Package journey pairs taps and groups successive paid and transfer legs.
package journey

import (
	"time"

	"fareweave/internal/cards"
	"fareweave/internal/events"
)

const TransferWindow = 90 * time.Minute

type Leg struct {
	Board  events.Assignment  `json:"board"`
	Alight *events.Assignment `json:"alight,omitempty"`
	Weight int                `json:"weight"`
}

type Journey struct {
	ID         string    `json:"id"`
	Card       string    `json:"card"`
	FirstAt    time.Time `json:"first_at"`
	ServiceDay string    `json:"service_day"`
	Paid       int64     `json:"paid_cents"`
	Legs       []Leg     `json:"legs"`
}

type Issue struct {
	TapID string `json:"tap_id"`
	Code  string `json:"code"`
}

type Result struct {
	Journeys []Journey `json:"journeys"`
	Issues   []Issue   `json:"issues"`
}

type cursor struct {
	index int
}

// streamRow is one ordered assignment annotated with the continuity stream
// key the state machine tracks and an optional card-gate issue.
type streamRow struct {
	row    events.Assignment
	stream string
	gate   string
}

// Build reconstructs journeys for taps that already carry their card
// identity. Rows must be in the canonical Ordered order.
func Build(rows []events.Assignment) Result {
	linked := make([]streamRow, len(rows))
	for i, row := range rows {
		linked[i] = streamRow{row: row, stream: row.Tap.Card}
	}
	return build(linked)
}

// BuildLinked reconstructs journeys while honouring card replacement links.
// Taps on a replacement card at or after the reissue instant join the
// original card's stream, so the inherited paid journey keeps its original
// ID, first boarding time and transfer deadline. Taps on a retired old card
// strictly after its reissue instant are recorded as pending-verification
// issues and never enter a journey.
func BuildLinked(rows []events.Assignment, links []cards.Replacement) Result {
	linked := make([]streamRow, 0, len(rows))
	for _, row := range rows {
		sr := streamRow{row: row, stream: row.Tap.Card}
		resolution := cards.Resolve(links, row.Tap.Card, row.Tap.At)
		sr.stream = resolution.Stream
		if resolution.Blocked {
			sr.gate = resolution.Issue
		}
		linked = append(linked, sr)
	}
	return build(linked)
}

func build(rows []streamRow) Result {
	result := Result{Journeys: []Journey{}, Issues: []Issue{}}
	cursors := make(map[string]cursor)
	for _, sr := range rows {
		row := sr.row
		if row.Issue != "" {
			result.addIssue(row.Tap.ID, row.Issue)
			continue
		}
		if sr.gate != "" {
			result.addIssue(row.Tap.ID, sr.gate)
			continue
		}
		current, known := cursors[sr.stream]
		if row.Tap.Kind == events.Alight {
			if !known {
				result.addIssue(row.Tap.ID, "missing_board")
				continue
			}
			j := &result.Journeys[current.index]
			leg := &j.Legs[len(j.Legs)-1]
			switch {
			case leg.Alight != nil || leg.Board.Tap.RunID != row.Tap.RunID:
				result.addIssue(row.Tap.ID, "missing_board")
			case !row.Tap.At.After(leg.Board.Tap.At) || row.Position <= leg.Board.Position:
				result.addIssue(row.Tap.ID, "invalid_alight_order")
			default:
				leg.Alight = &row
				leg.Weight = row.Position - leg.Board.Position
			}
			continue
		}

		if row.Tap.Paid > 0 {
			cursors[sr.stream] = cursor{index: len(result.Journeys)}
			result.Journeys = append(result.Journeys, Journey{
				ID: row.Tap.ID, Card: row.Tap.Card, FirstAt: row.Tap.At,
				ServiceDay: row.ServiceDay, Paid: row.Tap.Paid,
				Legs: []Leg{{Board: row, Weight: 1}},
			})
			continue
		}
		if known {
			j := &result.Journeys[current.index]
			previous := j.Legs[len(j.Legs)-1]
			if previous.Alight != nil && previous.Alight.Stop == row.Stop &&
				row.Tap.At.Sub(j.FirstAt) <= TransferWindow {
				j.Legs = append(j.Legs, Leg{Board: row, Weight: 1})
				continue
			}
		}
		result.addIssue(row.Tap.ID, "unqualified_transfer")
	}
	for _, j := range result.Journeys {
		for _, leg := range j.Legs {
			if leg.Alight == nil {
				result.addIssue(leg.Board.Tap.ID, "missing_alight")
			}
		}
	}
	return result
}

func (r *Result) addIssue(tap, code string) {
	r.Issues = append(r.Issues, Issue{TapID: tap, Code: code})
}
