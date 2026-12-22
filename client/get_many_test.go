package client

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/feimaomiao/stalka/dbtypes"
	"github.com/feimaomiao/stalka/pandatypes"
	"github.com/h2non/gock"
	"github.com/nbio/st"
	"github.com/pashagolub/pgxmock/v4"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest"
)

func TestUpdateGames(t *testing.T) {
	logger := zaptest.NewLogger(t).Sugar()
	mockDB, err := pgxmock.NewPool()
	st.Assert(t, err, nil)
	defer mockDB.Close()
	mockQueries := dbtypes.New(mockDB)

	client := &PandaClient{
		BaseURL:     "https://api.pandascore.io",
		Pandasecret: "fakesecret",
		Logger:      logger,
		HTTPClient:  &http.Client{},
		DBConnector: mockQueries,
		Ctx:         context.Background(),
	}

	t.Run("Success - UpdateGames", func(t *testing.T) {
		gock.InterceptClient(client.HTTPClient)
		defer gock.Off()

		gameData, err := os.ReadFile("../static/fetch_data/videogames.json")
		st.Assert(t, err, nil)

		var gameResponse pandatypes.GameLike
		err = json.Unmarshal(gameData, &gameResponse)
		st.Assert(t, err, nil)

		gock.New("https://api.pandascore.io").
			Get("/videogames").
			Reply(200).
			BodyString("[" + string(gameData) + "]")

		mockDB.ExpectExec("INSERT INTO games").
			WithArgs(
				int32(gameResponse.ID),
				gameResponse.Name,
				pgxmock.AnyArg(),
			).
			WillReturnResult(pgxmock.NewResult("INSERT", 1))

		err = client.UpdateGames()
		st.Expect(t, err, nil)
		st.Expect(t, gock.IsDone(), true)
	})

	t.Run("Error - MakeRequest fails", func(t *testing.T) {
		gock.InterceptClient(client.HTTPClient)
		defer gock.Off()

		gock.New("https://api.pandascore.io").
			Get("/videogames").
			ReplyError(io.ErrUnexpectedEOF)

		err := client.UpdateGames()
		st.Reject(t, err, nil)
	})

	t.Run("Error - Invalid JSON response", func(t *testing.T) {
		gock.InterceptClient(client.HTTPClient)
		defer gock.Off()

		gock.New("https://api.pandascore.io").
			Get("/videogames").
			Reply(200).
			BodyString("invalid json")

		err := client.UpdateGames()
		st.Reject(t, err, nil)
	})
}

func TestGetLeagues(t *testing.T) {
	logger := zaptest.NewLogger(t).Sugar()
	mockDB, err := pgxmock.NewPool()
	st.Assert(t, err, nil)
	defer mockDB.Close()
	mockQueries := dbtypes.New(mockDB)

	client := &PandaClient{
		BaseURL:     "https://api.pandascore.io",
		Pandasecret: "fakesecret",
		Logger:      logger,
		HTTPClient:  &http.Client{},
		DBConnector: mockQueries,
		Ctx:         context.Background(),
	}

	t.Run("Success - GetLeagues with setup=false", func(t *testing.T) {
		gock.InterceptClient(client.HTTPClient)
		defer gock.Off()

		leagueData, err := os.ReadFile("../static/fetch_data/leagues.json")
		st.Assert(t, err, nil)

		gock.New("https://api.pandascore.io").
			Get("/leagues").
			MatchParam("sort", "-modified_at").
			MatchParam("page", "1").
			Reply(200).
			BodyString("[" + string(leagueData) + "]")

		mockDB.ExpectExec("INSERT INTO leagues").
			WithArgs(pgxmock.AnyArg(), pgxmock.AnyArg(), pgxmock.AnyArg(), pgxmock.AnyArg(), pgxmock.AnyArg()).
			WillReturnResult(pgxmock.NewResult("INSERT", 1))

		err = client.GetLeagues(false)
		st.Expect(t, err, nil)
	})

	t.Run("Error - MakeRequest fails", func(t *testing.T) {
		gock.InterceptClient(client.HTTPClient)
		defer gock.Off()

		gock.New("https://api.pandascore.io").
			Get("/leagues").
			ReplyError(io.ErrUnexpectedEOF)

		err := client.GetLeagues(false)
		st.Reject(t, err, nil)
	})
}

