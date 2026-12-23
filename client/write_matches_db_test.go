//go:build dbtest

package client

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/feimaomiao/stalka/pandatypes"
	"github.com/h2non/gock"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

func newMatch(id int) pandatypes.MatchLike {
	var match pandatypes.MatchLike
	match.ID = id
	match.Name = fmt.Sprintf("Match %d", id)
	match.NumberOfGames = 3
	match.Videogame.ID = 1
	match.League.ID = 10
	match.Serie.ID = 100
	match.Tournament.ID = 1000
	return match
}

func countRows(t *testing.T, table string, ids ...int) int {
	t.Helper()
	var n int
	err := pool.QueryRow(context.Background(), `SELECT count(*) FROM `+table+` WHERE id = ANY($1::int[])`, ids).Scan(&n)
	if err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

// The whole page has to commit once: a transaction per statement is what the
// batch is there to avoid. Rows written by one transaction share an xmin.
func TestWriteMatchesIsOneTransaction(t *testing.T) {
	seedMatches(t)
	client := newDBClient(t)
	var matches pandatypes.MatchLikes
	for id := 9001; id <= 9200; id++ {
		matches = append(matches, newMatch(id))
	}

	client.WriteMatches(matches)

	versions := rowVersions(t, "matches")
	writers := make(map[string]bool)
	for id := int32(9001); id <= 9200; id++ {
		writers[versions[id]] = true
	}
	if len(writers) != 1 || writers[""] {
		t.Fatalf("matches written by transactions %v, want all in one", writers)
	}
}

func TestWriteMatchesRepeatedWritesNothing(t *testing.T) {
	seedMatches(t)
	client := newDBClient(t)
	matches := pandatypes.MatchLikes{newMatch(9001), newMatch(9002)}
	client.WriteMatches(matches)

	before := rowVersions(t, "matches")
	client.WriteMatches(matches)
	assertRowsChanged(t, before, rowVersions(t, "matches"))
}

// One row Postgres rejects rolls the batch back, and must not take the others
// with it. League 99 doesn't exist, which nothing checks before writing.
func TestWriteMatchesBadRowKeepsTheRest(t *testing.T) {
	seedMatches(t)
	client := newDBClient(t)
	bad := newMatch(9002)
	bad.League.ID = 99

	client.WriteMatches(pandatypes.MatchLikes{newMatch(9001), bad, newMatch(9003)})

	if got := countRows(t, "matches", 9001, 9003); got != 2 {
		t.Errorf("%d good matches stored, want 2", got)
	}
	if got := countRows(t, "matches", 9002); got != 0 {
		t.Errorf("bad match was stored")
	}
}

// PandaScore can move a match to a new series before we refresh its tournament.
// Those matches used to fail every hourly run until the series turned up.
func TestWriteMatchesFetchesMissingSeries(t *testing.T) {
	seedMatches(t)
	client := newDBClient(t)
	gock.New(dbTestBaseURL).Get("/series/101/").Reply(http.StatusOK).
		BodyString(`{"id": 101, "name": "New", "slug": "new", "league_id": 10, "league": {"id": 10}, "videogame": {"id": 1}}`)
	first, second := newMatch(9001), newMatch(9002)
	first.Serie.ID, second.Serie.ID = 101, 101

	client.WriteMatches(pandatypes.MatchLikes{first, second})

	if got := countRows(t, "matches", 9001, 9002); got != 2 {
		t.Errorf("%d matches stored, want 2", got)
	}
	if got := client.Run.Load(); got != 1 {
		t.Errorf("%d requests for one missing series, want 1", got)
	}
}

func TestRefreshMatchFetchesMissingSeries(t *testing.T) {
	seedMatches(t)
	client := newDBClient(t)
	body := strings.Replace(runningMatchJSON(9001), `"serie": {"id": 100}`, `"serie": {"id": 101}`, 1)
	gock.New(dbTestBaseURL).Get("/matches/9001/").Reply(http.StatusOK).BodyString(body)
	gock.New(dbTestBaseURL).Get("/series/101/").Reply(http.StatusOK).
		BodyString(`{"id": 101, "name": "New", "slug": "new", "league_id": 10, "league": {"id": 10}, "videogame": {"id": 1}}`)

	if err := client.refreshMatch(9001); err != nil {
		t.Fatalf("refreshMatch: %v", err)
	}
	if got := countRows(t, "matches", 9001); got != 1 {
		t.Errorf("match wasn't stored")
	}
}

func TestWriteMatchesSkipsMissingParent(t *testing.T) {
	seedMatches(t)
	client := newDBClient(t)
	gock.New(dbTestBaseURL).Get("/tournaments/1001/").Reply(http.StatusNotFound)
	orphan := newMatch(9001)
	orphan.Tournament.ID = 1001

	client.WriteMatches(pandatypes.MatchLikes{orphan, newMatch(9002)})

	if got := countRows(t, "matches", 9001); got != 0 {
		t.Errorf("match without a tournament was stored")
	}
	if got := countRows(t, "matches", 9002); got != 1 {
		t.Errorf("the other match wasn't stored")
	}
}

func newTeamMatch(id int, winnerType string, teams ...int) pandatypes.MatchLike {
	match := newMatch(id)
	match.WinnerType = winnerType
	for _, team := range teams {
		match.Opponents = appendZero(match.Opponents)
		opponent := &match.Opponents[len(match.Opponents)-1].Opponent
		opponent.ID, opponent.Name = team, "From match"
	}
	return match
}

func TestWriteMatchesStoresMissingTeams(t *testing.T) {
	seedMatches(t)
	client := newDBClient(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `INSERT INTO teams (id, name, game_id) VALUES (1, 'Stored', 1)`); err != nil {
		t.Fatalf("seed team: %v", err)
	}
	client.WriteMatches(pandatypes.MatchLikes{
		newTeamMatch(9001, "Team", 1, 2), newTeamMatch(9002, "Team", 2, 3), newTeamMatch(9003, "Player", 4),
	})

	if got := countRows(t, "teams", 2, 3); got != 2 {
		t.Errorf("%d new teams stored, want 2", got)
	}
	if got := countRows(t, "teams", 4); got != 0 {
		t.Errorf("a player was stored as a team")
	}
	var name string
	if err := pool.QueryRow(ctx, `SELECT name FROM teams WHERE id = 1`).Scan(&name); err != nil {
		t.Fatalf("read team: %v", err)
	}
	if name != "Stored" {
		t.Errorf("stored team was overwritten with %q", name)
	}
}

// Two batches that store the same new teams must lock them in one order, or
// Postgres kills one of them.
func TestWriteMatchesDoesNotDeadlockOnTeams(t *testing.T) {
	const teams = 200
	seedMatches(t)
	client := newDBClient(t)
	core, logs := observer.New(zap.WarnLevel)
	client.Logger = zap.New(core).Sugar()
	for round := range 5 {
		base := 10000 * (round + 1)
		var rising, falling pandatypes.MatchLikes
		for i := range teams {
			rising = append(rising, newTeamMatch(base+2*i, "Team", base+i))
			falling = append(falling, newTeamMatch(base+2*i+1, "Team", base+teams-1-i))
		}
		var wg sync.WaitGroup
		wg.Go(func() { client.WriteMatches(rising) })
		wg.Go(func() { client.WriteMatches(falling) })
		wg.Wait()
	}
	for _, entry := range logs.All() {
		t.Error(entry.Message)
	}
}

// appendZero appends one zero element. MatchLike's opponent type has no name to
// build a literal with.
func appendZero[T any](s []T) []T {
	var zero T
	return append(s, zero)
}
