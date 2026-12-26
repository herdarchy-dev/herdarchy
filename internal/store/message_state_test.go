package store

import (
	"database/sql"
	"testing"
)

func TestMessageStatePredicateBoundaries(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	query := `SELECT CASE WHEN ` + unsettledMessageStatePredicate("state") + ` THEN 1 ELSE 0 END,
		CASE WHEN ` + deliverableMessageStatePredicate("state") + ` THEN 1 ELSE 0 END
		FROM (SELECT ? AS state)`
	for _, tc := range []struct {
		state           string
		wantUnsettled   int
		wantDeliverable int
	}{
		{state: "sent", wantUnsettled: 1, wantDeliverable: 1},
		{state: "delivered", wantUnsettled: 1, wantDeliverable: 1},
		{state: "waiting", wantUnsettled: 1},
		{state: "answered"},
		{state: "closed"},
	} {
		t.Run(tc.state, func(t *testing.T) {
			var gotUnsettled, gotDeliverable int
			if err := db.QueryRow(query, tc.state).Scan(&gotUnsettled, &gotDeliverable); err != nil {
				t.Fatal(err)
			}
			if gotUnsettled != tc.wantUnsettled || gotDeliverable != tc.wantDeliverable {
				t.Fatalf("state %q: unsettled=%d, deliverable=%d; want %d, %d",
					tc.state, gotUnsettled, gotDeliverable, tc.wantUnsettled, tc.wantDeliverable)
			}
		})
	}
}
