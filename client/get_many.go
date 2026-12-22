package client

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"

	"encoding/json"

	"github.com/feimaomiao/stalka/pandatypes"

	// loads .env file automatically.
	_ "github.com/joho/godotenv/autoload"
)

const (
	sortedBy = "-modified_at"
	Pages    = 20
	// MatchPages and SetupMatchPages cap the pages read from each match list, in
	// the daily run and in the first setup.
	MatchPages      = 10
	SetupMatchPages = 25
	// firstPage is where Pandascore pagination starts; page=0 is an empty list.
	firstPage = 1
	// ReconcileBatch caps the matches ReconcileMatches refetches per run. Each
	// costs one request, and the polls need room in the same 60 a minute.
	ReconcileBatch = 40
	// maxFailuresInRow stops a run of requests once Pandascore looks down, since
	// each one can take the full request timeout to fail.
	maxFailuresInRow = 3
)

// UpdateGames updates all games in the database.
// @returns an error if one occurred.
func (client *PandaClient) UpdateGames() error {
	client.Logger.Info("Updating games")
	body, err := client.getBody([]string{"videogames"}, nil)
	if err != nil {
		client.Logger.Errorf("Error fetching from Pandascore: %v", err)
		return err
	}

	var result pandatypes.GameLikes
	err = json.Unmarshal(body, &result)
	if err != nil {
		client.Logger.Errorf("Error unmarshalling response: %v", err)
		return err
	}
	for _, game := range result {
		client.Logger.Debugf("Writing game %s", game.Name)
		err = game.ToRow().WriteToDB(client.Ctx, client.DBConnector)
		if err != nil {
			client.Logger.Errorf("Error writing game %s to database: %v", game.Name, err)
			continue
		}
	}
	return nil
}

// GetLeagues gets the first leagues from the Pandascore API.
// @returns an error if one occurred.
func (client *PandaClient) GetLeagues(setup bool) error {
	client.Logger.Info("Getting leagues")
	keys := make(map[string]string)
	keys["sort"] = sortedBy
	for i := range Pages {
		keys["page"] = strconv.Itoa(i + firstPage)
		body, err := client.getBody([]string{"leagues"}, keys)
		if err != nil {
			client.Logger.Errorf("Error fetching from Pandascore: %v", err)
			return err
		}

		var result pandatypes.LeagueLikes
		err = json.Unmarshal(body, &result)
		if err != nil {
			client.Logger.Errorf("Error unmarshalling response: %v", err)
			return err
		}
		for _, league := range result {
			client.Logger.Debugf("Writing league %s", league.Name)
			err = league.ToRow().WriteToDB(client.Ctx, client.DBConnector)
			if err != nil {
				client.Logger.Errorf("Error writing league %s to database: %v", league.Name, err)
				continue
			}
		}
		if !setup {
			break
		}
	}
	return nil
}

// GetSeries gets the first 200 series from the Pandascore API.
// @returns an error if one occurred.
func (client *PandaClient) GetSeries(setup bool) error {
	client.Logger.Info("Getting series")
	keys := make(map[string]string)
	keys["sort"] = sortedBy
	for i := range Pages {
		client.Logger.Debugf("Getting series page %d", i)
		keys["page"] = strconv.Itoa(i + firstPage)
		body, err := client.getBody([]string{seriesEndpoint}, keys)
		if err != nil {
			client.Logger.Errorf("Error fetching from Pandascore: %v", err)
			return err
		}

		var result pandatypes.SeriesLikes
		err = json.Unmarshal(body, &result)
		if err != nil {
			client.Logger.Errorf("Error unmarshalling response: %v", err)
			return err
		}
		var exists bool
		for _, series := range result {
			exists, err = client.ExistCheck(series.League.ID, FlagLeague)
			if err != nil {
				continue
			}
			if !exists {
				err = client.GetOne(series.League.ID, FlagLeague)
				if err != nil {
					continue
				}
			}
			client.Logger.Debugf("Writing series %s, with league_id %d", series.Name, series.LeagueID)
			err = series.ToRow().WriteToDB(client.Ctx, client.DBConnector)
			if err != nil {
				client.Logger.Errorf("Error writing series %s to database: %v", series.Name, err)
				continue
			}
		}
		if !setup {
			break
		}
	}
	return nil
}

