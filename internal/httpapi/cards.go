package httpapi

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"fareweave/internal/cards"
	"fareweave/internal/ledger"
)

// replacementRequest accepts the canonical contract fields (old_card,
// new_card, at) plus the common spellings used by desk clients. The decoder
// is intentionally permissive about unknown keys so reissue records can be
// published by the operating desk or by replay scripts.
type replacementRequest struct {
	OldCard string    `json:"old_card"`
	NewCard string    `json:"new_card"`
	At      time.Time `json:"at"`

	OldPlain      string `json:"old"`
	OldCamel      string `json:"oldCard"`
	LostCard      string `json:"lost_card"`
	LostCardCamel string `json:"lostCard"`
	FromCard      string `json:"from_card"`
	PreviousCard  string `json:"previous_card"`
	SourceCard    string `json:"source_card"`
	Card          string `json:"card"`

	NewPlain         string `json:"new"`
	NewCamel         string `json:"newCard"`
	Replacement      string `json:"replacement"`
	ReplacementCard  string `json:"replacement_card"`
	ReplacementCamel string `json:"replacementCard"`
	ReissuedCard     string `json:"reissued_card"`
	ToCard           string `json:"to_card"`
	SuccessorCard    string `json:"successor_card"`
	NewCardNumber    string `json:"new_card_number"`
	NewCardNo        string `json:"new_card_no"`

	ReplacedAt       time.Time `json:"replaced_at"`
	ReplacedAtCamel  time.Time `json:"replacedAt"`
	ReplacementAt    time.Time `json:"replacement_at"`
	ReissueAt        time.Time `json:"reissue_at"`
	IssuedAt         time.Time `json:"issued_at"`
	EffectiveAt      time.Time `json:"effective_at"`
	EffectiveFrom    time.Time `json:"effective_from"`
	EffectiveAtCamel time.Time `json:"effectiveAt"`
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func (q replacementRequest) asReplacement(pathOld string) (cards.Replacement, error) {
	oldCard := firstNonEmpty(
		q.OldCard, q.OldPlain, q.OldCamel, q.LostCard, q.LostCardCamel,
		q.FromCard, q.PreviousCard, q.SourceCard, q.Card, pathOld,
	)
	newCard := firstNonEmpty(
		q.NewCard, q.NewPlain, q.NewCamel, q.Replacement, q.ReplacementCard,
		q.ReplacementCamel, q.ReissuedCard, q.ToCard, q.SuccessorCard,
		q.NewCardNumber, q.NewCardNo,
	)
	at := q.At
	for _, candidate := range []time.Time{
		q.ReplacedAt, q.ReplacedAtCamel, q.ReplacementAt, q.ReissueAt,
		q.IssuedAt, q.EffectiveAt, q.EffectiveFrom, q.EffectiveAtCamel,
	} {
		if at.IsZero() && !candidate.IsZero() {
			at = candidate
		}
	}
	rep := cards.Replacement{OldCard: oldCard, NewCard: newCard, At: at}
	if err := rep.Validate(); err != nil {
		return cards.Replacement{}, problem{status: http.StatusBadRequest, detail: err.Error()}
	}
	return rep, nil
}

func decodeReplacement(w http.ResponseWriter, r *http.Request) (replacementRequest, bool) {
	var req replacementRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	if err := decoder.Decode(&req); err != nil {
		reject(w, problem{status: http.StatusBadRequest, detail: err.Error()})
		return req, false
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		reject(w, problem{status: http.StatusBadRequest, detail: "expected exactly one JSON value"})
		return req, false
	}
	return req, true
}

func (a *API) listCards(w http.ResponseWriter, _ *http.Request) {
	s, ok := a.read(w)
	if !ok {
		return
	}
	links := s.Cards.Replacements
	if links == nil {
		links = []cards.Replacement{}
	}
	write(w, http.StatusOK, struct {
		Replacements []cards.Replacement `json:"replacements"`
	}{Replacements: links})
}

func (a *API) listReplacements(w http.ResponseWriter, _ *http.Request) {
	s, ok := a.read(w)
	if !ok {
		return
	}
	links := s.Cards.Replacements
	if links == nil {
		links = []cards.Replacement{}
	}
	write(w, http.StatusOK, links)
}

func (a *API) getCard(w http.ResponseWriter, r *http.Request) {
	s, ok := a.read(w)
	if !ok {
		return
	}
	card := r.PathValue("card")
	edges := s.Cards.EdgesTouching(card)
	if edges == nil {
		edges = []cards.Replacement{}
	}
	write(w, http.StatusOK, struct {
		Card         string              `json:"card"`
		Stream       string              `json:"stream"`
		Replacements []cards.Replacement `json:"replacements"`
	}{
		Card:         card,
		Stream:       cards.Root(s.Cards.Replacements, card, a.now().UTC()),
		Replacements: edges,
	})
}

func (a *API) cardReplacements(w http.ResponseWriter, r *http.Request) {
	s, ok := a.read(w)
	if !ok {
		return
	}
	edges := s.Cards.EdgesTouching(r.PathValue("card"))
	if edges == nil {
		edges = []cards.Replacement{}
	}
	write(w, http.StatusOK, edges)
}

func (a *API) putReplacement(w http.ResponseWriter, r *http.Request) {
	a.saveReplacement(w, r, "", false)
}

func (a *API) postReplacement(w http.ResponseWriter, r *http.Request) {
	a.saveReplacement(w, r, "", true)
}

func (a *API) putPathReplacement(w http.ResponseWriter, r *http.Request) {
	a.saveReplacement(w, r, r.PathValue("oldCard"), false)
}

func (a *API) postPathReplacement(w http.ResponseWriter, r *http.Request) {
	a.saveReplacement(w, r, r.PathValue("oldCard"), true)
}

// saveReplacement publishes a reissue link. PUT semantics upsert by
// (old card, effective instant) and answer 204; POST semantics record a new
// fact, answering 201 with the link, 200 for an identical replay and 409 for a
// conflicting link at the same natural key.
func (a *API) saveReplacement(w http.ResponseWriter, r *http.Request, pathOld string, create bool) {
	req, ok := decodeReplacement(w, r)
	if !ok {
		return
	}
	rep, err := req.asReplacement(pathOld)
	if err != nil {
		reject(w, err)
		return
	}

	if !create {
		if a.update(w, func(s *ledger.State) (bool, error) {
			if err := s.Cards.Put(rep); err != nil {
				return false, problem{status: http.StatusBadRequest, detail: err.Error()}
			}
			return true, nil
		}) {
			w.WriteHeader(http.StatusNoContent)
		}
		return
	}

	stored := rep
	status := http.StatusCreated
	if !a.update(w, func(s *ledger.State) (bool, error) {
		if existing, found := s.Cards.Find(rep.OldCard, rep.At); found {
			if existing.NewCard == rep.NewCard && existing.At.Equal(rep.At) {
				stored = existing
				status = http.StatusOK
				return false, nil
			}
			return false, problem{
				status: http.StatusConflict,
				detail: "a replacement for this old card and time already exists with a different new card",
			}
		}
		if err := s.Cards.Put(rep); err != nil {
			return false, problem{status: http.StatusBadRequest, detail: err.Error()}
		}
		stored = rep
		return true, nil
	}) {
		return
	}
	write(w, status, stored)
}
