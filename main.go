package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	graphmail "github.com/CoreAdvisory/core-go-graphmail"
	"github.com/gin-gonic/gin"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

var (
	Version string
	Build   string
)

func main() {
	fmt.Printf("Build: %s, Version: %s\n", Build, Version)

	if err := run(); err != nil {
		slog.Error("startup failed", "err", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}

	client, err := graphmail.NewClient(cfg.TenantID, cfg.ClientID, cfg.ClientSecret)
	if err != nil {
		return fmt.Errorf("build graph client: %w", err)
	}

	// Fail fast on bad credentials rather than on the first send. Bounded:
	// an AAD token endpoint that hangs rather than refusing would otherwise
	// leave the process never listening and never logging, so the operator
	// sees only silence while App Runner rolls the deploy back.
	slog.Info("verifying graph credentials", "tenant", cfg.TenantID)
	pingCtx, cancelPing := context.WithTimeout(context.Background(), 15*time.Second)
	err = client.Ping(pingCtx)
	cancelPing()
	if err != nil {
		return fmt.Errorf("verify graph credentials: %w", err)
	}
	slog.Info("graph credentials verified")

	svc := newGraphSender(client, client, cfg)

	router, err := newRouter(cfg, svc)
	if err != nil {
		return err
	}

	slog.Info("starting server",
		"port", cfg.Port,
		"tenant", cfg.TenantID,
		"authMode", authMode(cfg),
	)

	return serve(cfg, router)
}

// serve runs the HTTP server until SIGTERM or SIGINT, then drains in-flight
// requests before returning.
//
// The timeouts replace what router.Run leaves unset: without them idle
// connections are never reaped and a hung Graph call is unbounded. WriteTimeout
// is the largest because a single send is two Graph round-trips plus whatever
// Kiota's retry middleware adds on top.
//
// The graceful stop matters because App Runner sends SIGTERM on every deploy:
// a send killed between CreateDraft and SendDraft leaves an orphaned draft
// sitting in a real user's mailbox, and nothing cleans those up.
func serve(cfg *Config, handler http.Handler) error {
	srv := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		WriteTimeout:      120 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, 1)
	go func() {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
			return
		}
		errCh <- nil
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
	}

	slog.Info("shutdown signal received, draining in-flight requests")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("graceful shutdown: %w", err)
	}
	slog.Info("shutdown complete")

	// ListenAndServe returns ErrServerClosed once Shutdown is called; that is
	// the expected end of a clean stop, not a failure.
	return <-errCh
}

// newRouter builds the gin engine: trusted-proxy config, route registration,
// and the access-control gate. Split out from run so tests can exercise
// routing without a live Graph client.
func newRouter(cfg *Config, svc sender) (*gin.Engine, error) {
	router := gin.Default()
	router.ForwardedByClientIP = true
	if err := router.SetTrustedProxies(cfg.TrustedProxies); err != nil {
		return nil, fmt.Errorf("set trusted proxies: %w", err)
	}

	// Registered before accessControl: Gin snapshots the middleware chain at
	// registration time, so these three stay reachable without credentials.
	// App Runner's health probe cannot send an API key header.
	router.GET("/health", healthHandler())
	router.GET("/health/", healthHandler())
	router.GET("/metrics", gin.WrapH(promhttp.Handler()))

	router.Use(accessControl(cfg))

	router.POST("/send", sendEmailHandler(cfg, svc))
	router.GET("/check/:email", checkEmailHandler(svc))

	return router, nil
}

// authMode describes the active gate for the startup log, without leaking the
// key itself.
func authMode(cfg *Config) string {
	switch {
	case cfg.APIKey != "":
		return "api-key"
	case len(cfg.AllowedNets) > 0:
		return fmt.Sprintf("ip-allowlist(%d)", len(cfg.AllowedNets))
	default:
		return "open"
	}
}