// GetTournaments gets the first 1000 tournaments from the Pandascore API.
// @returns an error if one occurred.
func (client *PandaClient) GetTournaments(setup bool) error {
	client.Logger.Info("Getting tournaments")
	keys := make(map[string]string)
	keys["sort"] = sortedBy
	for i := range Pages {
		keys["page"] = strconv.Itoa(i + firstPage)
		client.Logger.Debugf("Getting tournaments page %d", i)
		body, err := client.getBody([]string{"tournaments"}, keys)
		if err != nil {
			client.Logger.Errorf("Error fetching from Pandascore: %v", err)
			return err
		}

		var result pandatypes.TournamentLikes
		err = json.Unmarshal(body, &result)
		if err != nil {
			return err
		}
		var exists bool
		for _, tournament := range result {
			exists, err = client.ExistCheck(tournament.SerieID, FlagSeries)
			if err != nil {
				continue
			}
			if !exists {
				client.Logger.Debugf("Serie %d does not exist, getting", tournament.SerieID)
				err = client.GetOne(tournament.SerieID, FlagSeries)
				if err != nil {
					continue
				}
			}
			client.Logger.Debugf("Writing tournament %s", tournament.Name)
			err = tournament.ToRow().WriteToDB(client.Ctx, client.DBConnector)
			if err != nil {
				client.Logger.Errorf("Error writing tournament %s to database: %v", tournament.Name, err)
				continue
			}
		}
		if !setup {
			break
		}
	}
	return nil
}

// getMatchPage reads one page of a match list: upcoming, past or running.
func (client *PandaClient) getMatchPage(list string, page int) (pandatypes.MatchLikes, error) {
	return client.fetchMatches([]string{matchesEndpoint, list}, map[string]string{"page": strconv.Itoa(page)})
}

// fetchMatches makes one request that answers with an array of matches.
func (client *PandaClient) fetchMatches(paths []string, params map[string]string) (pandatypes.MatchLikes, error) {
	name := strings.Join(paths, "/")
	body, err := client.getBody(paths, params)
	if err != nil {
		client.Logger.Errorf("Error fetching %s page %s: %v", name, params["page"], err)
		return nil, err
	}
	var result pandatypes.MatchLikes
	if err = json.Unmarshal(body, &result); err != nil {
		client.Logger.Errorf("Error unmarshalling %s page %s: %v", name, params["page"], err)
		return nil, err
	}
	client.Logger.Debugf("Got %d matches from %s page %s", len(result), name, params["page"])
	return result, nil
}

// matchList is what could be read of one match list. err is the last page
// failure, if any.
type matchList struct {
	matches pandatypes.MatchLikes
	loaded  int
	failed  int
	err     error
}

// getMatchList reads a match list up to maxPages, stopping at the first page
// that isn't full. A failed page is skipped, because the later ones are still
// worth having. Pages are read one after another: Pandascore allows 60 requests
// a minute, and a burst of parallel pages is answered with 429s.
func (client *PandaClient) getMatchList(list string, maxPages int) matchList {
	var result matchList
	failuresInRow := 0
	for i := range maxPages {
		page, err := client.getMatchPage(list, i+firstPage)
		if err != nil {
			result.failed++
			result.err = err
			failuresInRow++
			if failuresInRow >= maxFailuresInRow {
				break
			}
			continue
		}
		failuresInRow = 0
		result.loaded++
		result.matches = append(result.matches, page...)
		if len(page) < perPage {
			break
		}
	}
	client.Logger.Infof("Got %d %s matches from %d pages", len(result.matches), list, result.loaded)
	return result
}

// GetMatches gets all upcoming and past matches and writes to the database.
// GetChangedMatches keeps them current in between, so this only has to catch
// what that missed. The rows it logs as changed are a measure of that.
// @returns an error if no page could be read.
func (client *PandaClient) GetMatches(setup bool) error {
	client.Logger.Info("Getting matches")
	maxPages := MatchPages
	if setup {
		maxPages = SetupMatchPages
	}
	var upcoming, past matchList
	var wg sync.WaitGroup
	wg.Go(func() { upcoming = client.getMatchList("upcoming", maxPages) })
	wg.Go(func() { past = client.getMatchList("past", maxPages) })
	wg.Wait()

	written := client.WriteMatches(slices.Concat(upcoming.matches, past.matches))
	if written.err != nil {
		return fmt.Errorf("writing matches: %w", written.err)
	}
	client.Logger.Infof("Full match read changed %d rows", written.changed)
	failed := upcoming.failed + past.failed
	err := errors.Join(upcoming.err, past.err)
	if upcoming.loaded+past.loaded == 0 {
		return fmt.Errorf("all %d match pages failed: %w", failed, err)
	}
	if failed > 0 {
		client.Logger.Warnf("%d match pages failed: %v", failed, err)
	}
	return nil
}

func (client *PandaClient) GetTeams(setup bool) error {
	client.Logger.Info("Getting teams")
	keys := make(map[string]string)
	keys["sort"] = sortedBy
	for i := range Pages {
		client.Logger.Debugf("Getting teams page %d", i)
		keys["page"] = strconv.Itoa(i + firstPage)
		body, err := client.getBody([]string{"teams"}, keys)
		if err != nil {
			client.Logger.Errorf("Error fetching from Pandascore: %v", err)
			return err
		}

		var result pandatypes.TeamLikes
		err = json.Unmarshal(body, &result)
		if err != nil {
			client.Logger.Errorf("Error unmarshalling response: %v", err)
			return err
		}
		for _, teams := range result {
			// current_videogame is nullable and teams.game_id is a foreign key.
			if teams.CurrentVideogame.ID == 0 {
				client.Logger.Debugf("Skipping team %d, it has no game", teams.ID)
				continue
			}
			client.Logger.Debugf("Writing team %s in game %d", teams.Name, teams.CurrentVideogame.ID)
			err = teams.ToRow().WriteToDB(client.Ctx, client.DBConnector)
			if err != nil {
				client.Logger.Errorf("Error writing team to database: %v", err)
				continue
			}
		}
		if !setup {
			break
		}
	}
	return nil
}

