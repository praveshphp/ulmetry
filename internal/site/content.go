package site

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// SettingKey is the server setting (settings table) that holds the
// website's Content as JSON. The super-admin edits it in Admin → Website.
const SettingKey = "site_content"

// Focus values: who the home page speaks to. Every page and feature stays
// available whatever the focus; it only changes the home page's headline
// and which pages are put forward.
const (
	FocusGeneral  = "general"
	FocusAgencies = "agencies"
)

// Content is what the super-admin controls on the public website.
type Content struct {
	Focus    string `json:"focus"`    // FocusGeneral or FocusAgencies
	Headline string `json:"headline"` // home page headline; "" = the focus's default
	Subhead  string `json:"subhead"`  // the text under it; "" = the focus's default
	// Products are the product pages in the menu and the home page tour,
	// in order. Pages left out stay online and in the footer.
	Products []string `json:"products"`
	Agencies bool     `json:"agencies"` // the /for-agencies page is online
	// Compare lists the comparison pages that are online (keys of
	// comparisons: "datadog", "uptimerobot", "new-relic").
	Compare []string `json:"compare"`
	// DemoOrg is the organisation visitors see read-only at /demo
	// (0 = no demo).
	DemoOrg int64 `json:"demo_org"`
}

// productKeys are the product pages, in their default order.
var productKeys = []string{"infrastructure", "logs", "apm", "uptime", "alerts"}

// productLink is a product page in the menu.
type productLink struct{ Key, Href, Title, Sub string }

var productLinks = map[string]productLink{
	"infrastructure": {"infrastructure", "/product/infrastructure", "Infrastructure", "Hosts and Docker containers"},
	"logs":           {"logs", "/product/logs", "Logs", "Search and live tail"},
	"apm":            {"apm", "/product/apm", "APM and traces", "Endpoints, errors, latency"},
	"uptime":         {"uptime", "/product/uptime", "Uptime and status pages", "Checks from several regions"},
	"alerts":         {"alerts", "/product/alerts", "Alerts", "Slack, Telegram, email and more"},
}

// DefaultContent is the website before the super-admin changes anything:
// the general focus, every product page, no optional pages, no demo.
func DefaultContent() Content {
	return Content{Focus: FocusGeneral, Products: slices.Clone(productKeys), Compare: []string{}}
}

// ParseContent reads the stored setting; "" or broken JSON gives the
// default, so a bad value can never take the website down.
func ParseContent(v string) Content {
	c := DefaultContent()
	if strings.TrimSpace(v) == "" {
		return c
	}
	if err := json.Unmarshal([]byte(v), &c); err != nil {
		return DefaultContent()
	}
	c.normalize()
	return c
}

// Validate checks what the super-admin entered and cleans it up (trims
// text, drops unknown or repeated keys). The error is shown in the form.
func (c *Content) Validate() error {
	c.Headline, c.Subhead = strings.TrimSpace(c.Headline), strings.TrimSpace(c.Subhead)
	if c.Focus != FocusGeneral && c.Focus != FocusAgencies {
		return fmt.Errorf("focus must be %q or %q", FocusGeneral, FocusAgencies)
	}
	if len(c.Headline) > 120 {
		return fmt.Errorf("the headline can be at most 120 characters")
	}
	if len(c.Subhead) > 400 {
		return fmt.Errorf("the text under the headline can be at most 400 characters")
	}
	for _, p := range c.Products {
		if _, ok := productLinks[p]; !ok {
			return fmt.Errorf("unknown product page %q", p)
		}
	}
	for _, k := range c.Compare {
		if _, ok := comparisons[k]; !ok {
			return fmt.Errorf("unknown comparison page %q", k)
		}
	}
	if c.DemoOrg < 0 {
		return fmt.Errorf("invalid demo organisation")
	}
	c.normalize()
	return nil
}

// normalize drops unknown and repeated keys, keeping the order given.
func (c *Content) normalize() {
	if c.Focus != FocusAgencies {
		c.Focus = FocusGeneral
	}
	c.Products = uniqueKnown(c.Products, func(k string) bool { _, ok := productLinks[k]; return ok })
	c.Compare = uniqueKnown(c.Compare, func(k string) bool { _, ok := comparisons[k]; return ok })
}

func uniqueKnown(in []string, known func(string) bool) []string {
	out := []string{} // never nil, so JSON shows [] rather than null
	for _, k := range in {
		if known(k) && !slices.Contains(out, k) {
			out = append(out, k)
		}
	}
	return out
}

// pageOn reports whether an optional page is online. Pages that aren't
// optional are always on.
func (c Content) pageOn(path string) bool {
	switch {
	case path == "/for-agencies":
		return c.Agencies
	case strings.HasPrefix(path, "/compare/"):
		return slices.Contains(c.Compare, strings.TrimPrefix(path, "/compare/"))
	}
	return true
}

// heroDefaults are each focus's home page headline and text.
var heroDefaults = map[string][2]string{
	FocusGeneral: {
		"See why your site is slow before your customers tell you.",
		"Ulmetry puts your servers’ metrics, logs, request traces and uptime on one fast screen. One small agent per Linux host, OpenTelemetry for your apps, and alerts to Slack, Telegram, Discord or email.",
	},
	FocusAgencies: {
		"Every client site and server on one screen.",
		"Uptime, certificate expiry, slow pages, PHP errors and server health for all the WordPress and PHP sites you look after. Alerts reach you before your clients notice, and each client can get a status page on their own domain.",
	},
}

// hero returns the headline and text to show.
func (c Content) hero() (string, string) {
	d := heroDefaults[c.Focus]
	h, s := c.Headline, c.Subhead
	if h == "" {
		h = d[0]
	}
	if s == "" {
		s = d[1]
	}
	return h, s
}
