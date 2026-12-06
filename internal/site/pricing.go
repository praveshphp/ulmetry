package site

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/praveshphp/ulmetry/internal/license"
	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
)

// Pricing is the pricing page's view of the plans.
type Pricing struct {
	Plans []PlanView
	// Estimator is true when at least one paid plan has usage prices, so
	// the "estimate your bill" form is worth showing.
	Estimator bool
}

// PlanView is one plan card.
type PlanView struct {
	ID        int64
	Name      string
	Kind      string // "trial", "free" or "paid"
	Headline  string // "$19" or "Free"
	Per       string // "per month", "for 30 days"
	Lines     []string
	Retention string
	// Raw prices in cents for the estimator script (data-* attributes).
	Monthly, PerHost, PerLogGB, PerMillionSpans int64
	IncHosts, IncLogGB, IncMillionSpans         int
	Symbol                                      string
}

// pricing builds the cards: the default plan (trial or free) first, then
// paid plans, cheapest first as listed. Other plans (free plans that aren't
// the default, kept for special cases) are not advertised; this matches what
// owners can pick under Settings → Billing.
func (s *Site) pricing(plans []sqlstore.Plan) *Pricing {
	p := &Pricing{Plans: []PlanView{}}
	for _, pl := range plans {
		if pl.Default && !pl.Paid() {
			p.Plans = append([]PlanView{s.planView(pl)}, p.Plans...)
		} else if pl.Paid() {
			v := s.planView(pl)
			p.Plans = append(p.Plans, v)
			if pl.PricePerHost > 0 || pl.PricePerLogGB > 0 || pl.PricePerMillionSpans > 0 {
				p.Estimator = true
			}
		}
	}
	return p
}

func (s *Site) planView(pl sqlstore.Plan) PlanView {
	sym := symbol(pl.Currency)
	v := PlanView{ID: pl.ID, Name: pl.Name, Symbol: sym,
		Monthly: pl.PriceMonthly, PerHost: pl.PricePerHost, PerLogGB: pl.PricePerLogGB, PerMillionSpans: pl.PricePerMillionSpans,
		IncHosts: pl.IncludedHosts, IncLogGB: pl.IncludedLogGB, IncMillionSpans: pl.IncludedMillionSpans}
	switch {
	case pl.Paid():
		v.Kind = "paid"
		v.Headline = money(sym, pl.PriceMonthly)
		v.Per = "per month"
		if pl.PriceMonthly == 0 {
			v.Headline, v.Per = "Pay as you go", ""
		}
		v.Lines = paidLines(sym, pl)
	case pl.TrialDays > 0:
		v.Kind = "trial"
		v.Headline = "Free"
		v.Per = fmt.Sprintf("for %d days", pl.TrialDays)
		v.Lines = limitLines(pl)
	default:
		v.Kind = "free"
		v.Headline = "Free"
		v.Per = "no card needed"
		v.Lines = limitLines(pl)
	}
	v.Retention = s.retention(pl)
	return v
}

// paidLines: what the monthly fee includes and what more costs. Limits a
// paid plan sets (rare) are listed too.
func paidLines(sym string, pl sqlstore.Plan) []string {
	var out []string
	unit := func(price int64, inc int, one, many, per string) {
		switch {
		case price > 0 && inc > 0:
			out = append(out, fmt.Sprintf("%d %s included, then %s per %s", inc, plural(inc, one, many), money(sym, price), per))
		case price > 0:
			out = append(out, fmt.Sprintf("%s per %s", money(sym, price), per))
		}
	}
	unit(pl.PricePerHost, pl.IncludedHosts, "host", "hosts", "host")
	unit(pl.PricePerLogGB, pl.IncludedLogGB, "GB of logs", "GB of logs", "GB")
	unit(pl.PricePerMillionSpans, pl.IncludedMillionSpans, "million trace spans", "million trace spans", "million spans")
	if pl.MaxHosts > 0 && pl.PricePerHost == 0 {
		out = append(out, fmt.Sprintf("Up to %d %s", pl.MaxHosts, plural(pl.MaxHosts, "host", "hosts")))
	}
	if pl.MaxChecks > 0 {
		out = append(out, fmt.Sprintf("%d uptime checks", pl.MaxChecks))
	} else {
		out = append(out, "Unlimited uptime checks")
	}
	if pl.MinCheckSeconds > 0 {
		out = append(out, "Checks as often as every "+seconds(pl.MinCheckSeconds))
	}
	return out
}

