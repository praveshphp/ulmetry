// Command tracegen sends realistic demo traces to an Ulmetry server with
// the official OpenTelemetry Go SDK, the same way an instrumented app does.
//
//	go run ./tools/tracegen -endpoint http://localhost:4318 -key ulm_... -rps 20 -duration 2m
//
// It simulates a small shop: a "shop-web" service whose requests call a
// database and, for checkout, a "payments" service over HTTP (with trace
// context passed along, so one trace spans both services). Some requests
// fail and some are slow, so sampling and the waterfall have something to
// show.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"math/rand/v2"
	"os"
	"os/signal"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

type route struct {
	method, pattern string
	path            func() string
	weight          int
	queries         int           // DB calls
	base            time.Duration // typical handler time
	callsPayments   bool
}

var routes = []route{
	{"GET", "/", func() string { return "/" }, 30, 1, 8 * time.Millisecond, false},
	{"GET", "/products/{id}", func() string { return fmt.Sprintf("/products/%d", rand.IntN(5000)) }, 40, 2, 15 * time.Millisecond, false},
	{"GET", "/search", func() string { return "/search" }, 15, 3, 60 * time.Millisecond, false},
	{"POST", "/cart", func() string { return "/cart" }, 10, 2, 20 * time.Millisecond, false},
	{"POST", "/checkout", func() string { return "/checkout" }, 5, 4, 80 * time.Millisecond, true},
}

func main() {
	endpoint := flag.String("endpoint", "http://localhost:4318", "OTLP endpoint (http://host:4318 for HTTP, host:4317 with -grpc)")
	useGRPC := flag.Bool("grpc", false, "send over OTLP/gRPC instead of OTLP/HTTP")
	key := flag.String("key", os.Getenv("ULM_API_KEY"), "ingest key (env ULM_API_KEY)")
	rps := flag.Float64("rps", 10, "requests per second")
	duration := flag.Duration("duration", time.Minute, "how long to run (0 = until Ctrl-C)")
	errRate := flag.Float64("errors", 0.03, "share of requests that fail")
	flag.Parse()
	if *key == "" {
		log.Fatal("an ingest key is required (-key or ULM_API_KEY)")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if *duration > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, *duration)
		defer cancel()
	}

	web := provider(ctx, "shop-web", *endpoint, *useGRPC, *key)
	pay := provider(ctx, "payments", *endpoint, *useGRPC, *key)
	defer shutdown(web, pay)
	webT, payT := web.Tracer("tracegen"), pay.Tracer("tracegen")

	total := 0
	tick := time.NewTicker(time.Duration(float64(time.Second) / *rps))
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			log.Printf("sent %d requests", total)
			return
		case <-tick.C:
			go request(webT, payT, pick(), *errRate) // each request in its own goroutine, like a web server
			total++
		}
	}
}

func provider(ctx context.Context, service, endpoint string, useGRPC bool, key string) *sdktrace.TracerProvider {
	headers := map[string]string{"authorization": "Bearer " + key}
	var exp sdktrace.SpanExporter
	var err error
	if useGRPC {
		exp, err = otlptracegrpc.New(ctx, otlptracegrpc.WithEndpoint(strings.TrimPrefix(endpoint, "http://")),
			otlptracegrpc.WithInsecure(), otlptracegrpc.WithHeaders(headers))
	} else {
		exp, err = otlptracehttp.New(ctx, otlptracehttp.WithEndpointURL(strings.TrimRight(endpoint, "/")+"/v1/traces"),
			otlptracehttp.WithHeaders(headers), otlptracehttp.WithCompression(otlptracehttp.GzipCompression))
	}
	if err != nil {
		log.Fatal(err)
	}
	host, _ := os.Hostname()
	res := resource.NewSchemaless(attribute.String("service.name", service), attribute.String("host.name", host),
		attribute.String("service.version", "1.4.2"), attribute.String("deployment.environment", "demo"))
	// The batcher sends spans in the background, like a production app.
	return sdktrace.NewTracerProvider(sdktrace.WithBatcher(exp), sdktrace.WithResource(res))
}

func shutdown(tps ...*sdktrace.TracerProvider) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, tp := range tps {
		if err := tp.Shutdown(ctx); err != nil {
			log.Print("shutdown: ", err)
		}
	}
}

func pick() route {
	total := 0
	for _, r := range routes {
		total += r.weight
	}
	n := rand.IntN(total)
	for _, r := range routes {
		if n -= r.weight; n < 0 {
			return r
		}
	}
	return routes[0]
}

