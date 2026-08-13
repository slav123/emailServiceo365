package main

import (
	"strings"
	"testing"
)

func TestParseEmail(t *testing.T) {
	name, email := parseEmail("John Doe <john.doe@example.com>")

	if name != "John Doe" {
		t.Errorf("Expected name to be 'John Doe', got '%s'", name)
	}

	if email != "john.doe@example.com" {
		t.Errorf("Expected email to be 'john.doe@example.com', got '%s'", email)
	}

	_, email = parseEmail("john.doe@example.com")

	if email != "john.doe@example.com" {
		t.Errorf("Expected email to be 'john.doe@example.com', got '%s'", email)
	}
}

func TestGenerateMessageID(t *testing.T) {
	email := "test@example.com"
	messageID := generateMessageID(email)

	if !strings.Contains(messageID, "@") {
		t.Errorf("Expected message ID to contain '@', got '%s'", messageID)
	}

	if !strings.Contains(messageID, "example.com") {
		t.Errorf("Expected message ID to contain 'example.com', got '%s'", messageID)
	}

	email = "test"
	messageID = generateMessageID(email)

	if !strings.Contains(messageID, "@localhost") {
		t.Errorf("Expected message ID to contain '@localhost', got '%s'", messageID)
	}
}

func TestParseEmailStripsQuotesAndSpace(t *testing.T) {
	name, email := parseEmail(`  "Someone Else" <else@example.com>  `)

	if name != "Someone Else" {
		t.Errorf("Expected name to be 'Someone Else', got '%s'", name)
	}
	if email != "else@example.com" {
		t.Errorf("Expected email to be 'else@example.com', got '%s'", email)
	}
}

func TestValidAddress(t *testing.T) {
	cases := []struct {
		in   string
		want bool
	}{
		{"a@example.com", true},
		{"john.doe@example.com", true},
		{"", false},
		{"not-an-address", false},
		// A quote would let a caller alter Graph's unescaped OData filter.
		{"o'brien@example.com", false},
		{`a" or startswith(mail,"ceo`, false},
		{`a\@example.com`, false},
		{"a' or startswith(mail,'ceo", false},
		// Only the bare address reaches the filter, so the display-name form
		// must not pass — callers of /check send a bare address.
		{"Bob <bob@x.com>", false},
		{"   ", false},
	}

	for _, c := range cases {
		if got := validAddress(c.in); got != c.want {
			t.Errorf("validAddress(%q) = %v, want %v", c.in, got, c.want)
		}
	}
}

func TestGenerateMessageIDIsUnique(t *testing.T) {
	if generateMessageID("a@example.com") == generateMessageID("a@example.com") {
		t.Error("Expected two calls to produce different message IDs")
	}
}
