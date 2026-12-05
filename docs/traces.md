# Sending traces to Ulmetry

Ulmetry receives OpenTelemetry traces (OTLP). Any OpenTelemetry SDK or the
OpenTelemetry Collector can send them; nothing Ulmetry-specific is needed.

| Transport | Address | Notes |
|---|---|---|
| OTLP/HTTP | `http://<server>:4318/v1/traces` | protobuf or JSON, gzip allowed |
| OTLP/gRPC | `<server>:4317` | |
| Main port | `https://<server>/v1/traces`, or gRPC to `<server>:443` | for one `ingest.` address behind TLS |

Authenticate with an **ingest key** from **Settings → API keys** (or `ulm-server key create`):
`authorization: Bearer ulm_...` (a header for HTTP, metadata for gRPC). The
organisation comes from the key; nothing in the payload can choose it.

Server flags: `-otlp-grpc :4317`, `-otlp-http :4318` (empty disables a
listener), `-trace-retention 72h`, `-trace-sample-rate 0.1`.

**Logs over OTLP** (milestone 8): the same addresses accept `/v1/logs` (HTTP) and the
gRPC LogsService. Log records appear under Logs with the resource's
`service.name` and `host.name`, a level from the severity, their attributes as
fields, and a `trace_id` field (linked to the trace) when the record has one.
Set `OTEL_LOGS_EXPORTER=otlp` in SDKs that keep logs off by default.

## What is stored

- **Request metrics from every trace.** SERVER spans and root spans count as
  requests: rate, 5xx/4xx share and latency histograms per service, method and
  route, with `source="trace"`. These are counted before sampling, so APM
  numbers are exact. Route = `http.route`, else the URL path grouped like
  access logs (`/orders/123` → `/orders/:id`), else the span name.
- **Sampled traces.** A trace is decided 10 s after its last span arrives. It is
  kept if any span failed (status ERROR or HTTP ≥ 500), if the root is slower
  than the route's p95 so far (or ≥ 1 s while there is too little history), or
  by a 10% random draw. Spans that arrive after the decision follow it. Kept
  traces are searchable for 3 days.
- **Limits per request:** 50,000 spans, 64 attributes and 32 events per span,
  values cut at 2 KB. Spans with invalid IDs are rejected (reported as a partial
  success, as OTLP specifies).

## PHP 8.0+ (CakePHP, Laravel, plain PHP)

```bash
pecl install opentelemetry        # add "extension=opentelemetry" to php.ini
composer require open-telemetry/sdk open-telemetry/exporter-otlp \
  open-telemetry/opentelemetry-auto-pdo open-telemetry/opentelemetry-auto-guzzle
```

Environment (PHP-FPM pool: `env[OTEL_SERVICE_NAME] = my-shop`, and so on):

```bash
OTEL_PHP_AUTOLOAD_ENABLED=true
OTEL_SERVICE_NAME=my-shop
OTEL_TRACES_EXPORTER=otlp
OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf
OTEL_EXPORTER_OTLP_ENDPOINT=http://<server>:4318
OTEL_EXPORTER_OTLP_HEADERS=authorization=Bearer ulm_YOUR_KEY
```

Laravel: also `composer require open-telemetry/opentelemetry-auto-laravel`,
which creates the request span. **CakePHP and plain PHP** have no
auto-instrumentation package, so start the request span yourself at the top
of `webroot/index.php` (after Composer's autoload); PDO queries and HTTP calls
then appear inside it:

```php
use OpenTelemetry\API\Globals;
use OpenTelemetry\API\Trace\SpanKind;
use OpenTelemetry\API\Trace\StatusCode;

$path = parse_url($_SERVER['REQUEST_URI'] ?? '/', PHP_URL_PATH);
$span = Globals::tracerProvider()->getTracer('app')
    ->spanBuilder($_SERVER['REQUEST_METHOD'] . ' ' . $path)
    ->setSpanKind(SpanKind::KIND_SERVER)
    ->setAttribute('http.request.method', $_SERVER['REQUEST_METHOD'])
    ->setAttribute('url.path', $path)         // Ulmetry groups /orders/123 → /orders/:id
    ->startSpan();
$scope = $span->activate();
register_shutdown_function(function () use ($span, $scope) {
    $status = http_response_code() ?: 200;
    $span->setAttribute('http.response.status_code', $status);
    if ($status >= 500) { $span->setStatus(StatusCode::STATUS_ERROR); }
    $scope->detach();
    $span->end();
});
```

On PHP 7, use access-log APM instead.

## WordPress

The easiest way is the **Ulmetry plugin** (any host, PHP 7.4+, no extension):
download it from your server at `/download/ulmetry-wordpress.zip` (or the
Welcome and Setup pages), upload it under Plugins → Add New, and enter the
ingest address and key under Settings → Ulmetry. It sends one span per request
(method, path, status, duration, database query count) and PHP errors as logs,
batched about every ten seconds after the response. See
`wordpress/ulmetry/readme.txt`.

For full traces (every query and outgoing call as a span) on your own server
with PHP 8.1+, use OpenTelemetry's WordPress instrumentation:

```bash
composer require open-telemetry/opentelemetry-auto-wordpress open-telemetry/sdk open-telemetry/exporter-otlp
```

Install into a folder outside the web root, load it before WordPress with
`auto_prepend_file=/opt/otel-wp/vendor/autoload.php` (php.ini or
`.user.ini`), and set the same environment variables as above. The WordPress
instrumentation is still marked experimental upstream.

## Python 3.8+

```bash
pip install opentelemetry-distro opentelemetry-exporter-otlp
opentelemetry-bootstrap -a install

OTEL_SERVICE_NAME=my-api \
OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf \
OTEL_EXPORTER_OTLP_ENDPOINT=http://<server>:4318 \
OTEL_EXPORTER_OTLP_HEADERS="authorization=Bearer ulm_YOUR_KEY" \
opentelemetry-instrument python app.py
```

## Linking logs and traces

Put the trace ID in your log lines as a `trace_id` field (JSON logs) or
anywhere in the text. The trace page's **View logs** searches logs for the
trace ID, and a log entry with a `trace_id` (also `traceId`, `trace.id`,
`otelTraceID`) field shows a **View trace** button.

PHP / Monolog:

```php
$logger->pushProcessor(function ($record) {
    $ctx = \OpenTelemetry\API\Trace\Span::getCurrent()->getContext();
    if ($ctx->isValid()) { $record->extra['trace_id'] = $ctx->getTraceId(); }
    return $record;
});
```

Python: `OTEL_PYTHON_LOG_CORRELATION=true` adds `otelTraceID` to log records;
include it in your JSON formatter.

## Trying it out

```bash
make tracegen KEY=ulm_... OTLP=http://localhost:4318 RPS=20 DURATION=1m
go run ./tools/tracegen -grpc -endpoint localhost:4317 -key ulm_...
```

The generator uses the official OpenTelemetry Go SDK to simulate a shop with a
payments service, database calls, ~3% failures and occasional slow requests.
