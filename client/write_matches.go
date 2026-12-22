package client

import (
	"cmp"
	"context"
	"slices"

	"github.com/feimaomiao/stalka/dbtypes"
	"github.com/feimaomiao/stalka/pandatypes"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// BatchDB is a database that can also send many statements in one round trip.
// *pgxpool.Pool is one.
type BatchDB interface {
	dbtypes.DBTX
	SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults
}

// batchQueue is a dbtypes.DBTX that queues writes instead of running them, so
// every row's own WriteToDB can fill a batch. Reads still go to the database.
type batchQueue struct {
	dbtypes.DBTX
	batch *pgx.Batch
}

func (q batchQueue) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	q.batch.Queue(sql, args...)
	return pgconn.CommandTag{}, nil
}

// WriteResult is what came of writing some matches.
type WriteResult struct {
	// changed counts the rows a batch inserted or updated. Rows that already
	// matched don't count.
	changed int64
	// missed holds the matches that weren't written, for the change poll to try
	// again.
	missed pandatypes.MatchLikes
	// err is set if the database couldn't be read, in which case no match was
	// tried.
	err error
}

// WriteMatches writes the matches to the database, along with any tournament,
// series or team they need that isn't stored yet. Matches whose tournament or
// series can't be loaded are skipped and reported as missed.
// @param matches - the matches to write.
func (client *PandaClient) WriteMatches(matches pandatypes.MatchLikes) WriteResult {
	var result WriteResult
	if len(matches) == 0 {
		return result
	}
	// Tournaments go first: fetching a missing one also stores its series.
	tournaments, err := client.ensureStored(FlagTournament, client.DBConnector.ExistingTournamentIDs,
		matchIDs(matches, func(m pandatypes.MatchLike) int { return m.Tournament.ID }))
	if err != nil {
		client.Logger.Errorf("Error checking tournaments: %v", err)
		result.err = err
		return result
	}
	// A match can move to a series its stored tournament doesn't point at yet, so
	// having the tournament doesn't mean the series is there.
	series, err := client.ensureStored(FlagSeries, client.DBConnector.ExistingSeriesIDs,
		matchIDs(matches, func(m pandatypes.MatchLike) int { return m.Serie.ID }))
	if err != nil {
		client.Logger.Errorf("Error checking series: %v", err)
		result.err = err
		return result
	}

	writable := make(pandatypes.MatchLikes, 0, len(matches))
	for _, match := range matches {
		if !tournaments[match.Tournament.ID] || !series[match.Serie.ID] {
			client.Logger.Errorf("Skipping match %d: tournament %d or series %d is missing",
				match.ID, match.Tournament.ID, match.Serie.ID)
			result.missed = append(result.missed, match)
			continue
		}
		writable = append(writable, match)
	}
	// A batch holds its row locks until it commits. Taking them in one order, as
	// missingTeams does too, keeps the minute poll and the daily run from
	// deadlocking each other.
	slices.SortStableFunc(writable, func(a, b pandatypes.MatchLike) int { return cmp.Compare(a.ID, b.ID) })

	rows := client.missingTeams(writable)
	for _, match := range writable {
		rows = append(rows, match.ToRow())
	}
	changed, failed := client.writeRows(rows)
	result.changed = changed
	failedIDs := make(map[int]bool)
	for _, row := range failed {
		if match, ok := row.(pandatypes.MatchRow); ok {
			failedIDs[match.ID] = true
		}
	}
	for _, match := range writable {
		if failedIDs[match.ID] {
			result.missed = append(result.missed, match)
		}
	}
	return result
}

