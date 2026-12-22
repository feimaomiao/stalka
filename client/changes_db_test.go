//go:build dbtest

package client

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/feimaomiao/stalka/pandatypes"
	"github.com/h2non/gock"
)

func changedMatchJSON(id, tournament int, modified time.Time) string {
	return fmt.Sprintf(`{"id": %d, "name": "Changed %d", "number_of_games": 3, "status": "not_started",
		"scheduled_at": "2026-12-25T12:00:00Z", "modified_at": %q, "tournament": {"id": %d},
		"videogame": {"id": 1}, "league": {"id": 10}, "serie": {"id": 100}}`,
		id, id, modified.Format(time.RFC3339), tournament)
}

// replyChanged mocks one read of the change feed and records its query.
func replyChanged(query *url.Values, status int, matches ...string) {
	gock.New(dbTestBaseURL).Get("/matches/$").
		AddMatcher(func(req *http.Request, _ *gock.Request) (bool, error) {
			*query = req.URL.Query()
			return true, nil
		}).
		Reply(status).
		BodyString("[" + strings.Join(matches, ",") + "]")
}

func askedSince(t *testing.T, query url.Values) time.Time {
	t.Helper()
	from, _, _ := strings.Cut(query.Get("range[modified_at]"), ",")
	since, err := time.Parse(time.RFC3339, from)
	if err != nil {
		t.Fatalf("range[modified_at] = %q: %v", query.Get("range[modified_at]"), err)
	}
	return since
}

func setNewestStored(t *testing.T, modified time.Time) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `UPDATE matches SET modified_at = $1 WHERE id = 1`, modified); err != nil {
		t.Fatalf("seed modified_at: %v", err)
	}
}

func TestNeedsSetup(t *testing.T) {
	now := time.Now().UTC()
	cases := []struct {
		name   string
		newest time.Time
		want   bool
	}{
		{name: "no change stored yet", want: true},
		{name: "stored too long ago", newest: now.Add(-maxCatchUp - time.Hour), want: true},
		{name: "recent", newest: now.Add(-time.Hour)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			seedMatches(t)
			client := newDBClient(t)
			if !tc.newest.IsZero() {
				setNewestStored(t, tc.newest)
			}
			if got := client.NeedsSetup(); got != tc.want {
				t.Fatalf("NeedsSetup = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestGetChangedMatchesMovesForward(t *testing.T) {
	seedMatches(t)
	client := newDBClient(t)
	now := time.Now().UTC().Truncate(time.Second)
	stored, modified := now.Add(-3*time.Hour), now.Add(-time.Minute)
	setNewestStored(t, stored)

	var first, second url.Values
	replyChanged(&first, http.StatusOK, changedMatchJSON(9001, 1000, now.Add(-time.Hour)), changedMatchJSON(9002, 1000, modified))
	if err := client.GetChangedMatches(); err != nil {
		t.Fatalf("first poll: %v", err)
	}
	if got, want := askedSince(t, first), stored.Add(-catchUpOverlap); !got.Equal(want) {
		t.Errorf("first poll asked since %s, want %s", got, want)
	}
	if first.Get("sort") != "modified_at" {
		t.Errorf("sort = %q, want oldest first", first.Get("sort"))
	}
	if got := countRows(t, "matches", 9001, 9002); got != 2 {
		t.Errorf("%d changed matches stored, want 2", got)
	}

	replyChanged(&second, http.StatusOK)
	if err := client.GetChangedMatches(); err != nil {
		t.Fatalf("second poll: %v", err)
	}
	if got, want := askedSince(t, second), modified.Add(-changeOverlap); !got.Equal(want) {
		t.Errorf("second poll asked since %s, want %s", got, want)
	}
}

// The lives poll writes matches too. If its writes moved the change poll along,
// everything modified between the two would never be read.
func TestGetChangedMatchesIgnoresOtherWriters(t *testing.T) {
	seedMatches(t)
	client := newDBClient(t)
	now := time.Now().UTC().Truncate(time.Second)
	modified := now.Add(-time.Hour)
	setNewestStored(t, modified)

	var query url.Values
	replyChanged(&query, http.StatusOK, changedMatchJSON(9001, 1000, modified))
	if err := client.GetChangedMatches(); err != nil {
		t.Fatalf("first poll: %v", err)
	}
	setNewestStored(t, now)
	replyChanged(&query, http.StatusOK)
	if err := client.GetChangedMatches(); err != nil {
		t.Fatalf("second poll: %v", err)
	}
	if got, want := askedSince(t, query), modified.Add(-changeOverlap); !got.Equal(want) {
		t.Errorf("asked since %s, want %s", got, want)
	}
}

func TestGetChangedMatchesFailedPollAsksAgain(t *testing.T) {
	seedMatches(t)
	client := newDBClient(t)
	client.changedSince = time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	want := client.changedSince

	var query url.Values
	replyChanged(&query, http.StatusForbidden)
	if err := client.GetChangedMatches(); err == nil {
		t.Fatal("a failed page wasn't reported")
	}
	if !client.changedSince.Equal(want) {
		t.Fatalf("a failed poll moved changedSince to %s", client.changedSince)
	}
}

// A match whose tournament couldn't be loaded once must not wait for the daily run.
func TestGetChangedMatchesRetriesMissedMatch(t *testing.T) {
	seedMatches(t)
	client := newDBClient(t)
	now := time.Now().UTC().Truncate(time.Second)
	missed := changedMatchJSON(9001, 1001, now.Add(-20*time.Minute))
	later := changedMatchJSON(9002, 1000, now.Add(-time.Minute))

	var query url.Values
	replyChanged(&query, http.StatusOK, missed, later)
	gock.New(dbTestBaseURL).Get("/tournaments/1001/").Reply(http.StatusForbidden)
	if err := client.GetChangedMatches(); err != nil {
		t.Fatalf("first poll: %v", err)
	}
	if got := countRows(t, "matches", 9001, 9002); got != 1 {
		t.Fatalf("%d matches stored after the failure, want only 9002", got)
	}

	replyChanged(&query, http.StatusOK, missed, later)
	gock.New(dbTestBaseURL).Get("/tournaments/1001/").Reply(http.StatusOK).
		BodyString(`{"id": 1001, "name": "Late", "serie_id": 100, "serie": {"id": 100}, "league": {"id": 10}, "videogame": {"id": 1}}`)
	if err := client.GetChangedMatches(); err != nil {
		t.Fatalf("second poll: %v", err)
	}
	if since := askedSince(t, query); since.After(now.Add(-20 * time.Minute)) {
		t.Errorf("second poll asked since %s, which leaves the missed match out", since)
	}
	if got := countRows(t, "matches", 9001); got != 1 {
		t.Errorf("missed match still isn't stored")
	}
}

func TestWriteMatchesCountsRealChanges(t *testing.T) {
	seedMatches(t)
	client := newDBClient(t)
	first, second := newMatch(9001), newMatch(9002)
	if got := client.WriteMatches(pandatypes.MatchLikes{first, second}).changed; got != 2 {
		t.Errorf("new matches: changed = %d, want 2", got)
	}
	second.Name = "Renamed"
	if got := client.WriteMatches(pandatypes.MatchLikes{first, second}).changed; got != 1 {
		t.Errorf("one rename: changed = %d, want 1", got)
	}
}
