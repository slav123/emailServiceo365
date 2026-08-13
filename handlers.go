package main

import (
	"context"
	"errors"
	"fmt"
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
//
// The request body is capped at twice MaxAttachmentBytes: base64 inflates the
// payload by roughly a third and the JSON envelope adds the rest, so double the
// decoded attachment budget accommodates any request the send path would
// accept, while keeping an arbitrarily large body from being read into memory.
func sendEmailHandler(cfg *Config, s sender) gin.HandlerFunc {
	maxBodyBytes := int64(cfg.MaxAttachmentBytes) * 2

	return func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxBodyBytes)

		var body EmailBody
		// ShouldBindJSON, not BindJSON: BindJSON aborts with a 400 and commits
		// the header itself, which would fight MaxBytesReader's 413.
		if err := c.ShouldBindJSON(&body); err != nil {
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": fmt.Sprintf("request body exceeds %d bytes", maxBodyBytes)})
				return
			}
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
		// Gin unescapes path params, so %27 arrives here as a quote. This
		// address is interpolated straight into Graph's unescaped OData user
		// filter, so reject anything that is not a plain mailbox address
		// before it gets there.
		if !validAddress(email) {
			c.JSON(statusForError(ErrInvalidAddress), gin.H{"error": ErrInvalidAddress.Error()})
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
	case errors.Is(err, ErrNoSender), errors.Is(err, ErrNoRecipients), errors.Is(err, ErrBadAttachment), errors.Is(err, ErrInvalidAddress):
		return http.StatusBadRequest
	case errors.Is(err, ErrTooLarge):
		return http.StatusRequestEntityTooLarge
	case errors.Is(err, graphmail.ErrUserNotFound):
		return http.StatusNotFound
	default:
		return http.StatusInternalServerError
	}
}
