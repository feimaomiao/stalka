//go:build dbtest

package client

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/feimaomiao/stalka/dbtypes"
	"github.com/feimaomiao/stalka/pandatypes"
	"github.com/jackc/pgx/v5/pgxpool"
)

type feedMatch struct {
	id         int
	tournament int
	modified   time.Time
	live       bool
}

// fakeFeed answers like Pandascore: /matches filtered by range[modified_at],
// oldest first, in pages of 100, plus the running list and single tournaments.
type fakeFeed struct {
	matches     map[int]feedMatch
	tournaments map[int]bool
	// beforeReply can edit the feed, or fail the request with a status.
	beforeReply func(path string, query url.Values) int
	changeReads []url.Values
	requests    []string
}

func newFakeFeed(matches ...feedMatch) *fakeFeed {
	feed := &fakeFeed{matches: map[int]feedMatch{}, tournaments: map[int]bool{}}
	for _, match := range matches {
		feed.matches[match.id] = match
	}
	return feed
}

func (f *fakeFeed) RoundTrip(req *http.Request) (*http.Response, error) {
	path, query := strings.Trim(req.URL.Path, "/"), req.URL.Query()
	f.requests = append(f.requests, path)
	reply := func(status int, body string) (*http.Response, error) {
		return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
	}
	if f.beforeReply != nil {
		if status := f.beforeReply(path, query); status != 0 {
			return reply(status, "")
		}
	}
	if id, ok := strings.CutPrefix(path, "tournaments/"); ok {
		number, _ := strconv.Atoi(id)
		if !f.tournaments[number] {
			return reply(http.StatusNotFound, "")
		}
		return reply(http.StatusOK, fmt.Sprintf(`{"id": %s, "name": "Late", "serie_id": 100, "serie": {"id": 100},
			"league": {"id": 10}, "videogame": {"id": 1}}`, id))
	}
	var from, to time.Time
	if path == "matches" {
		f.changeReads = append(f.changeReads, query)
		first, last, _ := strings.Cut(query.Get("range[modified_at]"), ",")
		from, _ = time.Parse(time.RFC3339, first)
		to, _ = time.Parse(time.RFC3339, last)
	}
	var found []feedMatch
	for _, match := range f.matches {
		if path == "matches/running" && match.live ||
			path == "matches" && !match.modified.Before(from) && !match.modified.After(to) {
			found = append(found, match)
		}
	}
	slices.SortFunc(found, func(a, b feedMatch) int {
		return cmp.Or(a.modified.Compare(b.modified), cmp.Compare(a.id, b.id))
	})
	page, _ := strconv.Atoi(query.Get("page"))
	start := min((page-1)*perPage, len(found))
	items := make([]string, 0, perPage)
	for _, match := range found[start:min(start+perPage, len(found))] {
		items = append(items, changedMatchJSON(match))
	}
	return reply(http.StatusOK, "["+strings.Join(items, ",")+"]")
}

func changedMatchJSON(match feedMatch) string {
	return fmt.Sprintf(`{"id": %d, "name": "Changed", "number_of_games": 3, "status": "not_started",
		"scheduled_at": "2026-12-25T12:00:00Z", "modified_at": %q, "tournament": {"id": %d},
		"videogame": {"id": 1}, "league": {"id": 10}, "serie": {"id": 100}}`,
		match.id, match.modified.Format(time.RFC3339), match.tournament)
}

// newFeedClient returns a client that reads from feed, as if stalka restarted
// after last writing to the database at lastStored.
func newFeedClient(t *testing.T, feed *fakeFeed, lastStored time.Time) *PandaClient {
	t.Helper()
	seedMatches(t)
	setNewestStored(t, lastStored)
	client := newDBClient(t)
	client.HTTPClient = &http.Client{Transport: feed}
	if !client.ResumeChanges() {
		t.Fatal("ResumeChanges = false, want it to catch up")
	}
	return client
}

func poll(t *testing.T, client *PandaClient) {
	t.Helper()
	if err := client.GetChangedMatches(); err != nil {
		t.Fatalf("GetChangedMatches: %v", err)
	}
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

func (f *fakeFeed) missing(t *testing.T) []int {
	t.Helper()
	var ids []int
	for id := range f.matches {
		if countRows(t, "matches", id) == 0 {
			ids = append(ids, id)
		}
	}
	return ids
}

func setNewestStored(t *testing.T, modified time.Time) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `UPDATE matches SET modified_at = $1 WHERE id = 1`, modified); err != nil {
		t.Fatalf("seed modified_at: %v", err)
	}
}

