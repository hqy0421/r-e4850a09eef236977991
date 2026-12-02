// Package cards records lost-card reissues and resolves taps onto the
// continuity stream that survives a card replacement.
//
// A replacement links the old card to the new card at an effective instant
// (the reissue moment). The new card may continue the old card's open paid
// journey only from that instant on; a tap on the retired old card after the
// instant is unresolved evidence (pending verification). Chains of repeated
// reissues are supported.
package cards

import (
	"errors"
	"sort"
	"strings"
	"time"
)

// IssueCardReplaced marks a tap made on a card after that card had been
// replaced. Such evidence is accepted and held for verification rather than
// reconstructed into a journey.
const IssueCardReplaced = "card_replaced"

// Replacement is one published lost-card reissue: OldCard was retired and
// NewCard inherited its continuity from At.
type Replacement struct {
	OldCard string    `json:"old_card"`
	NewCard string    `json:"new_card"`
	At      time.Time `json:"at"`
}

// Validate checks a replacement record.
func (r Replacement) Validate() error {
	if strings.TrimSpace(r.OldCard) == "" || strings.TrimSpace(r.NewCard) == "" {
		return errors.New("old_card and new_card are required")
	}
	if r.OldCard == r.NewCard {
		return errors.New("old_card and new_card must differ")
	}
	if r.At.IsZero() {
		return errors.New("replacement time is required")
	}
	return nil
}

// Registry is the durable published set of replacement links.
type Registry struct {
	Replacements []Replacement `json:"replacements"`
}

// New returns an empty registry with a non-nil link slice.
func New() Registry {
	return Registry{Replacements: []Replacement{}}
}

// Put publishes a link, normalizing its time to UTC. A link with the same old
// card and effective instant replaces the previous one (a correction); an
// identical link is stored once. Links stay ordered by effective time.
func (r *Registry) Put(rep Replacement) error {
	if err := rep.Validate(); err != nil {
		return err
	}
	rep.OldCard = strings.TrimSpace(rep.OldCard)
	rep.NewCard = strings.TrimSpace(rep.NewCard)
	rep.At = rep.At.UTC()
	for i := range r.Replacements {
		existing := r.Replacements[i]
		if existing.OldCard == rep.OldCard && existing.At.Equal(rep.At) {
			r.Replacements[i] = rep
			r.sort()
			return nil
		}
	}
	r.Replacements = append(r.Replacements, rep)
	r.sort()
	return nil
}

// Find returns the link keyed by old card and effective instant.
func (r Registry) Find(oldCard string, at time.Time) (Replacement, bool) {
	at = at.UTC()
	for _, rep := range r.Replacements {
		if rep.OldCard == oldCard && rep.At.Equal(at) {
			return rep, true
		}
	}
	return Replacement{}, false
}

// EdgesTouching returns every replacement link involving card, in stored
// order.
func (r Registry) EdgesTouching(card string) []Replacement {
	edges := make([]Replacement, 0)
	for _, rep := range r.Replacements {
		if rep.OldCard == card || rep.NewCard == card {
			edges = append(edges, rep)
		}
	}
	return edges
}

func (r *Registry) sort() {
	sort.SliceStable(r.Replacements, func(i, j int) bool {
		a, b := r.Replacements[i], r.Replacements[j]
		if !a.At.Equal(b.At) {
			return a.At.Before(b.At)
		}
		if a.OldCard != b.OldCard {
			return a.OldCard < b.OldCard
		}
		return a.NewCard < b.NewCard
	})
}

// Resolution says which journey stream a tap belongs to and whether the
// card gate blocks it as pending verification.
type Resolution struct {
	// Stream is the canonical card key used by the journey state machine.
	Stream string
	// Blocked is true when the tap is on a retired old card after its
	// replacement instant.
	Blocked bool
	// Issue is the unresolved-evidence code when Blocked is true.
	Issue string
}

// Resolve maps a tap on card at time at onto its continuity stream.
//
// Boundary convention follows the operating rule: the new card is eligible
// "from the reissue moment" (tap time >= At joins), while the replaced old
// card is only blocked for swipes strictly "after that moment" (tap time >
// At).
func Resolve(links []Replacement, card string, at time.Time) Resolution {
	at = at.UTC()

	// A card that is the old side of a link whose instant has passed is
	// retired: any later swipe is held for verification.
	for _, rep := range links {
		if rep.OldCard == card && at.After(rep.At) {
			return Resolution{Stream: card, Blocked: true, Issue: IssueCardReplaced}
		}
	}

	return Resolution{Stream: Root(links, card, at)}
}

// Root walks applicable successor links backwards to the original card that
// owns the inherited journey. Each hop is only crossed when the tap instant
// is not before that link's reissue moment, so a card cannot inherit before
// it has been issued.
func Root(links []Replacement, card string, at time.Time) string {
	root := card
	seen := make(map[string]bool)
	for {
		if seen[root] {
			return card // defensive: malformed cycle; fall back to the tap card
		}
		seen[root] = true
		var parent *Replacement
		for i := range links {
			rep := links[i]
			if rep.NewCard == root && !at.Before(rep.At) {
				if parent == nil || rep.At.After(parent.At) {
					parent = &links[i]
				}
			}
		}
		if parent == nil {
			return root
		}
		root = parent.OldCard
	}
}

// Group returns the undirected connected component of cards linked to card
// by replacement records, so a desk view of either card in a reissue chain
// can reconstruct the same inherited journey.
func Group(links []Replacement, card string) map[string]bool {
	group := map[string]bool{card: true}
	for changed := true; changed; {
		changed = false
		for _, rep := range links {
			if group[rep.OldCard] && !group[rep.NewCard] {
				group[rep.NewCard] = true
				changed = true
			}
			if group[rep.NewCard] && !group[rep.OldCard] {
				group[rep.OldCard] = true
				changed = true
			}
		}
	}
	return group
}
