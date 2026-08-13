package main

import (
	"crypto/rand"
	"fmt"
	"net/mail"
	"strings"
)

// parseEmail splits "Name <addr@example.com>" into its display name and
// address. A bare address yields an empty name. Surrounding double quotes are
// stripped from the name because Graph carries it as a separate field.
//
// This deliberately mirrors core-go-graphmail's unexported parseAddress, so
// that what this service resolves and what the library puts on the recipient
// objects agree. If the library's parsing changes, this must be kept in step.
func parseEmail(srcEmail string) (name string, email string) {
	s := strings.TrimSpace(srcEmail)
	open := strings.LastIndex(s, "<")
	closing := strings.LastIndex(s, ">")
	if open == -1 || closing == -1 || closing < open {
		return "", s
	}
	name = strings.Trim(strings.TrimSpace(s[:open]), `"`)
	return name, strings.TrimSpace(s[open+1 : closing])
}

// validAddress reports whether s is a usable mailbox address. The single-quote
// rejection matters: Graph's user filter is built as mail eq '<addr>' with no
// escaping, so a quote would let a caller alter the query.
func validAddress(s string) bool {
	if s == "" || strings.ContainsAny(s, "'\"\\") {
		return false
	}
	addr, err := mail.ParseAddress(s)
	if err != nil {
		return false
	}
	return addr.Address == s
}

// generateMessageID creates a random, globally unique RFC 2822 Message-ID,
// using the domain of the supplied address.
func generateMessageID(email string) string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		// crypto/rand does not fail on any supported platform.
		panic(fmt.Sprintf("generate message id: %v", err))
	}

	if strings.Contains(email, "@") {
		domain := strings.Split(email, "@")[1]
		return fmt.Sprintf("<%x@%s>", b, domain)
	}
	return fmt.Sprintf("<%x@localhost>", b)
}