func TestGetSeries(t *testing.T) {
	logger := zaptest.NewLogger(t).Sugar()
	mockDB, err := pgxmock.NewPool()
	st.Assert(t, err, nil)
	defer mockDB.Close()
	mockQueries := dbtypes.New(mockDB)

	client := &PandaClient{
		BaseURL:     "https://api.pandascore.io",
		Pandasecret: "fakesecret",
		Logger:      logger,
		HTTPClient:  &http.Client{},
		DBConnector: mockQueries,
		Ctx:         context.Background(),
	}

	t.Run("Success - GetSeries with existing league", func(t *testing.T) {
		gock.InterceptClient(client.HTTPClient)
		defer gock.Off()

		seriesData, err := os.ReadFile("../static/fetch_data/series.json")
		st.Assert(t, err, nil)

		var seriesResponse pandatypes.SeriesLike
		err = json.Unmarshal(seriesData, &seriesResponse)
		st.Assert(t, err, nil)

		gock.New("https://api.pandascore.io").
			Get("/series").
			Reply(200).
			BodyString("[" + string(seriesData) + "]")

		// Mock LeagueExist to return that league exists
		mockDB.ExpectQuery("SELECT COUNT").
			WithArgs(int32(seriesResponse.LeagueID)).
			WillReturnRows(pgxmock.NewRows([]string{"count"}).AddRow(int64(1)))

		mockDB.ExpectExec("INSERT INTO series").
			WithArgs(pgxmock.AnyArg(), pgxmock.AnyArg(), pgxmock.AnyArg(), pgxmock.AnyArg(), pgxmock.AnyArg()).
			WillReturnResult(pgxmock.NewResult("INSERT", 1))

		err = client.GetSeries(false)
		st.Expect(t, err, nil)
	})

	t.Run("Error - MakeRequest fails", func(t *testing.T) {
		gock.InterceptClient(client.HTTPClient)
		defer gock.Off()

		gock.New("https://api.pandascore.io").
			Get("/series").
			ReplyError(io.ErrUnexpectedEOF)

		err := client.GetSeries(false)
		st.Reject(t, err, nil)
	})
}

func TestGetTournaments(t *testing.T) {
	logger := zaptest.NewLogger(t).Sugar()
	mockDB, err := pgxmock.NewPool()
	st.Assert(t, err, nil)
	defer mockDB.Close()
	mockQueries := dbtypes.New(mockDB)

	client := &PandaClient{
		BaseURL:     "https://api.pandascore.io",
		Pandasecret: "fakesecret",
		Logger:      logger,
		HTTPClient:  &http.Client{},
		DBConnector: mockQueries,
		Ctx:         context.Background(),
	}

	t.Run("Success - GetTournaments with existing series", func(t *testing.T) {
		gock.InterceptClient(client.HTTPClient)
		defer gock.Off()

		tournamentData, err := os.ReadFile("../static/fetch_data/tournaments.json")
		st.Assert(t, err, nil)

		var tournamentResponse pandatypes.TournamentLike
		err = json.Unmarshal(tournamentData, &tournamentResponse)
		st.Assert(t, err, nil)

		gock.New("https://api.pandascore.io").
			Get("/tournaments").
			MatchParam("sort", "-modified_at").
			MatchParam("page", "1").
			Reply(200).
			BodyString("[" + string(tournamentData) + "]")

		// Mock SeriesExist to return that series exists
		mockDB.ExpectQuery("SELECT COUNT").
			WithArgs(int32(tournamentResponse.SerieID)).
			WillReturnRows(pgxmock.NewRows([]string{"count"}).AddRow(int64(1)))

		mockDB.ExpectExec("INSERT INTO tournaments").
			WithArgs(pgxmock.AnyArg(), pgxmock.AnyArg(), pgxmock.AnyArg(), pgxmock.AnyArg(), pgxmock.AnyArg(), pgxmock.AnyArg(), pgxmock.AnyArg()).
			WillReturnResult(pgxmock.NewResult("INSERT", 1))

		err = client.GetTournaments(false)
		st.Expect(t, err, nil)
	})

	t.Run("Error - MakeRequest fails", func(t *testing.T) {
		gock.InterceptClient(client.HTTPClient)
		defer gock.Off()

		gock.New("https://api.pandascore.io").
			Get("/tournaments").
			ReplyError(io.ErrUnexpectedEOF)

		err := client.GetTournaments(false)
		st.Reject(t, err, nil)
	})
}