// matchIDs collects one id per match, without repeats.
func matchIDs(matches pandatypes.MatchLikes, id func(pandatypes.MatchLike) int) []int {
	ids := make([]int, 0, len(matches))
	for _, match := range matches {
		ids = append(ids, id(match))
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

// storedIDs returns which of ids the lookup finds in the database.
func (client *PandaClient) storedIDs(
	lookup func(context.Context, []int32) ([]int32, error), ids []int,
) (map[int]bool, error) {
	wanted := make([]int32, 0, len(ids))
	for _, id := range ids {
		id32, err := pandatypes.SafeIntToInt32(id)
		if err != nil {
			client.Logger.Errorf("Error converting ID %d to int32: %v", id, err)
			continue
		}
		wanted = append(wanted, id32)
	}
	found, err := lookup(client.Ctx, wanted)
	if err != nil {
		return nil, err
	}
	stored := make(map[int]bool, len(ids))
	for _, id := range found {
		stored[int(id)] = true
	}
	return stored, nil
}

// ensureStored fetches every id the lookup doesn't find, once each, and returns
// the ids that are stored afterwards.
func (client *PandaClient) ensureStored(
	flag GetChoice, lookup func(context.Context, []int32) ([]int32, error), ids []int,
) (map[int]bool, error) {
	stored, err := client.storedIDs(lookup, ids)
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		if stored[id] {
			continue
		}
		// GetOne logs its own failures.
		if client.GetOne(id, flag) == nil {
			stored[id] = true
		}
	}
	return stored, nil
}

// missingTeams returns a row for each team in the matches that isn't stored.
// Stored teams are left alone: the daily run refreshes those.
func (client *PandaClient) missingTeams(matches pandatypes.MatchLikes) []pandatypes.RowLike {
	teams := make(map[int]pandatypes.TeamRow)
	ids := make([]int, 0)
	for _, match := range matches {
		if match.WinnerType != "Team" {
			continue
		}
		for _, opponent := range match.Opponents {
			team := opponent.Opponent
			if _, seen := teams[team.ID]; seen {
				continue
			}
			ids = append(ids, team.ID)
			teams[team.ID] = pandatypes.TeamRow{
				ID:        team.ID,
				GameID:    match.Videogame.ID,
				Name:      team.Name,
				Acronym:   team.Acronym,
				Slug:      team.Slug,
				ImageLink: team.ImageURL,
			}
		}
	}
	if len(ids) == 0 {
		return nil
	}
	stored, err := client.storedIDs(client.DBConnector.ExistingTeamIDs, ids)
	if err != nil {
		// Matches don't reference teams, so they can still be written.
		client.Logger.Errorf("Error checking teams: %v", err)
		return nil
	}
	slices.Sort(ids)
	rows := make([]pandatypes.RowLike, 0)
	for _, id := range ids {
		if !stored[id] {
			rows = append(rows, teams[id])
		}
	}
	return rows
}

// writeRows writes all rows in one batch, which Postgres commits as a whole. One
// bad row therefore fails every row, so on an error each is written by itself.
// @returns how many rows the batch changed, and the rows that couldn't be written.
func (client *PandaClient) writeRows(rows []pandatypes.RowLike) (int64, []pandatypes.RowLike) {
	var failed []pandatypes.RowLike
	batch := new(pgx.Batch)
	queue := dbtypes.New(batchQueue{DBTX: client.DB, batch: batch})
	queued := make([]pandatypes.RowLike, 0, len(rows))
	for _, row := range rows {
		if err := row.WriteToDB(client.Ctx, queue); err != nil {
			client.Logger.Errorf("Error preparing row: %v", err)
			failed = append(failed, row)
			continue
		}
		queued = append(queued, row)
	}
	if len(queued) == 0 {
		return 0, failed
	}
	changed, err := client.sendBatch(batch)
	if err == nil {
		return changed, failed
	}
	client.Logger.Warnf("Batch of %d rows failed, writing them one at a time: %v", len(queued), err)
	for _, row := range queued {
		if err = row.WriteToDB(client.Ctx, client.DBConnector); err != nil {
			client.Logger.Errorf("Error writing row: %v", err)
			failed = append(failed, row)
		}
	}
	return 0, failed
}

// sendBatch runs a batch of writes and counts the rows they changed.
func (client *PandaClient) sendBatch(batch *pgx.Batch) (int64, error) {
	results := client.DB.SendBatch(client.Ctx, batch)
	var changed int64
	for range batch.Len() {
		tag, err := results.Exec()
		if err != nil {
			_ = results.Close()
			return 0, err
		}
		changed += tag.RowsAffected()
	}
	return changed, results.Close()
}
