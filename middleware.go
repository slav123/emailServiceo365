package main

import (
	"crypto/subtle"
	"log/slog"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
)

// accessControl gates the service. An API key, when configured, is the only
// thing checked. Otherwise the caller's IP must match ALLOWED_SENDERS. With
// neither set the service is open, matching emailService.
//
// In IP mode the verdict depends on TRUSTED_PROXIES, since that decides
// whether ClientIP believes X-Forwarded-For.
func accessControl(cfg *Config) gin.HandlerFunc {
	return func(c *gin.Context) {
		switch {
		case cfg.APIKey != "":
			if !validKey(c, cfg.APIKey) {
				slog.Warn("rejected request with bad API key", "path", c.Request.URL.Path, "ip", c.ClientIP())
				c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
				return
			}
		case len(cfg.AllowedNets) > 0:
			if !cfg.ipAllowed(c.ClientIP()) {
				slog.Warn("rejected request from disallowed IP", "path", c.Request.URL.Path, "ip", c.ClientIP())
				c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "forbidden"})
				return
			}
		}
		c.Next()
	}
}

// validKey accepts the key as either X-API-Key or an Authorization bearer
// token, compared in constant time.
func validKey(c *gin.Context, want string) bool {
	got := c.GetHeader("X-API-Key")
	if got == "" {
		got = strings.TrimPrefix(c.GetHeader("Authorization"), "Bearer ")
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}
