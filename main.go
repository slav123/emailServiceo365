package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"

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

	// Fail fast on bad credentials rather than on the first send.
	if err := client.Ping(context.Background()); err != nil {
		return fmt.Errorf("verify graph credentials: %w", err)
	}

	svc := newGraphSender(client, client, cfg)

	router := gin.Default()
	router.ForwardedByClientIP = true
	if err := router.SetTrustedProxies(cfg.TrustedProxies); err != nil {
		return fmt.Errorf("set trusted proxies: %w", err)
	}

	router.Use(accessControl(cfg))

	router.POST("/send", sendEmailHandler(svc))
	router.GET("/check/:email", checkEmailHandler(svc))
	router.GET("/health", healthHandler())
	router.GET("/health/", healthHandler())
	router.GET("/metrics", gin.WrapH(promhttp.Handler()))

	slog.Info("starting server",
		"port", cfg.Port,
		"tenant", cfg.TenantID,
		"authMode", authMode(cfg),
	)

	return router.Run(":" + cfg.Port)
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
