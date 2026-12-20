package main

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/niraev/go-ledger/internal/httpapi"
	"github.com/niraev/go-ledger/internal/metrics"
	"github.com/niraev/go-ledger/internal/postgres"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if err := run(log); err != nil {
		log.Error("stopped", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		return errors.New("DATABASE_URL is required")
	}
	db, err := sql.Open("postgres", dsn) // the driver is registered by internal/postgres
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(20)

	store := postgres.New(db)
	if err := store.Migrate(ctx); err != nil {
		return err
	}

	m := metrics.New()
	go m.WatchBooks(ctx, time.Minute, log, store.TrialBalance)

	// Metrics get their own port, so they are never public by accident.
	if addr := os.Getenv("METRICS_ADDR"); addr != "" {
		go func() {
			srv := &http.Server{Addr: addr, Handler: m.Handler(), ReadHeaderTimeout: 5 * time.Second}
			log.Error("metrics server", "err", srv.ListenAndServe())
		}()
	}

	srv := &http.Server{
		Addr:              ":8080",
		Handler:           m.Requests(httpapi.New(store, log)),
		ReadHeaderTimeout: 5 * time.Second,
	}
	failed := make(chan error, 1)
	go func() { failed <- srv.ListenAndServe() }()
	log.Info("listening", "addr", srv.Addr)

	select {
	case err := <-failed:
		return err
	case <-ctx.Done(): // let running requests finish
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return srv.Shutdown(shutdownCtx)
	}
}