func TestGetMatchPage(t *testing.T) {
	const path = "/matches/upcoming/"
	cases := []struct {
		name    string
		reply   func()
		want    int
		wantErr bool
	}{
		{
			name: "reads the page",
			reply: func() {
				gock.New(livesTestBaseURL).Get(path).MatchParam("page", "3").
					Reply(http.StatusOK).BodyString("[" + matchBody + "]")
			},
			want: 1,
		},
		{
			name:    "non-200 is an error",
			reply:   func() { gock.New(livesTestBaseURL).Get(path).Reply(http.StatusForbidden) },
			wantErr: true,
		},
		{
			name:    "invalid JSON is an error",
			reply:   func() { gock.New(livesTestBaseURL).Get(path).Reply(http.StatusOK).BodyString("invalid json") },
			wantErr: true,
		},
		{
			name:    "transport failure is an error",
			reply:   func() { gock.New(livesTestBaseURL).Get(path).ReplyError(io.ErrUnexpectedEOF) },
			wantErr: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client, _ := newLivesClient(t)
			tc.reply()

			matches, err := client.getMatchPage("upcoming", 3)
			st.Expect(t, err != nil, tc.wantErr)
			st.Expect(t, len(matches), tc.want)
			st.Expect(t, gock.IsDone(), true)
		})
	}
}

// Pages are 1-indexed: asking for page=0 returns nothing, so a list that starts
// there silently does no work.
func TestGetMatchList(t *testing.T) {
	const path = "/matches/past/"
	reply := func(page int) *gock.Response {
		// gock matches params as regular expressions, so anchor page 1 against 10.
		return gock.New(livesTestBaseURL).Get(path).MatchParam("page", "^"+strconv.Itoa(page)+"$").Reply(http.StatusOK)
	}
	fail := func(page int) {
		gock.New(livesTestBaseURL).Get(path).MatchParam("page", "^"+strconv.Itoa(page)+"$").Reply(http.StatusForbidden)
	}

	t.Run("stops at the first page that isn't full", func(t *testing.T) {
		client, _ := newLivesClient(t)
		reply(1).BodyString(fullMatchPage())
		reply(2).BodyString("[" + matchBody + "]")

		list := client.getMatchList("past", MatchPages)
		st.Expect(t, len(list.matches), perPage+1)
		st.Expect(t, client.Run.Load(), int64(2))
		st.Expect(t, gock.IsDone(), true)
	})

	t.Run("stops at the page cap", func(t *testing.T) {
		client, _ := newLivesClient(t)
		reply(1).BodyString(fullMatchPage())
		reply(2).BodyString(fullMatchPage())

		list := client.getMatchList("past", 2)
		st.Expect(t, len(list.matches), 2*perPage)
		st.Expect(t, client.Run.Load(), int64(2))
	})

	t.Run("a failed page doesn't lose the next one", func(t *testing.T) {
		client, _ := newLivesClient(t)
		fail(1)
		reply(2).BodyString("[" + matchBody + "]")

		list := client.getMatchList("past", MatchPages)
		st.Expect(t, len(list.matches), 1)
		st.Expect(t, list.loaded, 1)
		st.Expect(t, list.failed, 1)
		st.Reject(t, list.err, nil)
	})

	t.Run("gives up when every page fails", func(t *testing.T) {
		client, _ := newLivesClient(t)
		gock.New(livesTestBaseURL).Get(path).Persist().Reply(http.StatusForbidden)

		list := client.getMatchList("past", MatchPages)
		st.Expect(t, list.loaded, 0)
		st.Expect(t, client.Run.Load(), int64(maxFailuresInRow))
	})
}

func TestGetMatchesWritesBothLists(t *testing.T) {
	client, mockDB := newLivesClient(t)
	gock.New(livesTestBaseURL).Get("/matches/upcoming/").Reply(http.StatusOK).BodyString("[" + matchBody + "]")
	gock.New(livesTestBaseURL).Get("/matches/past/").Reply(http.StatusOK).
		BodyString("[" + strings.Replace(matchBody, `"id": 5`, `"id": 6`, 1) + "]")
	expectMatchBatch(mockDB, 2)

	st.Expect(t, client.GetMatches(false), nil)
	st.Expect(t, gock.IsDone(), true)
	st.Expect(t, mockDB.ExpectationsWereMet(), nil)
}

