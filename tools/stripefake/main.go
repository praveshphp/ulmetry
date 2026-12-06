// Command stripefake is a stand-in for Stripe for local testing of
// billing, with no Stripe account. It answers the API calls Ulmetry makes,
// and its "Checkout" page has a Pay button that sends Ulmetry signed
// webhooks (checkout.session.completed, and for licences the subscription
// with its period and quantity) and returns to the success URL. Its portal
// lists the customer's subscriptions with buttons to renew one (start the
// next period), fail a payment or cancel.
//
//	go run ./tools/stripefake -listen :12111 -webhook http://127.0.0.1:8080/api/v1/billing/webhook -secret whsec_dev
//	ULM_STRIPE_API=http://127.0.0.1:12111 ULM_STRIPE_SECRET_KEY=sk_test_fake ULM_STRIPE_WEBHOOK_SECRET=whsec_dev ulm-server serve ...
//
// Nothing here talks to the real Stripe.
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"html"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/praveshphp/ulmetry/internal/billing"
)

type session struct {
	ID, Customer, Success, Cancel string
	Metadata                      map[string]string
	Lines                         []string
	Quantity                      int
}

type subscription struct {
	ID, Customer string
	Metadata     map[string]string
	Quantity     int
	PeriodEnd    time.Time
}

