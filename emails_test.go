package main

import (
	"errors"
	"testing"
)

func TestValidate(t *testing.T) {
	cases := []struct {
		name string
		body EmailBody
		want error
	}{
		{
			name: "ok with only to",
			body: EmailBody{From: "a@example.com", To: []string{"b@example.com"}},
		},
		{
			name: "ok with only bcc",
			body: EmailBody{From: "a@example.com", BCC: []string{"b@example.com"}},
		},
		{
			name: "missing from",
			body: EmailBody{To: []string{"b@example.com"}},
			want: ErrNoSender,
		},
		{
			name: "from with no address",
			body: EmailBody{From: "   ", To: []string{"b@example.com"}},
			want: ErrNoSender,
		},
		{
			// emailService returned 200 here because the BCC-to-self recipient
			// was enough for SMTP. Graph has nothing to send to.
			name: "no recipients at all",
			body: EmailBody{From: "a@example.com", To: []string{}},
			want: ErrNoRecipients,
		},
		{
			name: "recipients present but blank",
			body: EmailBody{From: "a@example.com", To: []string{"", "  "}},
			want: ErrNoRecipients,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := c.body.validate()
			if c.want == nil {
				if err != nil {
					t.Fatalf("validate() = %v, want nil", err)
				}
				return
			}
			if !errors.Is(err, c.want) {
				t.Fatalf("validate() = %v, want %v", err, c.want)
			}
		})
	}
}

func TestDecodeAttachments(t *testing.T) {
	body := EmailBody{Attachments: []Attachment{
		{FileName: "a.txt", Content: "SGVsbG8gd29ybGQ=", ContentType: "text/plain", Inline: false},
		{FileName: "b.png", Content: "SGVsbG8gd29ybGQ=", ContentType: "image/png", Inline: true},
	}}

	out, err := body.decodeAttachments(1024)
	if err != nil {
		t.Fatalf("decodeAttachments: %v", err)
	}
	if len(out) != 2 {
		t.Fatalf("got %d attachments, want 2", len(out))
	}
	if string(out[0].Content) != "Hello world" {
		t.Errorf("content = %q, want decoded bytes", out[0].Content)
	}
	if out[0].Name != "a.txt" || out[0].ContentType != "text/plain" || out[0].Inline {
		t.Errorf("unexpected first attachment: %+v", out[0])
	}
	if !out[1].Inline {
		t.Error("second attachment should be inline")
	}
}

func TestDecodeAttachmentsRejectsBadBase64(t *testing.T) {
	body := EmailBody{Attachments: []Attachment{{FileName: "a.txt", Content: "!!!not base64!!!"}}}

	if _, err := body.decodeAttachments(1024); !errors.Is(err, ErrBadAttachment) {
		t.Errorf("decodeAttachments() = %v, want ErrBadAttachment", err)
	}
}

func TestDecodeAttachmentsEnforcesTotalSize(t *testing.T) {
	// Two attachments of 11 decoded bytes each, against a 15-byte limit.
	body := EmailBody{Attachments: []Attachment{
		{FileName: "a.txt", Content: "SGVsbG8gd29ybGQ="},
		{FileName: "b.txt", Content: "SGVsbG8gd29ybGQ="},
	}}

	if _, err := body.decodeAttachments(15); !errors.Is(err, ErrTooLarge) {
		t.Errorf("decodeAttachments() = %v, want ErrTooLarge", err)
	}
	if _, err := body.decodeAttachments(22); err != nil {
		t.Errorf("decodeAttachments() = %v, want nil at exactly the limit", err)
	}
}

func TestDecodeAttachmentsNone(t *testing.T) {
	out, err := EmailBody{}.decodeAttachments(1024)
	if err != nil {
		t.Fatalf("decodeAttachments: %v", err)
	}
	if len(out) != 0 {
		t.Errorf("got %d attachments, want 0", len(out))
	}
}
