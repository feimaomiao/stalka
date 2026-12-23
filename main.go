package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"sync/atomic"
	"time"

	"github.com/feimaomiao/stalka/client"
	"github.com/feimaomiao/stalka/dbtypes"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"

	_ "embed"
)

//go:embed static/schema.sql
var schema string

const (
	// pollInterval is how often live and changed matches are read. It costs two
	// requests, out of Pandascore's 60 a minute and 1,000 an hour.
	pollInterval = time.Minute
	// requestTimeout bounds a whole request. Without it a server that accepts a
	// connection and never answers blocks its ticker forever, with no error.
	requestTimeout = 30 * time.Second
	hoursPerDay    = 24
	// The hourly and daily runs start offset from each other. One period is a
	// multiple of the other, so otherwise both would fire in the same minute and
	// share its 60 requests.
	reconcileTickerOffset = 2 * time.Minute
	dailyTickerOffset     = 7 * time.Minute
)

// DatabaseConnector is a struct that holds the database connection and the dbtypes.Queries object.
// It is used to interact with the database.
// @param Db - the database connection.
// @param DbConn - the queries object interacting with the database (sqlc).
type DatabaseConnector struct {
	DB     *pgxpool.Pool
	DBConn *dbtypes.Queries
}

// Init initializes the database connection and returns a DatabaseConnector.
// It reads the connection parameters from environment variables.
// @param ctx - the context to use for the database connection.
// @param log - the logger to use for logging.
// @returns a DatabaseConnector and an error if one occurred.
func Init(ctx context.Context, log *zap.SugaredLogger) (DatabaseConnector, error) {
	connStr := fmt.Sprintf("host=postgres port=5432 user=%s password=%s dbname=esports sslmode=disable",
		os.Getenv("postgres_user"),
		os.Getenv("postgres_password"))
	log.Info("Connecting to database")
	db, err := pgxpool.New(ctx, connStr)
	if err != nil {
		log.Error(err, "Failed to connect to database")
		return DatabaseConnector{}, err
	}
	// Ping the database to ensure the connection is established.
	err = db.Ping(context.Background())
	if err != nil {
		log.Error(err)
		return DatabaseConnector{}, err
	}
	log.Info("Connected to database, running migrations")
	_, err = db.Exec(ctx, schema)
	if err != nil {
		log.Error(err, "Failed to run migrations")
		return DatabaseConnector{}, err
	}
	log.Info("Migrations completed successfully")
	// Create a dbtypes.Queries object to interact with the database.
	dbConn := dbtypes.New(db)
	return DatabaseConnector{
		DB:     db,
		DBConn: dbConn,
	}, nil
}

// every runs fn each period, starting one period after offset. Runs never
// overlap each other: a tick that lands during a run is dropped.
func every(period, offset time.Duration, fn func()) {
	go func() {
		time.Sleep(offset)
		ticker := time.NewTicker(period)
		defer ticker.Stop()
		for range ticker.C {
			fn()
		}
	}()
}

// refresh reads what changed recently in the slow-moving entities, and the whole
// match window. One failed step doesn't stop the rest.
func refresh(panda *client.PandaClient) error {
	steps := []func() error{
		panda.UpdateGames,
		func() error { return panda.GetLeagues(false) },
		func() error { return panda.GetSeries(false) },
		func() error { return panda.GetTeams(false) },
		func() error { return panda.GetTournaments(false) },
		func() error { return panda.GetMatches(false) },
	}
	var errs []error
	for _, step := range steps {
		if err := step(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func main() {
	ctx := context.Background()
	config := zap.NewProductionConfig()
	config.Level = zap.NewAtomicLevelAt(zap.InfoLevel)
	config.OutputPaths = []string{"stdout"}
	config.ErrorOutputPaths = []string{"stdout"}
	logger, _ := config.Build()
	sugar := logger.Sugar()
	database, err := Init(ctx, sugar)
	if err != nil {
		sugar.Fatal(err)
	}
	defer database.DB.Close()

	// Initialize the PandaClient with the database connector and logger.
	// The PandaClient will be used to make requests to the Pandascore API.
	client := client.PandaClient{
		BaseURL:     "https://api.pandascore.co/",
		Pandasecret: os.Getenv("pandascore_secret"),
		Logger:      sugar,
		HTTPClient:  &http.Client{Timeout: requestTimeout},
		DBConnector: database.DBConn,
		DB:          database.DB,
		Run:         atomic.Int64{},
		Ctx:         ctx,
	}
	// Failures past this point are logged, not fatal: a restart would repeat the
	// same requests and fix nothing, while the tickers keep data moving.
	needsSetup := !client.ResumeChanges()
	sync := func() {
		var syncErr error
		if needsSetup {
			sugar.Info("Running the full setup")
			syncErr = client.Startup()
			needsSetup = syncErr != nil
		} else {
			sugar.Info("Running the daily refresh")
			syncErr = refresh(&client)
		}
		if syncErr != nil {
			sugar.Errorf("Refresh incomplete, the next daily run will repeat it: %v", syncErr)
		}
		sugar.Infof("Done with refresh, made %d requests so far", client.Run.Load())
	}
	poll := func() {
		if liveErr := client.GetLives(); liveErr != nil {
			sugar.Error(liveErr)
		}
		if changeErr := client.GetChangedMatches(); changeErr != nil {
			sugar.Error(changeErr)
		}
	}
	// On an empty database the poll would fetch every tournament one by one, so
	// there the setup goes first. Otherwise nothing should hold up live matches.
	if !needsSetup {
		poll()
	}
	sync()
	every(pollInterval, 0, poll)
	every(time.Hour, reconcileTickerOffset, func() {
		if reconcileErr := client.ReconcileMatches(); reconcileErr != nil {
			sugar.Error(reconcileErr)
		}
		sugar.Infof("Done with reconcile, made %d requests so far", client.Run.Load())
	})
	every(hoursPerDay*time.Hour, dailyTickerOffset, sync)
	for {
		time.Sleep(time.Hour)
	}
}
