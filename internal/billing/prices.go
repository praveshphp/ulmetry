package billing

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"strconv"

	"github.com/praveshphp/ulmetry/internal/store/sqlstore"
)

// Usage units sent to Stripe meters. Meters take whole numbers, so logs
// are counted in MiB and spans in thousands; prices are per unit with
// fractional cents.
const (
	mib           = 1 << 20
	spansPerUnit  = 1000
	mibPerGB      = 1024 // the dashboard's "GB" is a GiB, like the byte formatter
	unitsPerMSpan = 1_000_000 / spansPerUnit
)

// planPrices is what Ulmetry made in Stripe for a plan (stored as JSON in
// plans.stripe_prices). Each price remembers the amounts it was made for,
// so a plan change creates new prices only for what changed.
type planPrices struct {
	Product string     `json:"product,omitempty"`
	Flat    *priceInfo `json:"flat,omitempty"`
	Hosts   *priceInfo `json:"hosts,omitempty"`
	Logs    *priceInfo `json:"logs,omitempty"`
	Spans   *priceInfo `json:"spans,omitempty"`
}

type priceInfo struct {
	ID       string `json:"id"`
	Currency string `json:"currency"`
	Amount   int64  `json:"amount"`   // cents per month, per host, per GB or per million spans
	Included int    `json:"included"` // hosts, GB or million spans included
}

func (p *priceInfo) same(currency string, amount int64, included int) bool {
	return p != nil && p.Currency == currency && p.Amount == amount && p.Included == included
}

func parsePrices(s string) planPrices {
	var pp planPrices
	json.Unmarshal([]byte(s), &pp)
	return pp
}

// metered lists the usage prices of a plan (for Checkout).
func (pp planPrices) metered() []string {
	var out []string
	for _, p := range []*priceInfo{pp.Hosts, pp.Logs, pp.Spans} {
		if p != nil {
			out = append(out, p.ID)
		}
	}
	return out
}

// unitDecimal formats cents per unit with up to 12 decimals, the precision
// Stripe accepts in unit_amount_decimal.
func unitDecimal(centsPerBig int64, unitsPerBig int) string {
	return strconv.FormatFloat(float64(centsPerBig)/float64(unitsPerBig), 'f', 12, 64)
}

// meteredPrice builds a usage price: the first `free` units cost nothing
// ("graduated" tiers), the rest cost `decimal` cents each.
func meteredPrice(product, currency, meter string, free int64, decimal string) url.Values {
	f := url.Values{
		"product": {product}, "currency": {currency},
		"recurring[interval]": {"month"}, "recurring[usage_type]": {"metered"}, "recurring[meter]": {meter},
	}
	if free <= 0 {
		f.Set("billing_scheme", "per_unit")
		f.Set("unit_amount_decimal", decimal)
		return f
	}
	f.Set("billing_scheme", "tiered")
	f.Set("tiers_mode", "graduated")
	f.Set("tiers[0][up_to]", strconv.FormatInt(free, 10))
	f.Set("tiers[0][unit_amount]", "0")
	f.Set("tiers[1][up_to]", "inf")
	f.Set("tiers[1][unit_amount_decimal]", decimal)
	return f
}