func TestGetTeams(t *testing.T) {
	logger := zaptest.NewLogger(t).Sugar()
	mockDB, err := pgxmock.NewPool()
	st.Assert(t, err, nil)
	defer mockDB.Close()
	mockQueries := dbtypes.New(mockDB)

	client := &PandaClient{
		BaseURL:     "https://api.pandascore.io",
		Pandasecret: "fakesecret",
		Logger:      logger,
		HTTPClient:  &http.Client{},
		DBConnector: mockQueries,
		Ctx:         context.Background(),
	}

	t.Run("Success - GetTeams with setup=false", func(t *testing.T) {
		gock.InterceptClient(client.HTTPClient)
		defer gock.Off()

		teamData, err := os.ReadFile("../static/fetch_data/teams.json")
		st.Assert(t, err, nil)

		gock.New("https://api.pandascore.io").
			Get("/teams").
			Reply(200).
			BodyString("[" + string(teamData) + "]")

		mockDB.ExpectExec("INSERT INTO teams").
			WithArgs(pgxmock.AnyArg(), pgxmock.AnyArg(), pgxmock.AnyArg(), pgxmock.AnyArg(), pgxmock.AnyArg(), pgxmock.AnyArg()).
			WillReturnResult(pgxmock.NewResult("INSERT", 1))

		err = client.GetTeams(false)
		st.Expect(t, err, nil)
	})

	t.Run("Error - MakeRequest fails", func(t *testing.T) {
		gock.InterceptClient(client.HTTPClient)
		defer gock.Off()

		gock.New("https://api.pandascore.io").
			Get("/teams").
			ReplyError(io.ErrUnexpectedEOF)

		err := client.GetTeams(false)
		st.Reject(t, err, nil)
	})

	t.Run("Error - Invalid JSON response", func(t *testing.T) {
		gock.InterceptClient(client.HTTPClient)
		defer gock.Off()

		gock.New("https://api.pandascore.io").
			Get("/teams").
			Reply(200).
			BodyString("invalid json")

		err := client.GetTeams(false)
		st.Reject(t, err, nil)
	})
}

func TestConstants(t *testing.T) {
	// Test that the constants have the expected values
	st.Expect(t, sortedBy, "-modified_at")
	st.Expect(t, Pages, 20)
	st.Expect(t, MatchPages, 10)
	st.Expect(t, SetupMatchPages, 25)
}

const livesTestBaseURL = "https://api.pandascore.test/"

func newLivesClient(t *testing.T) (*PandaClient, pgxmock.PgxPoolIface) {
	t.Helper()
	mockDB, err := pgxmock.NewPool()
	st.Assert(t, err, nil)
	t.Cleanup(mockDB.Close)
	client := &PandaClient{
		BaseURL:     livesTestBaseURL,
		Pandasecret: "test_secret",
		Logger:      zap.NewNop().Sugar(),
		HTTPClient:  &http.Client{},
		DBConnector: dbtypes.New(mockDB),
		DB:          mockDB,
		Ctx:         context.Background(),
	}
	gock.InterceptClient(client.HTTPClient)
	t.Cleanup(gock.Off)
	return client, mockDB
}