// limitLines: the limits of a free or trial plan.
func limitLines(pl sqlstore.Plan) []string {
	var out []string
	if pl.MaxHosts > 0 {
		out = append(out, fmt.Sprintf("%d %s", pl.MaxHosts, plural(pl.MaxHosts, "host", "hosts")))
	} else {
		out = append(out, "Unlimited hosts")
	}
	if pl.LogBytesPerDay > 0 {
		out = append(out, bytesPerDay(pl.LogBytesPerDay)+" of logs a day")
	}
	if pl.SpansPerDay > 0 {
		out = append(out, count(pl.SpansPerDay)+" trace spans a day")
	}
	if pl.MaxChecks > 0 {
		out = append(out, fmt.Sprintf("%d uptime %s", pl.MaxChecks, plural(pl.MaxChecks, "check", "checks")))
	}
	if pl.MinCheckSeconds > 0 {
		out = append(out, "Checks every "+seconds(pl.MinCheckSeconds)+" or slower")
	}
	return out
}

// retention: "Metrics 7 days, logs 1 day, traces 1 day". Zero in a plan
// means the server's maximum.
func (s *Site) retention(pl sqlstore.Plan) string {
	pick := func(plan, server int) int {
		if plan > 0 && (server == 0 || plan < server) {
			return plan
		}
		return server
	}
	m, l, t := pick(pl.MetricDays, s.opt.MetricDays), pick(pl.LogDays, s.opt.LogDays), pick(pl.TraceDays, s.opt.TraceDays)
	if m == 0 && l == 0 && t == 0 {
		return ""
	}
	return fmt.Sprintf("Keeps metrics %s, logs %s, traces %s", days(m), days(l), days(t))
}

func days(n int) string {
	switch {
	case n == 0:
		return "as long as the server allows"
	case n%365 == 0:
		return plural(n/365, "1 year", strconv.Itoa(n/365)+" years")
	default:
		return plural(n, "1 day", strconv.Itoa(n)+" days")
	}
}

// money formats cents: 1900 → "$19", 50 → "$0.50".
func money(sym string, cents int64) string {
	if cents%100 == 0 {
		return sym + strconv.FormatInt(cents/100, 10)
	}
	return fmt.Sprintf("%s%d.%02d", sym, cents/100, cents%100)
}

// symbol maps an ISO currency code to its sign; other currencies show the
// code ("CHF 19").
func symbol(currency string) string {
	switch strings.ToLower(currency) {
	case "", "usd":
		return "$"
	case "eur":
		return "€"
	case "gbp":
		return "£"
	case "inr":
		return "₹"
	default:
		return strings.ToUpper(currency) + " "
	}
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func seconds(n int) string {
	if n%60 == 0 {
		return plural(n/60, "minute", strconv.Itoa(n/60)+" minutes")
	}
	return strconv.Itoa(n) + " seconds"
}

// bytesPerDay: 100000000 → "100 MB", 5e9 → "5 GB" (decimal units, as the
// Admin page enters them).
func bytesPerDay(b int64) string {
	switch {
	case b >= 1e9 && b%1e9 == 0:
		return strconv.FormatInt(b/1e9, 10) + " GB"
	case b >= 1e9:
		return strconv.FormatFloat(float64(b)/1e9, 'f', 1, 64) + " GB"
	default:
		return strconv.FormatInt(b/1e6, 10) + " MB"
	}
}

// count: 100000 → "100,000".
func count(n int64) string {
	s := strconv.FormatInt(n, 10)
	var b strings.Builder
	for i, c := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	return b.String()
}

// SelfHostView is the self-hosted licence offer for the pages.
type SelfHostView struct {
	FreeHosts int    // hosts free with a free key (0 = none)
	Monthly   string // price per host per month ("" = not sold monthly)
	Yearly    string // price per host per year ("" = not sold yearly)
}

// Paid reports whether licences can be bought.
func (v SelfHostView) Paid() bool { return v.Monthly != "" || v.Yearly != "" }

func selfHostView(o license.Offer) *SelfHostView {
	v := &SelfHostView{}
	if o.FreeEnabled {
		v.FreeHosts = o.FreeHosts
	}
	sym := symbol(o.Currency)
	if o.PriceMonthly > 0 {
		v.Monthly = money(sym, o.PriceMonthly)
	}
	if o.PriceYearly > 0 {
		v.Yearly = money(sym, o.PriceYearly)
	}
	return v
}

// cachedOffer is the offer read with the plans (see cachedPlans).
func (s *Site) cachedOffer() *license.Offer {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.offer
}
