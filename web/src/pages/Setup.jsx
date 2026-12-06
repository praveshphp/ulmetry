// Setup: copy-paste instructions for sending data to this server.
import { useState } from 'preact/hooks';
import { AgentConfig } from '../components/AgentConfig.jsx';
import { Link } from '../router.jsx';

function Code({ children }) {
  const [copied, setCopied] = useState(false);
  const copy = () => navigator.clipboard?.writeText(children).then(() => { setCopied(true); setTimeout(() => setCopied(false), 1500); });
  return (
    <div class="code">
      <button class="btn ghost copy" onClick={copy}>{copied ? 'Copied' : 'Copy'}</button>
      <pre>{children}</pre>
    </div>
  );
}

export function Setup({ me }) {
  // Agents and apps send to the ingest address when the server has one
  // (-ingest-domain), else to this address.
  const ingest = me?.ingest_url ? new URL(me.ingest_url) : location;
  const origin = ingest.origin;
  // The main address also serves OTLP (/v1/traces, /v1/logs, and gRPC by
  // content type), whatever -otlp-http/-otlp-grpc are set to, so it is
  // the one address that always works.
  const otlpHTTP = origin;
  const [tab, setTab] = useState('php');
  const tabs = [['php', 'PHP / CakePHP'], ['wp', 'WordPress'], ['python', 'Python'], ['logs', 'Trace IDs in logs'], ['agent', 'Server agent']];
  return (
    <>
      <div class="page-head"><h1>Setup</h1><span class="muted small">Send traces, metrics and logs to this server</span></div>
      <p class="muted">Apps send traces with OpenTelemetry. Use an <b>ingest key</b> from <Link href="/settings/keys">Settings → API keys</Link> in place of <code>ulm_YOUR_KEY</code>. Errors, slow requests and 10% of the rest are kept; request rates and latency on the APM page count every request.</p>
      <div class="tabs" role="tablist">
        {tabs.map(([k, l]) => <button role="tab" aria-selected={tab === k} class={tab === k ? 'on' : ''} onClick={() => setTab(k)}>{l}</button>)}
      </div>
      <div class="card editor guide">
        {tab === 'php' && <>
          <h2>PHP 8.0+ (CakePHP, Laravel, plain PHP)</h2>
          <p>1. Install the OpenTelemetry extension and the SDK:</p>
          <Code>{`pecl install opentelemetry          # then add "extension=opentelemetry" to php.ini
composer require open-telemetry/sdk open-telemetry/exporter-otlp \\
  open-telemetry/opentelemetry-auto-pdo open-telemetry/opentelemetry-auto-guzzle`}</Code>
          <p>2. Set these environment variables for PHP-FPM (pool config <code>env[...]</code>) or the web server:</p>
          <Code>{`OTEL_PHP_AUTOLOAD_ENABLED=true
OTEL_SERVICE_NAME=my-shop
OTEL_TRACES_EXPORTER=otlp
OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf
OTEL_EXPORTER_OTLP_ENDPOINT=${otlpHTTP}
OTEL_EXPORTER_OTLP_HEADERS=authorization=Bearer ulm_YOUR_KEY`}</Code>
          <p>3. Laravel: also <code>composer require open-telemetry/opentelemetry-auto-laravel</code>. <b>CakePHP / plain PHP</b> have no auto-instrumentation package, so start the request span at the top of <code>webroot/index.php</code> (after Composer's autoload):</p>
          <Code>{`use OpenTelemetry\\API\\Globals;
use OpenTelemetry\\API\\Trace\\SpanKind;
use OpenTelemetry\\API\\Trace\\StatusCode;

$path = parse_url($_SERVER['REQUEST_URI'] ?? '/', PHP_URL_PATH);
$span = Globals::tracerProvider()->getTracer('app')
    ->spanBuilder($_SERVER['REQUEST_METHOD'] . ' ' . $path)
    ->setSpanKind(SpanKind::KIND_SERVER)
    ->setAttribute('http.request.method', $_SERVER['REQUEST_METHOD'])
    ->setAttribute('url.path', $path)
    ->startSpan();
$scope = $span->activate();
register_shutdown_function(function () use ($span, $scope) {
    $status = http_response_code() ?: 200;
    $span->setAttribute('http.response.status_code', $status);
    if ($status >= 500) { $span->setStatus(StatusCode::STATUS_ERROR); }
    $scope->detach();
    $span->end();
});`}</Code>
          <p class="muted">PDO queries and outgoing HTTP calls appear as child spans. For PHP below 8.0, use access-log APM (the agent with <code>parser: access</code>).</p>
        </>}
        {tab === 'wp' && <>
          <h2>WordPress: the Ulmetry plugin (recommended)</h2>
          <p>Works on any host, shared hosting included (PHP 7.4+, no extension). It sends page timings and PHP errors.</p>
          <p><a class="btn" href="/download/ulmetry-wordpress.zip" download>Download the plugin (.zip)</a> then <b>Plugins → Add New → Upload Plugin</b>, activate it, and under <b>Settings → Ulmetry</b> enter:</p>
          <Code>{`Ingest URL: ${origin}
Ingest key: ulm_YOUR_KEY`}</Code>
          <h2>WordPress with OpenTelemetry (PHP 8.1+, your own server)</h2>
          <p>For full traces (every database query and outgoing call as a span), install the extension as for PHP, then in a folder outside the web root:</p>
          <Code>{`composer require open-telemetry/opentelemetry-auto-wordpress open-telemetry/sdk open-telemetry/exporter-otlp`}</Code>
          <p>Load it before WordPress with <code>auto_prepend_file</code> (php.ini or <code>.user.ini</code>), and set the same environment variables as for PHP:</p>
          <Code>{`auto_prepend_file=/opt/otel-wp/vendor/autoload.php`}</Code>
          <p class="muted">The WordPress package is marked experimental upstream. Access-log APM works on any version as a fallback.</p>
        </>}
        {tab === 'python' && <>
          <h2>Python 3.8+ (FastAPI, Flask, Django, scripts)</h2>
          <Code>{`pip install opentelemetry-distro opentelemetry-exporter-otlp
opentelemetry-bootstrap -a install      # adds instrumentation for installed libraries

OTEL_SERVICE_NAME=my-api \\
OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf \\
OTEL_EXPORTER_OTLP_ENDPOINT=${otlpHTTP} \\
OTEL_EXPORTER_OTLP_HEADERS="authorization=Bearer ulm_YOUR_KEY" \\
opentelemetry-instrument python app.py`}</Code>
          <p class="muted">gRPC works too: <code>OTEL_EXPORTER_OTLP_PROTOCOL=grpc</code> with endpoint <code>{origin}</code> (the same address).</p>
        </>}
        {tab === 'logs' && <>
          <h2>Link logs and traces</h2>
          <p>Write the trace ID into your log lines; the trace page's “View logs” then finds them, and log lines with a <code>trace_id</code> field link back to the trace.</p>
          <p><b>PHP / Monolog</b> — add a processor:</p>
          <Code>{`$logger->pushProcessor(function ($record) {
    $ctx = \\OpenTelemetry\\API\\Trace\\Span::getCurrent()->getContext();
    if ($ctx->isValid()) { $record->extra['trace_id'] = $ctx->getTraceId(); }
    return $record;
});`}</Code>
          <p><b>Python</b> — with JSON logs, enable the logging instrumentation:</p>
          <Code>{`OTEL_PYTHON_LOG_CORRELATION=true      # adds otelTraceID to log records
# JSON formatter: include the trace id as "trace_id"`}</Code>
        </>}
        {tab === 'agent' && <>
          <h2>Server agent (metrics, logs, containers, access-log APM)</h2>
          <Code>{`ULM_SERVER=${origin} ULM_API_KEY=ulm_YOUR_KEY ./ulm-agent -config /etc/ulmetry/agent.yaml`}</Code>
          <p>On a Linux server, the one-line installer sets up the agent as a systemd service (needs a release build of the server):</p>
          <Code>{`curl -sSL ${origin}/install.sh | sudo sh -s ulm_YOUR_KEY`}</Code>
          <p class="muted">Log files, Docker, APM routes and local checks are explained in the manual (<a href="/docs/agents" target="_blank" rel="noopener">Install the agent</a>). Settings below are sent to every agent, so you don’t have to edit files on each server.</p>
        </>}
      </div>
      {tab === 'agent' && <AgentConfig />}
    </>
  );
}
