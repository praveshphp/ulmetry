// Package billing charges for paid plans through Stripe: Checkout for
// sign-up, the customer portal for cards and invoices, usage reported to
// Stripe meters every day, and webhooks that switch plans and handle
// failed payments.
//
// The Stripe client is a few small form-encoded HTTP calls instead of the
// official SDK, which would add a large dependency for the handful of
// endpoints used here.
package billing

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// apiVersion pins the Stripe API version, so Stripe-side upgrades can't
// change responses under us.
const apiVersion = "2024-06-20"

// Client calls the Stripe API.
type Client struct {
	Key     string // secret key (sk_test_… or sk_live_…)
	BaseURL string // https://api.stripe.com (tests use a fake server)
	HTTP    *http.Client
}

// NewClient returns a client for the real Stripe API.
func NewClient(key string) *Client {
	return &Client{Key: key, BaseURL: "https://api.stripe.com", HTTP: &http.Client{Timeout: 20 * time.Second}}
}

// APIError is an error answer from Stripe.
type APIError struct {
	Status  int
	Message string
}

func (e *APIError) Error() string { return fmt.Sprintf("stripe: %s (HTTP %d)", e.Message, e.Status) }

// post sends a form to path and decodes the JSON answer into out (if not
// nil). idem, when set, is sent as the Idempotency-Key so a retried
// create doesn't make a second object.
func (c *Client) post(ctx context.Context, path string, form url.Values, idem string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(c.BaseURL, "/")+path, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.SetBasicAuth(c.Key, "")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Stripe-Version", apiVersion)
	if idem != "" {
		req.Header.Set("Idempotency-Key", idem)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("stripe: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 != 2 {
		var e struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		json.Unmarshal(body, &e)
		if e.Error.Message == "" {
			e.Error.Message = strings.TrimSpace(string(body))
		}
		return &APIError{Status: resp.StatusCode, Message: e.Error.Message}
	}
	if out != nil {
		return json.Unmarshal(body, out)
	}
	return nil
}

type idOnly struct {
	ID  string `json:"id"`
	URL string `json:"url"`
}

// CreateCustomer makes a customer for an org.
func (c *Client) CreateCustomer(ctx context.Context, email, name string, orgID int64) (string, error) {
	f := url.Values{"email": {email}, "name": {name}, "metadata[org_id]": {fmt.Sprint(orgID)}}
	var out idOnly
	err := c.post(ctx, "/v1/customers", f, fmt.Sprintf("ulm-customer-org-%d", orgID), &out)
	return out.ID, err
}

// CheckoutParams describe a subscription checkout.
type CheckoutParams struct {
	Customer   string
	OrgID      int64
	PlanID     int64
	FlatPrice  string   // price with a quantity of 1 ("" if none)
	Metered    []string // usage prices (no quantity)
	SuccessURL string
	CancelURL  string
}

// CreateCheckout starts a Stripe Checkout session and returns its URL.
func (c *Client) CreateCheckout(ctx context.Context, p CheckoutParams) (string, error) {
	org, plan := fmt.Sprint(p.OrgID), fmt.Sprint(p.PlanID)
	f := url.Values{
		"mode": {"subscription"}, "customer": {p.Customer},
		"success_url": {p.SuccessURL}, "cancel_url": {p.CancelURL},
		"client_reference_id": {org},
		"metadata[org_id]":    {org}, "metadata[plan_id]": {plan},
		"subscription_data[metadata][org_id]": {org}, "subscription_data[metadata][plan_id]": {plan},
		"allow_promotion_codes": {"true"},
	}
	i := 0
	if p.FlatPrice != "" {
		f.Set("line_items[0][price]", p.FlatPrice)
		f.Set("line_items[0][quantity]", "1")
		i++
	}
	for _, price := range p.Metered {
		f.Set(fmt.Sprintf("line_items[%d][price]", i), price)
		i++
	}
	var out idOnly
	err := c.post(ctx, "/v1/checkout/sessions", f, "", &out)
	return out.URL, err
}

// CreatePortal opens the customer portal (cards, invoices, cancel).
func (c *Client) CreatePortal(ctx context.Context, customer, returnURL string) (string, error) {
	var out idOnly
	err := c.post(ctx, "/v1/billing_portal/sessions", url.Values{"customer": {customer}, "return_url": {returnURL}}, "", &out)
	return out.URL, err
}

// CreateMeter makes a usage meter; formula is "sum" or "last".
func (c *Client) CreateMeter(ctx context.Context, name, event, formula string) (string, error) {
	f := url.Values{"display_name": {name}, "event_name": {event}, "default_aggregation[formula]": {formula},
		"customer_mapping[type]": {"by_id"}, "customer_mapping[event_payload_key]": {"stripe_customer_id"},
		"value_settings[event_payload_key]": {"value"}}
	var out idOnly
	err := c.post(ctx, "/v1/billing/meters", f, "ulm-meter-"+event, &out)
	return out.ID, err
}

// CreateProduct makes a product (one per plan).
func (c *Client) CreateProduct(ctx context.Context, name string, planID int64) (string, error) {
	var out idOnly
	err := c.post(ctx, "/v1/products", url.Values{"name": {name}, "metadata[plan_id]": {fmt.Sprint(planID)}}, "", &out)
	return out.ID, err
}

// CreatePrice makes a price from form fields (see prices.go).
func (c *Client) CreatePrice(ctx context.Context, f url.Values) (string, error) {
	var out idOnly
	err := c.post(ctx, "/v1/prices", f, "", &out)
	return out.ID, err
}

// ArchivePrice deactivates a price (prices can't be edited or deleted;
// existing subscriptions keep using it).
func (c *Client) ArchivePrice(ctx context.Context, id string) error {
	return c.post(ctx, "/v1/prices/"+url.PathEscape(id), url.Values{"active": {"false"}}, "", nil)
}

// MeterEvent reports usage. identifier makes a retry harmless (Stripe
// ignores a second event with the same identifier).
func (c *Client) MeterEvent(ctx context.Context, event, customer string, value int64, identifier string, at time.Time) error {
	f := url.Values{"event_name": {event}, "payload[stripe_customer_id]": {customer},
		"payload[value]": {fmt.Sprint(value)}, "identifier": {identifier}, "timestamp": {fmt.Sprint(at.Unix())}}
	return c.post(ctx, "/v1/billing/meter_events", f, "", nil)
}

// CreateNamedProduct makes a product that isn't tied to a plan.
func (c *Client) CreateNamedProduct(ctx context.Context, name string) (string, error) {
	var out idOnly
	err := c.post(ctx, "/v1/products", url.Values{"name": {name}}, "", &out)
	return out.ID, err
}

// CreateQuantityCheckout starts a Checkout for a subscription of quantity
// units of one price. meta goes on the session and on the subscription, so
// every later event about it carries it.
func (c *Client) CreateQuantityCheckout(ctx context.Context, customer, price string, quantity int, meta map[string]string, successURL, cancelURL string) (string, error) {
	f := url.Values{
		"mode": {"subscription"}, "customer": {customer},
		"success_url": {successURL}, "cancel_url": {cancelURL},
		"line_items[0][price]": {price}, "line_items[0][quantity]": {fmt.Sprint(quantity)},
		"allow_promotion_codes": {"true"},
	}
	if org := meta["org_id"]; org != "" {
		f.Set("client_reference_id", org)
	}
	for k, v := range meta {
		f.Set("metadata["+k+"]", v)
		f.Set("subscription_data[metadata]["+k+"]", v)
	}
	var out idOnly
	err := c.post(ctx, "/v1/checkout/sessions", f, "", &out)
	return out.URL, err
}
