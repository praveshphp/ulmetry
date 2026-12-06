# Apps, traces and WordPress

The agent sees your machines and web server logs. To see **inside** your application (which database query was slow, which call to another service failed), your app sends **traces** with OpenTelemetry, a free standard supported by every major language. WordPress sites can use the Ulmetry plugin instead.

You need an **ingest key** (`ulm_…`) from **Settings → API keys** or **Setup**.

![A trace: one request as a waterfall of database and service calls](img/trace.jpg)

## What to send where

All apps use the same settings:

| Setting | Value |
|---|---|
| Address | `https://ingest.example.com` (your Ulmetry server; on a simple setup the same as the dashboard address) |
| Header | `authorization=Bearer ulm_YOUR_KEY` |
| Protocol | `http/protobuf` (works through any proxy) |
| Service name | a short name for the app, e.g. `shop` |

## PHP (Laravel, CakePHP, plain PHP)

```bash Linux
sudo pecl install opentelemetry
echo "extension=opentelemetry" | sudo tee /etc/php/8.2/mods-available/opentelemetry.ini
sudo phpenmod opentelemetry
composer require open-telemetry/sdk open-telemetry/exporter-otlp \
  open-telemetry/opentelemetry-auto-pdo open-telemetry/opentelemetry-auto-guzzle
```

Laravel: also `composer require open-telemetry/opentelemetry-auto-laravel`.

Then set environment variables for PHP-FPM (in the pool file, e.g. `/etc/php/8.2/fpm/pool.d/www.conf`) and restart PHP-FPM:

```ini www.conf
env[OTEL_PHP_AUTOLOAD_ENABLED] = true
env[OTEL_SERVICE_NAME] = shop
env[OTEL_TRACES_EXPORTER] = otlp
env[OTEL_EXPORTER_OTLP_PROTOCOL] = http/protobuf
env[OTEL_EXPORTER_OTLP_ENDPOINT] = https://ingest.example.com
env[OTEL_EXPORTER_OTLP_HEADERS] = "authorization=Bearer ulm_YOUR_KEY"
```

## Python (Django, Flask, FastAPI)

```bash Linux / macOS
pip install opentelemetry-distro opentelemetry-exporter-otlp
opentelemetry-bootstrap -a install

OTEL_SERVICE_NAME=my-api \
OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf \
OTEL_EXPORTER_OTLP_ENDPOINT=https://ingest.example.com \
OTEL_EXPORTER_OTLP_HEADERS="authorization=Bearer ulm_YOUR_KEY" \
opentelemetry-instrument python app.py
```

```powershell Windows
pip install opentelemetry-distro opentelemetry-exporter-otlp
opentelemetry-bootstrap -a install
$env:OTEL_SERVICE_NAME = "my-api"
$env:OTEL_EXPORTER_OTLP_PROTOCOL = "http/protobuf"
$env:OTEL_EXPORTER_OTLP_ENDPOINT = "https://ingest.example.com"
$env:OTEL_EXPORTER_OTLP_HEADERS = "authorization=Bearer ulm_YOUR_KEY"
opentelemetry-instrument python app.py
```

## Node.js, Go, Java, .NET, Ruby

Use that language's OpenTelemetry SDK with the four settings from the table above (most read the same `OTEL_…` environment variables). The language guides are at opentelemetry.io/docs/languages.

## Logs from apps

Apps can send their logs through OpenTelemetry too (they appear under **Logs**, linked to their traces). Add:

```bash Linux
OTEL_LOGS_EXPORTER=otlp
```

## WordPress

The plugin sends page timings, database query counts and PHP errors. It works on shared hosting (no PHP extension needed).

1. Download it from your Ulmetry server: `https://app.example.com/download/ulmetry-wordpress.zip` (also linked on **Setup**).
2. In WordPress: **Plugins → Add New → Upload Plugin**, choose the zip, **Activate**.
3. **Settings → Ulmetry:** enter your Ulmetry address and ingest key, press **Send a test**.

To keep the key out of the database, put it in `wp-config.php` instead:

```php wp-config.php
define('ULMETRY_URL', 'https://ingest.example.com');
define('ULMETRY_KEY', 'ulm_YOUR_KEY');
```

## Where it shows up

- **APM:** each service with requests, errors and response times per endpoint. Slow and failed requests link to their traces.
- **Traces:** search by service, endpoint, errors or minimum duration; open one to see the waterfall.
- **Logs:** log lines carrying a trace ID link to the trace.

![APM: services and their endpoints, slowest first](img/apm.jpg)