func TestResumeChanges(t *testing.T) {
	now := time.Now().UTC()
	cases := []struct {
		name   string
		newest time.Time
		want   bool
	}{
		{name: "no change stored yet"},
		{name: "stored too long ago", newest: now.Add(-maxCatchUp - time.Hour)},
		{name: "recent", newest: now.Add(-time.Hour), want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			seedMatches(t)
			client := newDBClient(t)
			if !tc.newest.IsZero() {
				setNewestStored(t, tc.newest)
			}
			if got := client.ResumeChanges(); got != tc.want {
				t.Fatalf("ResumeChanges = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestGetChangedMatchesMovesForward(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	stored, modified := now.Add(-3*time.Hour), now.Add(-time.Minute)
	feed := newFakeFeed(
		feedMatch{id: 9001, tournament: 1000, modified: now.Add(-time.Hour)},
		feedMatch{id: 9002, tournament: 1000, modified: modified},
	)
	client := newFeedClient(t, feed, stored)

	poll(t, client)
	poll(t, client)

	if missing := feed.missing(t); len(missing) > 0 {
		t.Errorf("matches %v weren't stored", missing)
	}
	if got := len(feed.changeReads); got != 2 {
		t.Fatalf("two polls made %d reads, want 2", got)
	}
	if got, want := askedSince(t, feed.changeReads[0]), stored.Add(-catchUpOverlap); !got.Equal(want) {
		t.Errorf("first poll asked since %s, want %s", got, want)
	}
	if got, want := askedSince(t, feed.changeReads[1]), modified.Add(-changeOverlap); !got.Equal(want) {
		t.Errorf("second poll asked since %s, want %s", got, want)
	}
	if got := feed.changeReads[0].Get("sort"); got != "modified_at" {
		t.Errorf("sort = %q, want oldest first", got)
	}
}

// The live poll runs first after a restart. A match it writes looks like the
// last thing stored before the outage, which hid everything older than a day.
func TestCatchUpIgnoresLivePollWrites(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	feed := newFakeFeed(
		feedMatch{id: 9001, tournament: 1000, modified: now.Add(-48 * time.Hour)},
		feedMatch{id: 9002, tournament: 1000, modified: now.Add(-time.Minute), live: true},
	)
	client := newFeedClient(t, feed, now.Add(-4*day))

	if err := client.GetLives(); err != nil {
		t.Fatalf("GetLives: %v", err)
	}
	poll(t, client)

	if missing := feed.missing(t); len(missing) > 0 {
		t.Errorf("matches %v, changed during the outage, weren't stored", missing)
	}
}

// Editing a match moves it to the end of the feed and every later one up a
// place, so the first match of the next page lands on the page already read.
func TestGetChangedMatchesSurvivesEditBetweenPages(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	feed := newFakeFeed()
	for i := range 150 {
		feed.matches[9000+i] = feedMatch{
			id: 9000 + i, tournament: 1000, modified: now.Add(-20*time.Hour + time.Duration(i)*time.Minute),
		}
	}
	feed.beforeReply = func(path string, _ url.Values) int {
		if path == "matches" && len(feed.changeReads) == 1 {
			feed.matches[9050] = feedMatch{id: 9050, tournament: 1000, modified: now}
		}
		return 0
	}
	client := newFeedClient(t, feed, now.Add(-time.Hour))

	poll(t, client)

	if missing := feed.missing(t); len(missing) > 0 {
		t.Errorf("matches %v were skipped", missing)
	}
}

func TestGetChangedMatchesGetsThroughABulkEdit(t *testing.T) {
	const edited = maxChangePages*perPage + 200
	now := time.Now().UTC().Truncate(time.Second)
	for name, spread := range map[string]time.Duration{
		"within the overlap": 100 * time.Millisecond,
		"in one second":      0,
	} {
		t.Run(name, func(t *testing.T) {
			feed := newFakeFeed()
			for i := range edited {
				modified := now.Add(-10*time.Minute + time.Duration(i)*spread).Truncate(time.Second)
				feed.matches[9000+i] = feedMatch{id: 9000 + i, tournament: 1000, modified: modified}
			}
			client := newFeedClient(t, feed, now.Add(-time.Hour))

			poll(t, client)
			if got := len(feed.changeReads); got != maxChangePages {
				t.Errorf("one poll read %d pages, want it capped at %d", got, maxChangePages)
			}
			feed.matches[8000] = feedMatch{id: 8000, tournament: 1000, modified: now}
			poll(t, client)

			if missing := feed.missing(t); len(missing) > 0 {
				t.Errorf("%d of %d matches weren't stored", len(missing), len(feed.matches))
			}
		})
	}
}

func TestGetChangedMatchesCarriesOnAfterAFailedPage(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	feed := newFakeFeed()
	for i := range 150 {
		feed.matches[9000+i] = feedMatch{
			id: 9000 + i, tournament: 1000, modified: now.Add(-20*time.Hour + time.Duration(i)*time.Minute),
		}
	}
	failed := false
	feed.beforeReply = func(string, url.Values) int {
		if len(feed.changeReads) == 1 && !failed {
			failed = true
			return http.StatusForbidden
		}
		return 0
	}
	client := newFeedClient(t, feed, now.Add(-time.Hour))

	var statusErr *StatusError
	if err := client.GetChangedMatches(); !errors.As(err, &statusErr) {
		t.Fatalf("a failed page gave %v, want a StatusError", err)
	}
	if got := len(feed.missing(t)); got != 50 {
		t.Errorf("%d matches missing after the second page failed, want 50", got)
	}
	poll(t, client)
	if missing := feed.missing(t); len(missing) > 0 {
		t.Errorf("matches %v were never read again", missing)
	}
}

func TestGetChangedMatchesWaitsForTheDatabase(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	feed := newFakeFeed(
		feedMatch{id: 9001, tournament: 1000, modified: now.Add(-3 * time.Hour)},
		feedMatch{id: 9002, tournament: 1000, modified: now.Add(-time.Minute)},
	)
	client := newFeedClient(t, feed, now.Add(-4*time.Hour))
	down, err := pgxpool.New(context.Background(), "postgres://nobody@127.0.0.1:1/none?connect_timeout=1")
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	defer down.Close()

	client.DB, client.DBConnector = down, dbtypes.New(down)
	if err = client.GetChangedMatches(); err == nil {
		t.Error("a poll without a database reported no error")
	}
	client.DB, client.DBConnector = pool, dbtypes.New(pool)
	poll(t, client)

	if missing := feed.missing(t); len(missing) > 0 {
		t.Errorf("matches %v, read while the database was down, weren't stored", missing)
	}
}

// Catching up reads matches modified long ago. They get the same retries as any
// other when their tournament can't be loaded.
func TestGetChangedMatchesRetriesMissedMatch(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	feed := newFakeFeed(
		feedMatch{id: 9001, tournament: 1001, modified: now.Add(-3 * time.Hour)},
		feedMatch{id: 9002, tournament: 1000, modified: now.Add(-time.Minute)},
	)
	client := newFeedClient(t, feed, now.Add(-4*time.Hour))

	poll(t, client)
	if got := feed.missing(t); !slices.Equal(got, []int{9001}) {
		t.Fatalf("missing = %v, want only 9001 without its tournament", got)
	}
	feed.tournaments[1001] = true
	poll(t, client)

	if missing := feed.missing(t); len(missing) > 0 {
		t.Errorf("match 9001 wasn't tried again")
	}
}

func TestGetChangedMatchesGivesUpOnAMissedMatch(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	feed := newFakeFeed(
		feedMatch{id: 9001, tournament: 1001, modified: now.Add(-3 * time.Hour)},
		feedMatch{id: 9002, tournament: 1000, modified: now.Add(-time.Minute)},
	)
	client := newFeedClient(t, feed, now.Add(-4*time.Hour))
	tries := func() int {
		return len(slices.DeleteFunc(slices.Clone(feed.requests), func(path string) bool { return path != "tournaments/1001" }))
	}

	poll(t, client)
	poll(t, client)
	if got := tries(); got != 2 {
		t.Fatalf("tournament asked for %d times in two polls, want 2", got)
	}
	missed := client.missed[9001]
	missed.since = missed.since.Add(-missedRetryWindow)
	client.missed[9001] = missed
	poll(t, client)
	poll(t, client)
	if got := tries(); got != 3 {
		t.Errorf("tournament asked for %d times, want one last try after the window", got)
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
