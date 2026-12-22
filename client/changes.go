package client

import (
	"errors"
	"strconv"
	"time"

	"github.com/feimaomiao/stalka/pandatypes"
	"github.com/jackc/pgx/v5"
)

const (
	day = 24 * time.Hour
	// changeOverlap is re-read on every poll, in case a match shows up in the
	// feed slightly after one that was modified later.
	changeOverlap = 5 * time.Minute
	// catchUpOverlap is re-read after a restart. The newest stored match says when
	// stalka last wrote, but the lives poll can write one while the change poll is
	// failing, so older changes may still be missing.
	catchUpOverlap = day
	// maxCatchUp is how old the stored matches may be before a restart reloads
	// everything instead of catching up.
	maxCatchUp = 7 * day
	// missedRetryWindow is how long a match that couldn't be written is asked for
	// again. After that it's left to the daily run, so that a match whose
	// tournament is gone for good can't hold the poll back.
	missedRetryWindow = time.Hour
	// Pandascore keeps editing matches from past seasons, which stalka doesn't
	// store. Only matches scheduled inside these bounds are asked for.
	changedMatchMaxAge = 30 * day
	changedMatchAhead  = 365 * day
	// maxChangePages caps one poll. The next one carries on where it stopped.
	maxChangePages = 10
)

// NeedsSetup reports whether the database is empty or too far behind for the
// change poll and the daily run to bring it up to date.
func (client *PandaClient) NeedsSetup() bool {
	latest, err := client.latestStoredChange()
	if err != nil {
		client.Logger.Errorf("Error reading the newest stored match, running the full setup: %v", err)
		return true
	}
	return time.Since(latest) > maxCatchUp
}

// latestStoredChange returns the newest modified_at in the database, or the zero
// time if there is none.
func (client *PandaClient) latestStoredChange() (time.Time, error) {
	latest, err := client.DBConnector.LatestMatchModified(client.Ctx)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, nil
	}
	return latest.Time, err
}

// GetChangedMatches writes every match Pandascore modified since the last call:
// new fixtures, reschedules, cancellations and results. The first call after a
// restart goes back to what the database last had.
// @returns an error if a page couldn't be read. The next call asks for it again.
func (client *PandaClient) GetChangedMatches() error {
	since := client.changedSince.Add(-changeOverlap)
	if client.changedSince.IsZero() {
		latest, err := client.latestStoredChange()
		if err != nil {
			return err
		}
		since = latest.Add(-catchUpOverlap)
	}

	now := time.Now()
	params := map[string]string{
		// Oldest first, so a match modified while we read moves to the end of the
		// list instead of pushing another one off the page we read next.
		"sort":                "modified_at",
		"range[modified_at]":  timeRange(since, now.Add(day)),
		"range[scheduled_at]": timeRange(now.Add(-changedMatchMaxAge), now.Add(changedMatchAhead)),
	}
	var matches pandatypes.MatchLikes
	var pageErr error
	for i := range maxChangePages {
		params["page"] = strconv.Itoa(i + firstPage)
		var page pandatypes.MatchLikes
		if page, pageErr = client.fetchMatches([]string{matchesEndpoint}, params); pageErr != nil {
			break
		}
		matches = append(matches, page...)
		if len(page) < perPage {
			break
		}
	}
	// What was read before a failed page still counts.
	if len(matches) == 0 {
		return pageErr
	}
	written := client.WriteMatches(matches)
	client.Logger.Infof("Read %d changed matches, %d rows changed", len(matches), written.changed)
	client.changedSince = nextChangedSince(matches[len(matches)-1].ModifiedAt, written.missed, now)
	return pageErr
}

// nextChangedSince returns where the next poll starts: at the newest match read,
// or at the oldest recent one that couldn't be written.
func nextChangedSince(newest time.Time, missed []time.Time, now time.Time) time.Time {
	next := newest
	for _, modified := range missed {
		if modified.Before(next) && now.Sub(modified) < missedRetryWindow {
			next = modified
		}
	}
	return next
}

// timeRange formats a value for one of Pandascore's range[] filters, which need
// both ends.
func timeRange(from, to time.Time) string {
	return from.UTC().Format(time.RFC3339) + "," + to.UTC().Format(time.RFC3339)
}
