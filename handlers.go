package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	graphmail "github.com/CoreAdvisory/core-go-graphmail"
	"github.com/gin-gonic/gin"
)

// sender is the send path as the HTTP layer sees it, so handlers can be tested
// without a tenant. *graphSender implements it.
type sender interface {
	Send(ctx context.Context, body EmailBody) (string, error)
	Check(ctx context.Context, email string) error
}

// sendEmailHandler sends an email as the mailbox named in "from".
func sendEmailHandler(s sender) gin.HandlerFunc {
	return func(c *gin.Context) {
		var body EmailBody
		if err := c.BindJSON(&body); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}

		messageID, err := s.Send(c.Request.Context(), body)
		if err != nil {
			slog.Error("send failed", "from", body.From, "err", err)
			c.JSON(statusForError(err), gin.H{"error": err.Error()})
			return
		}

		c.JSON(http.StatusOK, gin.H{"status": 1, "messageId": messageID})
	}
}

// checkEmailHandler reports whether the address resolves to a mailbox this app
// can see. It replaces emailService's SMTP credential check.
func checkEmailHandler(s sender) gin.HandlerFunc {
	return func(c *gin.Context) {
		email := c.Param("email")
		if email == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "email is required"})
			return
		}

		if err := s.Check(c.Request.Context(), email); err != nil {
			c.JSON(statusForError(err), gin.H{"error": err.Error()})
			return
		}

		c.JSON(http.StatusOK, gin.H{"status": 1, "message": "Email settings are correct"})
	}
}

// healthHandler is pure liveness. Credentials are proven once at startup with
// Ping, so this makes no Graph call.
func healthHandler() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"status": 1, "message": "got health"})
	}
}

// statusForError maps the send path's errors onto HTTP status codes.
func statusForError(err error) int {
	switch {
	case errors.Is(err, ErrNoSender), errors.Is(err, ErrNoRecipients), errors.Is(err, ErrBadAttachment):
		return http.StatusBadRequest
	case errors.Is(err, ErrTooLarge):
		return http.StatusRequestEntityTooLarge
	case errors.Is(err, graphmail.ErrUserNotFound):
		return http.StatusNotFound
	default:
		return http.StatusInternalServerError
	}
}
