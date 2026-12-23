package client

import (
	"errors"
	"fmt"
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
	// missedRetryWindow is how long a match that couldn't be written is tried
	// again. After that it's left to the daily run, because its tournament may be
	// gone for good.
	missedRetryWindow = time.Hour
	// Pandascore keeps editing matches from past seasons, which stalka doesn't
	// store. Only matches scheduled inside these bounds are asked for.
	changedMatchMaxAge = 30 * day
	changedMatchAhead  = 365 * day
	// maxChangePages caps one poll. The next one carries on where it stopped.
	maxChangePages = 10
)

// changeCursor is a place in the change feed, which is read oldest first. It
// moves by time, because a match modified during the read leaves its place and
// shifts every later match up. Counting pages would skip one.
type changeCursor struct {
	since time.Time
	// page only counts past firstPage while a whole page shares one modified_at.
	page int
}

// after returns the place that follows a page read at c, and whether the feed
// may have more there already.
func (c changeCursor) after(page pandatypes.MatchLikes) (changeCursor, bool) {
	newest := c.since
	if len(page) > 0 {
		newest = page[len(page)-1].ModifiedAt.Truncate(time.Second)
	}
	switch {
	case len(page) == perPage && newest.After(c.since):
		return changeCursor{since: newest, page: firstPage}, true
	case len(page) == perPage:
		return changeCursor{since: c.since, page: c.page + 1}, true
	case len(page) == 0 && c.page == firstPage:
		return c, false
	default:
		return changeCursor{since: newest.Add(-changeOverlap), page: firstPage}, false
	}
}

// missedMatch is a match that couldn't be written, and when that first happened.
type missedMatch struct {
	match pandatypes.MatchLike
	since time.Time
}

// ResumeChanges points the change poll at what the database last had. Call it
// before anything writes a match, since that moves the newest one stored.
// @returns false if the database is empty or too far behind to catch up, and
// needs Startup.
func (client *PandaClient) ResumeChanges() bool {
	latest, err := client.latestStoredChange()
	if err != nil {
		client.Logger.Errorf("Error reading the newest stored match, running the full setup: %v", err)
	}
	canCatchUp := time.Since(latest) <= maxCatchUp
	if !canCatchUp {
		// Startup reads the rest.
		latest = time.Now()
	}
	client.changes = changeCursor{since: latest.Add(-catchUpOverlap), page: firstPage}
	return canCatchUp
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
// new fixtures, reschedules, cancellations and results. It also tries the ones
// it couldn't write before. Call ResumeChanges once first.
// @returns an error if a page couldn't be read, or the database couldn't be
// reached. The next call carries on from the last page that was written.
func (client *PandaClient) GetChangedMatches() error {
	var retries pandatypes.MatchLikes
	for _, missed := range client.missed {
		retries = append(retries, missed.match)
	}
	for range maxChangePages {
		page, err := client.getChangedPage(client.changes)
		if err != nil {
			return err
		}
		if err = client.writeChanged(append(retries, page...)); err != nil {
			return err
		}
		retries = nil
		var more bool
		if client.changes, more = client.changes.after(page); !more {
			break
		}
	}
	return nil
}

// getChangedPage reads one page of the change feed.
func (client *PandaClient) getChangedPage(at changeCursor) (pandatypes.MatchLikes, error) {
	now := time.Now()
	return client.fetchMatches([]string{matchesEndpoint}, map[string]string{
		"sort":                "modified_at",
		"page":                strconv.Itoa(at.page),
		"range[modified_at]":  timeRange(at.since, now.Add(day)),
		"range[scheduled_at]": timeRange(now.Add(-changedMatchMaxAge), now.Add(changedMatchAhead)),
	})
}

// writeChanged writes matches and keeps the ones that failed for the next poll.
// @returns an error if the database couldn't be reached. Nothing was tried then.
func (client *PandaClient) writeChanged(matches pandatypes.MatchLikes) error {
	if len(matches) == 0 {
		return nil
	}
	written := client.WriteMatches(matches)
	if written.err != nil {
		return fmt.Errorf("writing changed matches: %w", written.err)
	}
	client.Logger.Infof("Read %d changed matches, %d rows changed", len(matches), written.changed)

	now := time.Now()
	firstMissed := make(map[int]time.Time)
	for _, match := range matches {
		if missed, ok := client.missed[match.ID]; ok {
			firstMissed[match.ID] = missed.since
			delete(client.missed, match.ID)
		}
	}
	for _, match := range written.missed {
		since, ok := firstMissed[match.ID]
		if !ok {
			since = now
		}
		if now.Sub(since) > missedRetryWindow {
			client.Logger.Errorf("Giving up on match %d, the daily run will try it again", match.ID)
			continue
		}
		if client.missed == nil {
			client.missed = make(map[int]missedMatch)
		}
		client.missed[match.ID] = missedMatch{match: match, since: since}
	}
	return nil
}

// timeRange formats a value for one of Pandascore's range[] filters, which need
// both ends.
func timeRange(from, to time.Time) string {
	return from.UTC().Format(time.RFC3339) + "," + to.UTC().Format(time.RFC3339)
}
