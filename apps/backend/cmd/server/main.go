package main

import (
	"context"
	"log"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"moodle-theme-shop-backend/internal/accounts"
	"moodle-theme-shop-backend/internal/server"
	"moodle-theme-shop-backend/internal/telemetry"
	"moodle-theme-shop-backend/internal/themes"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	config, err := server.LoadConfig()
	if err != nil {
		return err
	}
	signals, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(signals, 35*time.Second)
	defer cancel()

	db, DBerr := themes.RoachDb(ctx)
	if DBerr != nil {
		return DBerr
	}

	store := themes.NewCockroachStore(db)

	production := os.Getenv("SHOP_PROFILE") == "production"
	accountService, err := accounts.New(db, os.Getenv("SHOP_PUBLIC_ORIGIN"), production, os.Getenv("SHOP_LOCAL_REGISTRATION") == "true")
	if err != nil {
		db.Close()
		return err
	}
	if err := accountService.ConfigureRecoveryMail(signals, os.Getenv("SHOP_RECOVERY_SMTP_ADDR"),
		os.Getenv("SHOP_RECOVERY_SMTP_FROM"), os.Getenv("SHOP_RECOVERY_SMTP_USERNAME"), os.Getenv("SHOP_RECOVERY_SMTP_PASSWORD")); err != nil {
		db.Close()
		return err
	}
	if err := accountService.ConfigureAbuse(); err != nil {
		db.Close()
		return err
	}
	if err := accountService.ConfigurePublicCommunity(os.Getenv("SHOP_APPROVED_AGREEMENT")); err != nil {
		db.Close()
		return err
	}
	accountService.UseRecoveryProxyMode(os.Getenv("SHOP_RECOVERY_BEHIND_PROXY") == "true")
	router := accountService.Handler(themes.NewRouter(store))

	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	slog.SetDefault(logger)
	t := telemetry.New(db, logger)
	s := server.New(config, wrapRouter(router), t.CheckReady(func(ctx context.Context) error {
		if err := store.CheckReady(ctx); err != nil {
			return err
		}
		return accountService.CheckReady(ctx)
	}))
	s.HTTP.Handler = t.Wrap(s.HTTP.Handler, !production)
	metricsAddr := os.Getenv("METRICS_ADDR")
	if metricsAddr == "" || production {
		metricsAddr = "127.0.0.1:9090"
	}
	ml, err := net.Listen("tcp", metricsAddr)
	if err != nil {
		db.Close()
		return err
	}
	metrics := &http.Server{Handler: t.Handler(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 10 * time.Second, IdleTimeout: 30 * time.Second}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if metrics.Shutdown(ctx) != nil {
			metrics.Close()
		}
		ml.Close()
	}()
	runCtx, stopRun := context.WithCancel(signals)
	defer stopRun()
	metricsErr := make(chan error, 1)
	go func() { err := metrics.Serve(ml); metricsErr <- err; stopRun() }()
	listener, err := net.Listen("tcp", s.HTTP.Addr)
	if err != nil {
		db.Close()
		return err
	}
	log.Printf("listening on %s", listener.Addr())
	err = s.Run(runCtx, listener, db.Close)
	select {
	case e := <-metricsErr:
		if e != http.ErrServerClosed {
			return e
		}
	default:
	}
	return err
}