// GetLives polls the /matches/running endpoint and updates the is_live flag for all matches.
// Matches in the response have is_live=true; matches not in the response have is_live=false.
// We use /matches/running (not /lives) because /lives only contains matches PandaScore's
// broadcast detector has actively verified — it lags real-time by minutes and misses
// matches whose streams haven't been picked up. /matches/running flips on when a match
// actually starts, which can be before or after its scheduled time.
func (client *PandaClient) GetLives() error {
	client.Logger.Info("Getting live matches")

	result, err := client.getRunningMatches()
	if err != nil {
		return err
	}

	client.Logger.Infof("Got %d live matches", len(result))

	// Write live matches to DB (refreshes stream_url etc.)
	client.WriteMatches(result)

	// Extract IDs of live matches. Never nil: "nothing is live" must clear flags.
	liveIDs := make([]int32, 0, len(result))
	for _, match := range result {
		// A match can end between the feed updating its status and dropping it.
		if match.IsFinished() {
			continue
		}
		id32, convErr := pandatypes.SafeIntToInt32(match.ID)
		if convErr != nil {
			client.Logger.Errorf("Error converting match ID %d to int32: %v", match.ID, convErr)
			continue
		}
		liveIDs = append(liveIDs, id32)
	}

	flipped, err := client.DBConnector.SyncMatchesIsLive(client.Ctx, liveIDs)
	if err != nil {
		client.Logger.Errorf("Error syncing is_live: %v", err)
		return err
	}
	client.Logger.Debugf("Synced is_live for %d live matches", len(liveIDs))

	// Fetch a match that just left the running feed, so its result doesn't wait
	// for Pandascore's next edit. If this fails, the change poll still has it.
	for _, row := range flipped {
		if row.IsLive {
			continue
		}
		if refreshErr := client.refreshMatch(row.ID); refreshErr != nil {
			client.Logger.Errorf("Error refreshing ended match %d: %v", row.ID, refreshErr)
		}
	}

	return nil
}

// getRunningMatches reads every page of /matches/running. All of them must load:
// a match missing from this list has is_live cleared, so a partial list would
// mark running matches as over.
func (client *PandaClient) getRunningMatches() (pandatypes.MatchLikes, error) {
	var result pandatypes.MatchLikes
	for i := range Pages {
		page, err := client.getMatchPage("running", i+firstPage)
		if err != nil {
			return nil, err
		}
		result = append(result, page...)
		if len(page) < perPage {
			break
		}
	}
	return result, nil
}

// refreshMatch rewrites one match from its own endpoint, or records that
// Pandascore no longer has it. Only a 404 for the match itself counts: GetOne
// also resolves parents, and a missing parent says nothing about the match.
func (client *PandaClient) refreshMatch(id int32) error {
	err := client.GetOne(int(id), FlagMatch)
	var statusErr *StatusError
	if errors.As(err, &statusErr) && statusErr.Code == http.StatusNotFound &&
		statusErr.Path == fmt.Sprintf("%s/%d", matchesEndpoint, id) {
		return client.DBConnector.MarkMatchRemoved(client.Ctx, id)
	}
	return err
}

// ReconcileMatches refetches matches that left every feed without reaching a
// terminal status, which the feeds alone would never resolve. Canceled matches
// are the main case. Stops early if Pandascore itself keeps failing, since the
// rest of the batch would only burn the hourly quota, and the next run picks
// them up. A failure confined to one match is skipped: stopping for it would
// halt every run at the same row, because the batch is newest first.
func (client *PandaClient) ReconcileMatches() error {
	ids, err := client.DBConnector.GetMatchesToReconcile(client.Ctx, ReconcileBatch)
	if err != nil {
		return err
	}
	client.Logger.Infof("Reconciling %d matches", len(ids))
	failures := 0
	for _, id := range ids {
		if err = client.refreshMatch(id); err != nil {
			client.Logger.Errorf("Error reconciling match %d: %v", id, err)
			if !isUpstreamFailure(err) {
				continue
			}
			failures++
			if failures >= maxFailuresInRow {
				return fmt.Errorf("stopped reconciling after %d failures in a row: %w", failures, err)
			}
			continue
		}
		failures = 0
	}
	return nil
}

// isUpstreamFailure reports whether an error is Pandascore being unavailable,
// rather than something wrong with one match.
func isUpstreamFailure(err error) bool {
	var statusErr *StatusError
	if errors.As(err, &statusErr) {
		return isRetryable(statusErr.Code)
	}
	var urlErr *url.Error
	return errors.As(err, &urlErr)
}