// jitter returns d scaled by a long-tailed random factor; about 1% of
// calls are 20× slower.
func jitter(d time.Duration) time.Duration {
	f := 0.5 + rand.ExpFloat64()*0.5
	if rand.Float64() < 0.01 {
		f *= 20
	}
	return time.Duration(float64(d) * f)
}

// request simulates one HTTP request with back-dated span timestamps
// instead of sleeping, so a high rate costs no real time.
func request(webT, payT trace.Tracer, r route, errRate float64) {
	start := time.Now().Add(-2 * time.Second)
	at := start
	status := 200
	fail := rand.Float64() < errRate

	ctx, root := webT.Start(context.Background(), r.method+" "+r.pattern, trace.WithSpanKind(trace.SpanKindServer), trace.WithTimestamp(start),
		trace.WithAttributes(attribute.String("http.request.method", r.method), attribute.String("http.route", r.pattern),
			attribute.String("url.path", r.path()), attribute.String("user_agent.original", "Mozilla/5.0 (tracegen)")))

	for i := 0; i < r.queries; i++ {
		at = at.Add(jitter(time.Millisecond))
		_, db := webT.Start(ctx, "SELECT shop", trace.WithSpanKind(trace.SpanKindClient), trace.WithTimestamp(at),
			trace.WithAttributes(attribute.String("db.system", "mysql"), attribute.String("db.namespace", "shop"),
				attribute.String("db.query.text", queryFor(r.pattern, i))))
		at = at.Add(jitter(r.base / time.Duration(r.queries+1)))
		if fail && i == r.queries-1 && !r.callsPayments {
			err := errors.New("Deadlock found when trying to get lock; try restarting transaction")
			db.RecordError(err, trace.WithTimestamp(at))
			db.SetStatus(codes.Error, err.Error())
			status = 500
		}
		db.End(trace.WithTimestamp(at))
	}

	if r.callsPayments {
		at = at.Add(jitter(2 * time.Millisecond))
		cctx, call := webT.Start(ctx, "POST", trace.WithSpanKind(trace.SpanKindClient), trace.WithTimestamp(at),
			trace.WithAttributes(attribute.String("http.request.method", "POST"), attribute.String("url.full", "http://payments.internal/charge")))
		// The payments service continues the same trace (context propagation).
		srvStart := at.Add(time.Millisecond)
		pctx, srv := payT.Start(cctx, "POST /charge", trace.WithSpanKind(trace.SpanKindServer), trace.WithTimestamp(srvStart),
			trace.WithAttributes(attribute.String("http.request.method", "POST"), attribute.String("http.route", "/charge")))
		gw := srvStart.Add(jitter(3 * time.Millisecond))
		_, ext := payT.Start(pctx, "POST", trace.WithSpanKind(trace.SpanKindClient), trace.WithTimestamp(gw),
			trace.WithAttributes(attribute.String("url.full", "https://api.payment-gateway.example/v1/charges")))
		gwEnd := gw.Add(jitter(120 * time.Millisecond))
		payStatus := 200
		if fail {
			ext.SetStatus(codes.Error, "card declined: gateway timeout")
			payStatus, status = 502, 502
		}
		ext.SetAttributes(attribute.Int("http.response.status_code", payStatus))
		ext.End(trace.WithTimestamp(gwEnd))
		srvEnd := gwEnd.Add(jitter(2 * time.Millisecond))
		srv.SetAttributes(attribute.Int("http.response.status_code", payStatus))
		if fail {
			srv.SetStatus(codes.Error, "")
		}
		srv.End(trace.WithTimestamp(srvEnd))
		at = srvEnd.Add(time.Millisecond)
		call.SetAttributes(attribute.Int("http.response.status_code", payStatus))
		call.End(trace.WithTimestamp(at))
	}

	at = at.Add(jitter(r.base / 4))
	root.SetAttributes(attribute.Int("http.response.status_code", status))
	if status >= 500 {
		root.SetStatus(codes.Error, "")
	}
	root.End(trace.WithTimestamp(at))
}

func queryFor(pattern string, i int) string {
	switch pattern {
	case "/products/{id}":
		return [...]string{"SELECT * FROM products WHERE id = ?", "SELECT * FROM reviews WHERE product_id = ? LIMIT 20"}[i%2]
	case "/search":
		return "SELECT id, name, price FROM products WHERE MATCH(name) AGAINST (?) LIMIT 50"
	case "/checkout":
		return [...]string{"SELECT * FROM carts WHERE session_id = ?", "UPDATE stock SET qty = qty - ? WHERE product_id = ?",
			"INSERT INTO orders (user_id, total) VALUES (?, ?)", "INSERT INTO order_items VALUES (?, ?, ?)"}[i%4]
	}
	return "SELECT * FROM sessions WHERE id = ?"
}
