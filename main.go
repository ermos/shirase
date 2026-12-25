// Shirase is a self-hosted notification service made of bricks: email, SMS, chat, push.
package main

import (
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/ermos/shirase/internal/app"
	"github.com/ermos/shirase/internal/fakeaws"
	"github.com/ermos/shirase/internal/store"
	"github.com/ermos/shirase/web"
)

func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	retention, err := strconv.Atoi(env("RETENTION_DAYS", "90"))
	if err != nil || retention < 0 {
		return errors.New("RETENTION_DAYS must be a positive number of days, or 0 to keep emails forever")
	}

	demo := os.Getenv("DEMO") == "1"
	if demo {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return err
		}
		go func() { _ = http.Serve(l, fakeaws.New()) }()
		// Read by the AWS SDK: every call now goes to the fake.
		if err := os.Setenv("AWS_ENDPOINT_URL", "http://"+l.Addr().String()); err != nil {
			return err
		}
	}

	databaseURL := os.Getenv("DATABASE_URL")
	if databaseURL == "" {
		return errors.New("DATABASE_URL is not set, such as postgres://user:password@host:5432/shirase")
	}
	st, err := store.Open(ctx, databaseURL)
	if err != nil {
		return err
	}
	defer func() { _ = st.Close() }()

	a, err := app.New(st, app.Config{
		AdminUsername: env("ADMIN_USERNAME", "admin"),
		AdminPassword: os.Getenv("ADMIN_PASSWORD"),
		RetentionDays: retention,
		Demo:          demo,
	})
	if err != nil {
		return err
	}

	srv := &http.Server{
		Addr:              ":" + env("PORT", "8080"),
		Handler:           a.Handler(web.Handler()),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	serveErr := make(chan error, 1)
	go func() {
		serveErr <- srv.ListenAndServe()
		stop()
	}()
	log.Printf("Shirase is ready on http://localhost%s", srv.Addr)

	a.Run(ctx) // returns once ctx is done and in-flight sends are finished

	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdown)
	if err := <-serveErr; !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
