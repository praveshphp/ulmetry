// Package alert evaluates alert rules every 30 s and sends notifications
// when an alert fires, repeats or resolves.
package alert

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/mail"
	"net/url"
	"strings"

	"github.com/praveshphp/ulmetry/internal/secrets"
)

// ChannelConfig holds the settings of every channel kind; only the fields
// of the channel's kind are used. It is stored encrypted.
type ChannelConfig struct {
	BotToken   string   `json:"bot_token,omitempty"`   // telegram
	ChatID     string   `json:"chat_id,omitempty"`     // telegram
	To         []string `json:"to,omitempty"`          // email
	WebhookURL string   `json:"webhook_url,omitempty"` // slack, discord
	URL        string   `json:"url,omitempty"`         // webhook
	Secret     string   `json:"secret,omitempty"`      // webhook HMAC key
}

// Channel kinds.
var ChannelKinds = []string{"telegram", "email", "slack", "discord", "webhook"}

// ErrInvalid wraps validation errors (shown to the user as 400).
var ErrInvalid = errors.New("invalid")

func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, a...))
}

// Validate checks the fields required by kind and fills defaults (a new
// webhook gets a random signing secret).
func (c *ChannelConfig) Validate(kind string) error {
	switch kind {
	case "telegram":
		if c.BotToken == "" || c.ChatID == "" {
			return invalid("telegram needs bot_token and chat_id")
		}
	case "email":
		if len(c.To) == 0 || len(c.To) > 20 {
			return invalid("email needs 1–20 recipients")
		}
		for _, a := range c.To {
			if _, err := mail.ParseAddress(a); err != nil {
				return invalid("bad email address %q", a)
			}
		}
	case "slack", "discord":
		if err := checkURL(c.WebhookURL); err != nil {
			return err
		}
	case "webhook":
		if err := checkURL(c.URL); err != nil {
			return err
		}
		if c.Secret == "" {
			b := make([]byte, 24)
			rand.Read(b)
			c.Secret = hex.EncodeToString(b)
		}
	default:
		return invalid("unknown channel kind %q", kind)
	}
	return nil
}

func checkURL(s string) error {
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return invalid("a valid http(s) URL is required")
	}
	return nil
}

// Seal encrypts the config for storage.
func (c ChannelConfig) Seal(box *secrets.Box) ([]byte, error) {
	b, err := json.Marshal(c)
	if err != nil {
		return nil, err
	}
	return box.Seal(b), nil
}

// OpenConfig decrypts a stored config.
func OpenConfig(box *secrets.Box, sealed []byte) (ChannelConfig, error) {
	var c ChannelConfig
	b, err := box.Open(sealed)
	if err != nil {
		return c, err
	}
	err = json.Unmarshal(b, &c)
	return c, err
}

// Redacted returns a copy safe to show in the UI: secret values are cut to
// a recognisable hint ("…abcd"). The webhook secret is shown in full: the
// owner needs it to verify signatures.
func (c ChannelConfig) Redacted() ChannelConfig {
	c.BotToken = hint(c.BotToken)
	c.WebhookURL = hint(c.WebhookURL)
	c.URL = hint(c.URL)
	return c
}

func hint(s string) string {
	if s == "" {
		return ""
	}
	if len(s) <= 8 {
		return "…"
	}
	return "…" + s[len(s)-4:]
}

// MergeSecrets keeps the stored secret for every field the user left as
// its redacted hint (or empty) when editing a channel.
func (c *ChannelConfig) MergeSecrets(old ChannelConfig) {
	keep := func(newV *string, oldV string) {
		if *newV == "" || strings.HasPrefix(*newV, "…") {
			*newV = oldV
		}
	}
	keep(&c.BotToken, old.BotToken)
	keep(&c.WebhookURL, old.WebhookURL)
	keep(&c.URL, old.URL)
	if c.Secret == "" {
		c.Secret = old.Secret
	}
}