// SyncPlan makes the Stripe product and prices for a paid plan, replacing
// (and archiving) only prices whose amounts changed. Subscriptions keep
// the prices they started with until they are renewed through Checkout.
func (s *Service) SyncPlan(ctx context.Context, p sqlstore.Plan) error {
	if !s.Enabled() || !p.Paid() {
		return nil
	}
	m, err := s.meters(ctx)
	if err != nil {
		return err
	}
	pp := parsePrices(p.StripePrices)
	if pp.Product == "" {
		if pp.Product, err = s.Client.CreateProduct(ctx, "Ulmetry "+p.Name, p.ID); err != nil {
			return err
		}
	}
	var archive []string
	// sync replaces one component: create when wanted and changed, drop
	// when no longer wanted.
	sync := func(cur **priceInfo, amount int64, included int, form func() url.Values) error {
		if amount <= 0 {
			if *cur != nil {
				archive = append(archive, (*cur).ID)
				*cur = nil
			}
			return nil
		}
		if (*cur).same(p.Currency, amount, included) {
			return nil
		}
		id, err := s.Client.CreatePrice(ctx, form())
		if err != nil {
			return err
		}
		if *cur != nil {
			archive = append(archive, (*cur).ID)
		}
		*cur = &priceInfo{ID: id, Currency: p.Currency, Amount: amount, Included: included}
		return nil
	}
	steps := []error{
		sync(&pp.Flat, p.PriceMonthly, 0, func() url.Values {
			return url.Values{"product": {pp.Product}, "currency": {p.Currency}, "unit_amount": {strconv.FormatInt(p.PriceMonthly, 10)},
				"recurring[interval]": {"month"}}
		}),
		sync(&pp.Hosts, p.PricePerHost, p.IncludedHosts, func() url.Values {
			return meteredPrice(pp.Product, p.Currency, m.Hosts.ID, int64(p.IncludedHosts), unitDecimal(p.PricePerHost, 1))
		}),
		sync(&pp.Logs, p.PricePerLogGB, p.IncludedLogGB, func() url.Values {
			return meteredPrice(pp.Product, p.Currency, m.LogMiB.ID, int64(p.IncludedLogGB)*mibPerGB, unitDecimal(p.PricePerLogGB, mibPerGB))
		}),
		sync(&pp.Spans, p.PricePerMillionSpans, p.IncludedMillionSpans, func() url.Values {
			return meteredPrice(pp.Product, p.Currency, m.SpansK.ID, int64(p.IncludedMillionSpans)*unitsPerMSpan, unitDecimal(p.PricePerMillionSpans, unitsPerMSpan))
		}),
	}
	// Save what was made even if a later step failed, so nothing is made twice.
	raw, _ := json.Marshal(pp)
	if err := s.Store.SetPlanStripePrices(ctx, p.ID, string(raw)); err != nil {
		return err
	}
	for _, e := range steps {
		if e != nil {
			return e
		}
	}
	for _, id := range archive {
		if err := s.Client.ArchivePrice(ctx, id); err != nil {
			s.Log.Warn("archive old stripe price", "price", id, "err", err)
		}
	}
	return nil
}

// ---- Estimates ----

// Line is one part of an estimated bill.
type Line struct {
	Label  string `json:"label"`
	Amount int64  `json:"amount"` // cents
}

// Estimate is a bill worked out from usage so far.
type Estimate struct {
	Currency string `json:"currency"`
	Lines    []Line `json:"lines"`
	Total    int64  `json:"total"`
}

// EstimateBill prices a month's usage on a plan: hosts active now, log
// bytes and spans so far.
func EstimateBill(p sqlstore.Plan, hosts int, logBytes, spans int64) Estimate {
	e := Estimate{Currency: p.Currency}
	add := func(label string, cents float64) {
		if c := int64(math.Round(cents)); c > 0 {
			e.Lines = append(e.Lines, Line{label, c})
			e.Total += c
		}
	}
	add("Monthly fee", float64(p.PriceMonthly))
	if over := hosts - p.IncludedHosts; p.PricePerHost > 0 && over > 0 {
		add(fmt.Sprintf("%d extra host(s)", over), float64(over)*float64(p.PricePerHost))
	}
	gb := float64(logBytes) / float64(mib*mibPerGB)
	if over := gb - float64(p.IncludedLogGB); p.PricePerLogGB > 0 && over > 0 {
		add(fmt.Sprintf("%.2f GB of logs over the included %d GB", over, p.IncludedLogGB), over*float64(p.PricePerLogGB))
	}
	ms := float64(spans) / 1e6
	if over := ms - float64(p.IncludedMillionSpans); p.PricePerMillionSpans > 0 && over > 0 {
		add(fmt.Sprintf("%.2f million spans over the included %d million", over, p.IncludedMillionSpans), over*float64(p.PricePerMillionSpans))
	}
	if e.Lines == nil {
		e.Lines = []Line{}
	}
	return e
}
