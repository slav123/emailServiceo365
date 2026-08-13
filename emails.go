package main

import (
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	graphmail "github.com/CoreAdvisory/core-go-graphmail"
)

// Attachment is a file supplied by the caller. Content is base64.
type Attachment struct {
	FileName    string `json:"fileName"`
	Content     string `json:"content"`
	ContentType string `json:"contentType"`
	Inline      bool   `json:"inline"`
}

// EmailBody is the POST /send request. The shape matches emailService exactly,
// so callers switch by changing the URL.
type EmailBody struct {
	MessageId   string       `json:"messageId,omitempty"`
	From        string       `json:"from"`
	To          []string     `json:"to"`
	CC          []string     `json:"cc,omitempty"`
	BCC         []string     `json:"bcc,omitempty"`
	Subject     string       `json:"subject"`
	Body        string       `json:"body"`
	Attachments []Attachment `json:"attachments,omitempty"`
}

var (
	ErrNoSender      = errors.New("from is required")
	ErrNoRecipients  = errors.New("at least one recipient is required")
	ErrBadAttachment = errors.New("attachment content is not valid base64")
	ErrTooLarge      = errors.New("attachments exceed the size limit")
)

// validate checks the request before any Graph call is made.
func (b EmailBody) validate() error {
	if _, addr := parseEmail(b.From); addr == "" {
		return ErrNoSender
	}
	if countAddresses(b.To)+countAddresses(b.CC)+countAddresses(b.BCC) == 0 {
		return ErrNoRecipients
	}
	return nil
}

// decodeAttachments converts the base64 payloads into library attachments,
// rejecting the request if the decoded total exceeds maxBytes. Graph caps the
// whole request at 4 MB, and base64 inflates the body by a third.
func (b EmailBody) decodeAttachments(maxBytes int) ([]graphmail.Attachment, error) {
	if len(b.Attachments) == 0 {
		return nil, nil
	}

	out := make([]graphmail.Attachment, 0, len(b.Attachments))
	total := 0
	for _, a := range b.Attachments {
		content, err := base64.StdEncoding.DecodeString(a.Content)
		if err != nil {
			return nil, fmt.Errorf("%w: %s", ErrBadAttachment, a.FileName)
		}
		total += len(content)
		if total > maxBytes {
			return nil, fmt.Errorf("%w: %s pushes total over %d bytes", ErrTooLarge, a.FileName, maxBytes)
		}
		out = append(out, graphmail.Attachment{
			Name:        a.FileName,
			ContentType: a.ContentType,
			Content:     content,
			Inline:      a.Inline,
			// ContentID is left empty: the library defaults it to Name for
			// inline parts, matching the cid: values go-simple-mail produced.
		})
	}
	return out, nil
}

func countAddresses(entries []string) int {
	n := 0
	for _, e := range entries {
		if strings.TrimSpace(e) != "" {
			n++
		}
	}
	return n
}