func main() {
	listen := flag.String("listen", ":12111", "listen address")
	webhook := flag.String("webhook", "http://127.0.0.1:8080/api/v1/billing/webhook", "Ulmetry's webhook URL")
	secret := flag.String("secret", "whsec_dev", "webhook signing secret (ULM_STRIPE_WEBHOOK_SECRET)")
	flag.Parse()

	var mu sync.Mutex
	n := 0
	sessions := map[string]*session{}
	subs := map[string]*subscription{} // by ID
	next := func(prefix string) string {
		mu.Lock()
		defer mu.Unlock()
		n++
		return fmt.Sprintf("%s_fake%d", prefix, n)
	}
	reply := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(v)
	}
	send := func(typ string, obj map[string]any) error {
		payload, _ := json.Marshal(map[string]any{"id": next("evt"), "type": typ, "data": map[string]any{"object": obj}})
		req, _ := http.NewRequest(http.MethodPost, *webhook, bytes.NewReader(payload))
		req.Header.Set("Stripe-Signature", billing.Sign(payload, *secret, time.Now()))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return err
		}
		resp.Body.Close()
		if resp.StatusCode/100 != 2 {
			return fmt.Errorf("webhook %s answered %d", typ, resp.StatusCode)
		}
		log.Printf("sent %s", typ)
		return nil
	}
	subObject := func(s *subscription, status string) map[string]any {
		return map[string]any{"id": s.ID, "customer": s.Customer, "status": status, "metadata": s.Metadata,
			"current_period_end": s.PeriodEnd.Unix(), "items": map[string]any{"data": []any{map[string]any{"quantity": s.Quantity}}}}
	}
	period := func(s *subscription) time.Duration {
		if s.Metadata["interval"] == "year" {
			return 365 * 24 * time.Hour
		}
		return 30 * 24 * time.Hour
	}

	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/customers", func(w http.ResponseWriter, r *http.Request) { reply(w, map[string]string{"id": next("cus")}) })
	mux.HandleFunc("POST /v1/billing/meters", func(w http.ResponseWriter, r *http.Request) { reply(w, map[string]string{"id": next("mtr")}) })
	mux.HandleFunc("POST /v1/products", func(w http.ResponseWriter, r *http.Request) { reply(w, map[string]string{"id": next("prod")}) })
	mux.HandleFunc("POST /v1/prices", func(w http.ResponseWriter, r *http.Request) { reply(w, map[string]string{"id": next("price")}) })
	mux.HandleFunc("POST /v1/prices/{id}", func(w http.ResponseWriter, r *http.Request) { reply(w, map[string]string{"id": r.PathValue("id")}) })
	mux.HandleFunc("POST /v1/billing/meter_events", func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		log.Printf("meter event %s = %s (customer %s)", r.Form.Get("event_name"), r.Form.Get("payload[value]"), r.Form.Get("payload[stripe_customer_id]"))
		reply(w, map[string]string{})
	})
	mux.HandleFunc("POST /v1/billing_portal/sessions", func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		reply(w, map[string]string{"url": "http://" + r.Host + "/portal?return=" + url.QueryEscape(r.Form.Get("return_url")) + "&customer=" + url.QueryEscape(r.Form.Get("customer"))})
	})
	mux.HandleFunc("POST /v1/checkout/sessions", func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		s := &session{ID: next("cs"), Customer: r.Form.Get("customer"), Success: r.Form.Get("success_url"), Cancel: r.Form.Get("cancel_url"),
			Metadata: map[string]string{}}
		for k, v := range r.Form {
			if name, ok := strings.CutPrefix(k, "metadata["); ok {
				s.Metadata[strings.TrimSuffix(name, "]")] = v[0]
			}
		}
		s.Quantity, _ = strconv.Atoi(r.Form.Get("line_items[0][quantity]"))
		for i := 0; r.Form.Get(fmt.Sprintf("line_items[%d][price]", i)) != ""; i++ {
			s.Lines = append(s.Lines, r.Form.Get(fmt.Sprintf("line_items[%d][price]", i)))
		}
		mu.Lock()
		sessions[s.ID] = s
		mu.Unlock()
		reply(w, map[string]string{"id": s.ID, "url": "http://" + r.Host + "/checkout/" + s.ID})
	})
	// The fake Checkout page.
	mux.HandleFunc("GET /checkout/{id}", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		s := sessions[r.PathValue("id")]
		mu.Unlock()
		if s == nil {
			http.NotFound(w, r)
			return
		}
		what := "plan " + s.Metadata["plan_id"]
		if s.Metadata["kind"] == "license" {
			what = fmt.Sprintf("self-hosted licence, %d paid host(s), per %s", s.Quantity, s.Metadata["interval"])
		}
		fmt.Fprintf(w, `<!doctype html><meta charset="utf-8"><title>Fake Stripe Checkout</title>
<body style="font-family:system-ui;max-width:480px;margin:3rem auto">
<h1>Fake Stripe Checkout</h1><p>Local test only: no card, no money.</p>
<p>Customer %s: %s, %d price(s).</p>
<form method="post" action="/checkout/%s/pay"><button style="padding:.6rem 1.2rem">Pay (fake)</button></form>
<p><a href="%s">Cancel</a></p>`, html.EscapeString(s.Customer), html.EscapeString(what), len(s.Lines), s.ID, html.EscapeString(s.Cancel))
	})
	mux.HandleFunc("POST /checkout/{id}/pay", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		s := sessions[r.PathValue("id")]
		mu.Unlock()
		if s == nil {
			http.NotFound(w, r)
			return
		}
		sub := &subscription{ID: next("sub"), Customer: s.Customer, Metadata: s.Metadata, Quantity: s.Quantity}
		sub.PeriodEnd = time.Now().Add(period(sub))
		mu.Lock()
		subs[sub.ID] = sub
		mu.Unlock()
		err := send("checkout.session.completed", map[string]any{"id": s.ID, "customer": s.Customer, "subscription": sub.ID, "metadata": s.Metadata})
		if err == nil && s.Metadata["kind"] == "license" {
			err = send("customer.subscription.updated", subObject(sub, "active"))
		}
		if err != nil {
			http.Error(w, "webhook failed: "+err.Error(), http.StatusBadGateway)
			return
		}
		http.Redirect(w, r, s.Success, http.StatusSeeOther)
	})
	// The fake portal: the customer's subscriptions, each with buttons.
	mux.HandleFunc("GET /portal", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		var b strings.Builder
		fmt.Fprintf(&b, `<!doctype html><meta charset="utf-8"><title>Fake billing portal</title>
<body style="font-family:system-ui;max-width:560px;margin:3rem auto"><h1>Fake billing portal</h1>`)
		mu.Lock()
		for _, s := range subs {
			if s.Customer != q.Get("customer") {
				continue
			}
			what := "Plan " + s.Metadata["plan_id"]
			if s.Metadata["kind"] == "license" {
				what = fmt.Sprintf("Self-hosted licence: %d paid host(s), per %s, period ends %s", s.Quantity, s.Metadata["interval"], s.PeriodEnd.Format("2006-01-02"))
			}
			act := func(a, label string) string {
				return fmt.Sprintf(`<form method="post" action="/portal/%s?sub=%s&return=%s" style="display:inline"><button>%s</button></form> `,
					a, url.QueryEscape(s.ID), url.QueryEscape(q.Get("return")), label)
			}
			fmt.Fprintf(&b, `<div style="border:1px solid #ccc;padding:1rem;margin:1rem 0"><p><b>%s</b> (%s)</p>%s%s%s</div>`,
				html.EscapeString(what), html.EscapeString(s.ID), act("renew", "Renew (next period)"), act("fail", "Simulate a failed payment"), act("cancel", "Cancel"))
		}
		mu.Unlock()
		fmt.Fprintf(&b, `<p><a href="%s">Back to Ulmetry</a></p>`, html.EscapeString(q.Get("return")))
		w.Write([]byte(b.String()))
	})
	mux.HandleFunc("POST /portal/{action}", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		mu.Lock()
		s := subs[q.Get("sub")]
		mu.Unlock()
		if s == nil {
			http.NotFound(w, r)
			return
		}
		var err error
		switch r.PathValue("action") {
		case "renew":
			mu.Lock()
			s.PeriodEnd = s.PeriodEnd.Add(period(s))
			mu.Unlock()
			if err = send("invoice.paid", map[string]any{"customer": s.Customer, "subscription": s.ID}); err == nil {
				err = send("customer.subscription.updated", subObject(s, "active"))
			}
		case "fail":
			err = send("invoice.payment_failed", map[string]any{"customer": s.Customer, "subscription": s.ID})
		case "cancel":
			err = send("customer.subscription.deleted", subObject(s, "canceled"))
			mu.Lock()
			delete(subs, s.ID)
			mu.Unlock()
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		http.Redirect(w, r, q.Get("return"), http.StatusSeeOther)
	})
	log.Printf("fake Stripe on %s, webhooks to %s", *listen, *webhook)
	log.Fatal(http.ListenAndServe(*listen, mux))
}