func TestGetLives(t *testing.T) {
	const running = `[
		{"id": 1, "name": "Live 1", "tournament": {"id": 1000}, "serie": {"id": 100},
		 "number_of_games": 3, "scheduled_at": "2026-05-01T14:00:00Z"},
		{"id": 2, "name": "Live 2", "tournament": {"id": 1000}, "serie": {"id": 100},
		 "number_of_games": 3, "scheduled_at": "2026-05-01T15:00:00Z"}
	]`

	t.Run("Success - syncs is_live to the running ids", func(t *testing.T) {
		client, mockDB := newLivesClient(t)
		gock.New(livesTestBaseURL).
			Get("/matches/running/").
			MatchHeader("Authorization", "Bearer test_secret").
			Reply(http.StatusOK).
			BodyString(running)
		expectMatchBatch(mockDB, 2)
		mockDB.ExpectQuery("UPDATE MATCHES SET is_live").
			WithArgs([]int32{1, 2}).
			WillReturnRows(pgxmock.NewRows([]string{"id", "is_live"}).AddRow(int32(1), true).AddRow(int32(2), true))

		st.Expect(t, client.GetLives(), nil)
		st.Expect(t, gock.IsDone(), true)
		st.Expect(t, mockDB.ExpectationsWereMet(), nil)
	})

	// A nil slice reaches Postgres as NULL, which is why this pins the empty
	// non-nil slice rather than just "the query ran".
	t.Run("Success - nothing running sends an empty list", func(t *testing.T) {
		client, mockDB := newLivesClient(t)
		gock.New(livesTestBaseURL).Get("/matches/running/").Reply(http.StatusOK).BodyString("[]")
		mockDB.ExpectQuery("UPDATE MATCHES SET is_live").
			WithArgs([]int32{}).
			WillReturnRows(pgxmock.NewRows([]string{"id", "is_live"}))

		st.Expect(t, client.GetLives(), nil)
		st.Expect(t, mockDB.ExpectationsWereMet(), nil)
	})

	t.Run("Error - non-200 leaves is_live untouched", func(t *testing.T) {
		client, mockDB := newLivesClient(t)
		gock.New(livesTestBaseURL).Get("/matches/running/").Reply(http.StatusForbidden)

		st.Reject(t, client.GetLives(), nil)
		st.Expect(t, mockDB.ExpectationsWereMet(), nil)
	})

	t.Run("Error - sync failure is returned", func(t *testing.T) {
		client, mockDB := newLivesClient(t)
		gock.New(livesTestBaseURL).Get("/matches/running/").Reply(http.StatusOK).BodyString("[]")
		mockDB.ExpectQuery("UPDATE MATCHES SET is_live").
			WithArgs([]int32{}).
			WillReturnError(io.ErrUnexpectedEOF)

		st.Reject(t, client.GetLives(), nil)
	})
}

// Every bulk fetcher must send sort and page, and setup must walk distinct
// pages instead of re-fetching the first one Pages times.
func TestBulkFetchersPaginate(t *testing.T) {
	fetchers := []struct {
		name     string
		endpoint string
		fetch    func(*PandaClient, bool) error
	}{
		{name: "leagues", endpoint: "/leagues/", fetch: (*PandaClient).GetLeagues},
		{name: "series", endpoint: "/series/", fetch: (*PandaClient).GetSeries},
		{name: "tournaments", endpoint: "/tournaments/", fetch: (*PandaClient).GetTournaments},
		{name: "teams", endpoint: "/teams/", fetch: (*PandaClient).GetTeams},
	}
	for _, fetcher := range fetchers {
		t.Run(fetcher.name+" refresh reads the first page", func(t *testing.T) {
			client, _ := newLivesClient(t)
			gock.New(livesTestBaseURL).
				Get(fetcher.endpoint).
				MatchParam("page", "1").
				MatchParam("sort", sortedBy).
				Reply(http.StatusOK).
				BodyString("[]")

			st.Expect(t, fetcher.fetch(client, false), nil)
			st.Expect(t, gock.IsDone(), true)
		})
		t.Run(fetcher.name+" setup walks every page once", func(t *testing.T) {
			client, _ := newLivesClient(t)
			for page := firstPage; page < firstPage+Pages; page++ {
				gock.New(livesTestBaseURL).
					Get(fetcher.endpoint).
					MatchParam("page", strconv.Itoa(page)+"$").
					MatchParam("sort", sortedBy).
					Reply(http.StatusOK).
					BodyString("[]")
			}

			st.Expect(t, fetcher.fetch(client, true), nil)
			st.Expect(t, gock.IsDone(), true)
		})
	}
}

func TestMakeRequestCountsConcurrentRequests(t *testing.T) {
	client, _ := newLivesClient(t)
	const requests = 20
	gock.New(livesTestBaseURL).Get("/videogames/").Times(requests).Reply(http.StatusOK).BodyString("[]")

	var wg sync.WaitGroup
	for range requests {
		wg.Go(func() {
			resp, err := client.MakeRequest([]string{"videogames"}, nil)
			if err == nil {
				_ = resp.Body.Close()
			}
		})
	}
	wg.Wait()

	st.Expect(t, client.Run.Load(), int64(requests))
}
