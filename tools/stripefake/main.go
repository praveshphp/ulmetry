// Command stripefake is a stand-in for Stripe for local testing of
// billing, with no Stripe account. It answers the API calls Ulmetry makes,
// and its "Checkout" page has a Pay button that sends Ulmetry a signed
// checkout.session.completed webhook and returns to the success URL.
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
	"sync"
	"time"

	"github.com/praveshphp/ulmetry/internal/billing"
)

type session struct {
	ID, Customer, Success, Cancel string
	Metadata                      map[string]string
	Lines                         []string
}

func main() {
	listen := flag.String("listen", ":12111", "listen address")
	webhook := flag.String("webhook", "http://127.0.0.1:8080/api/v1/billing/webhook", "Ulmetry's webhook URL")
	secret := flag.String("secret", "whsec_dev", "webhook signing secret (ULM_STRIPE_WEBHOOK_SECRET)")
	flag.Parse()

	var mu sync.Mutex
	n := 0
	sessions := map[string]*session{}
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
			return fmt.Errorf("webhook answered %d", resp.StatusCode)
		}
		return nil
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
			Metadata: map[string]string{"org_id": r.Form.Get("metadata[org_id]"), "plan_id": r.Form.Get("metadata[plan_id]")}}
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
		fmt.Fprintf(w, `<!doctype html><meta charset="utf-8"><title>Fake Stripe Checkout</title>
<body style="font-family:system-ui;max-width:480px;margin:3rem auto">
<h1>Fake Stripe Checkout</h1><p>Local test only: no card, no money.</p>
<p>Customer %s, plan %s, %d price(s).</p>
<form method="post" action="/checkout/%s/pay"><button style="padding:.6rem 1.2rem">Pay (fake)</button></form>
<p><a href="%s">Cancel</a></p>`, html.EscapeString(s.Customer), html.EscapeString(s.Metadata["plan_id"]), len(s.Lines), s.ID, html.EscapeString(s.Cancel))
	})
	mux.HandleFunc("POST /checkout/{id}/pay", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		s := sessions[r.PathValue("id")]
		mu.Unlock()
		if s == nil {
			http.NotFound(w, r)
			return
		}
		meta := map[string]any{"org_id": s.Metadata["org_id"], "plan_id": s.Metadata["plan_id"]}
		if err := send("checkout.session.completed", map[string]any{"id": s.ID, "customer": s.Customer, "subscription": next("sub"), "metadata": meta}); err != nil {
			http.Error(w, "webhook failed: "+err.Error(), http.StatusBadGateway)
			return
		}
		http.Redirect(w, r, s.Success, http.StatusSeeOther)
	})
	// The fake portal: cancel the subscription or fail a payment.
	mux.HandleFunc("GET /portal", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		fmt.Fprintf(w, `<!doctype html><meta charset="utf-8"><title>Fake billing portal</title>
<body style="font-family:system-ui;max-width:480px;margin:3rem auto"><h1>Fake billing portal</h1>
<form method="post" action="/portal/fail?customer=%[1]s&return=%[2]s"><button>Simulate a failed payment</button></form><br>
<form method="post" action="/portal/cancel?customer=%[1]s&return=%[2]s"><button>Cancel the subscription</button></form>
<p><a href="%[3]s">Back to Ulmetry</a></p>`, url.QueryEscape(q.Get("customer")), url.QueryEscape(q.Get("return")), html.EscapeString(q.Get("return")))
	})
	mux.HandleFunc("POST /portal/{action}", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		var err error
		switch r.PathValue("action") {
		case "fail":
			err = send("invoice.payment_failed", map[string]any{"customer": q.Get("customer")})
		case "cancel":
			err = send("customer.subscription.deleted", map[string]any{"customer": q.Get("customer")})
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
