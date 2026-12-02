# FareWeave

FareWeave is a small HTTP service for a synthetic bus network. It keeps raw vehicle taps, assigns them to scheduled runs, reconstructs paid and free-transfer legs, and posts cents owed to carriers. The checked-in service and its tests use synthetic data.

## Run

Go 1.23 or later is required. No third-party Go modules or external services are needed.

```sh
go build ./...
go test -count=1 ./...
go run ./cmd/fareweave -ledger var/demo.json -first-cycle 2026-01
```

With a fresh ledger, replay the example from another terminal using Python 3.

```sh
python3 samples/replay.py http://127.0.0.1:8080
```

The replay client takes an optional second argument with another step file:

```sh
python3 samples/replay.py http://127.0.0.1:8080 samples/card-replacement.json
```

The card-replacement replay needs its own fresh ledger (it closes the same
January/February cycles as the month-end example).

The replay modifies and closes cycles in that ledger. Use a new path for each repetition. Restarting the server with the same path and first cycle restores its records.

## Operating desk

| Request | Effect |
| --- | --- |
| `GET /health` | Check service readiness. |
| `GET /catalog` | Read the alias history and current runs. |
| `PUT /catalog/aliases` | Publish a reader code → station mapping effective from a timestamp. Equal code and start replace that mapping. |
| `PUT /catalog/runs` | Publish or correct a run by ID. Run records carry a vehicle, route, carrier, inclusive time range and ordered unique stops. |
| `GET /cards/replacements` | Read the published lost-card reissue links as a JSON array. |
| `PUT /cards/replacements` | Publish a card replacement `{old_card, new_card, at}` effective at the reissue instant. Equal old card and instant replace that link; returns 204. |
| `POST /cards/replacements` | Record a replacement fact: 201 with the link, 200 for an identical replay, 409 for a competing link at the same old card and instant. |
| `GET /cards/{card}` | Read a card's replacement edges and the continuity stream (original card) it resolves to at the current time. |
| `POST /taps` | Record one raw tap. New evidence returns 201, identical replay 200, and a competing payload with the same ID 409. |
| `GET /taps/{id}` | Read a raw tap together with current assignment or its issue. |
| `GET /journeys/{card}` | Reconstruct the card's journeys and list unresolved evidence. |
| `GET /cycles` | Read the next monthly cycle, closed months and ledger revision. |
| `GET /cycles/{cycle}/preview` | Calculate the next open month's changes without saving them. |
| `POST /cycles/{cycle}/close` | Post that month and store its receipt. Repeating a completed close returns its original receipt. |
| `GET /cycles/{cycle}` | Retrieve the immutable closed receipt. |
| `GET /cycles/{cycle}/reconciliation` | Compare frozen line items with cycle totals and read opening and closing balances. |

Requests use JSON. `samples/month-end.json` contains the exact method, path and payload for each step. Timestamps use RFC 3339. Money uses integer cents. Resolution follows the reader alias effective at the tap instant. Run start determines the operating date, using UTC+08:00 and a 04:00 cutoff. Unknown runs and bad assignments remain visible for future correction. Run corrections replace the current published version and replay raw taps while closed receipts stay fixed.

A positive boarding opens a new journey. A zero-paid boarding joins the current journey within 90 minutes of its first boarding when the previous leg has ended at the same station. Alights must be later than the corresponding boarding and farther along its run. For simultaneous records, alights sort before boards, then IDs sort lexically within each kind. A missing alight gives the leg one provisional station interval of weight. Aggregated carrier weights divide the first payment, with remaining cents going to the largest fractional remainders and carrier ID breaking ties.

During a month preview, eligible events come from that or an earlier operating month. The service subtracts cumulative frozen postings from the current target for each journey and carrier. A later month can carry positive and negative changes for an old journey, including a reversal when corrected evidence invalidates the original posting. The sample initially posts January's 500 cents entirely to Alder. The late alight lets Birch's February leg join that journey. February posts Alder −167 and Birch +167, producing cumulative balances of Alder 333 and Birch 167. March has no repeated adjustment.

A lost card is reissued by publishing a replacement with `PUT /cards/replacements` and `{"old_card", "new_card", "at"}`; repeated reissues form a chain. The link is time-gated exactly like the reader alias history: from the reissue instant inclusive, taps on the new card join the original card's stream and inherit the paid journey already opened on the old card. The merged journey keeps the original first tap's ID, card and time, so the 90-minute transfer deadline is measured from the original first boarding, and every leg still obeys the same later-time and farther-along-run checks (including an alight presented on the new card closing an old-card board leg). All legs on both cards divide the single original payment once — clearing never opens a second journey for the replacement. Taps on the retired old card strictly after the reissue instant are still accepted as raw evidence but are held as `card_replaced` unresolved issues (pending verification) instead of being reconstructed; taps at or before the instant keep their ordinary treatment, and a new-card tap before its reissue instant cannot inherit. Raw taps are never rewritten, so the old card's operating evidence stays queryable via `GET /taps/{id}` and `GET /journeys/{old_card}`; `GET /journeys/{new_card}` returns the same unified journey and issues for the reissue chain. `samples/card-replacement.json` replays a reissue whose new card completes the January Alder leg and joins the February Birch transfer, ending with the same Alder −167 / Birch +167 adjustment and a `card_replaced` hold for an old-card swipe after the reissue.

The on-disk file is owned by one server process. In that process requests read consistent snapshots and writes are serialized, then replace the ledger with a complete file. Keep the local files on the same filesystem and use the default loopback bind for the example. The built-in health endpoint and HTTP tests need no network beyond the optional replay against localhost.
