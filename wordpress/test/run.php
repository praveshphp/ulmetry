<?php
/**
 * Tests the plugin's core (payload, spool, sender, collector) outside
 * WordPress, against a running Ulmetry server.
 *
 *   ULMETRY_KEY=ulm_... php -d extension=curl wordpress/test/run.php http://127.0.0.1:8091
 *
 * Prints one line per check and exits 1 if any failed. The harness sends
 * three fake requests (one with a warning, one failing with 500) as
 * service "wp-harness", which the caller can then look up in Ulmetry.
 */

define('ULMETRY_TEST', true);
define('ULMETRY_VERSION', 'test');

$base = __DIR__ . '/../ulmetry/includes/';
require $base . 'class-ulmetry-payload.php';
require $base . 'class-ulmetry-spool.php';
require $base . 'class-ulmetry-sender.php';
require $base . 'class-ulmetry-collector.php';

$url = isset($argv[1]) ? $argv[1] : 'http://127.0.0.1:8091';
$key = getenv('ULMETRY_KEY');
$failed = 0;

function check($name, $ok, $detail = '') {
	global $failed;
	echo ($ok ? 'PASS ' : 'FAIL ') . $name . ($detail !== '' ? " ($detail)" : '') . "\n";
	if (!$ok) {
		$failed++;
	}
}

function tmpdir() {
	$d = sys_get_temp_dir() . '/ulmetry-test-' . uniqid();
	return $d;
}

$settings = array('url' => $url, 'key' => $key, 'service' => 'wp-harness', 'errors' => 1, 'min_level' => 'warning');

// ---- Payload ----
list($sev) = Ulmetry_Payload::severity(E_WARNING);
check('warning maps to severity 13', $sev === 13);
$a = Ulmetry_Payload::attr('n', 5);
check('ints are strings in OTLP/JSON', $a['value'] === array('intValue' => '5'));

// ---- Collector records requests into the spool ----
$spool = new Ulmetry_Spool(tmpdir());
$sender = new Ulmetry_Sender($url, $key);
$requests = array(
	array('method' => 'GET', 'path' => '/shop/product/42/', 'status' => 200, 'queries' => 31, 'route' => '', 'kind' => 'page'),
	array('method' => 'POST', 'path' => '/wp-admin/admin-ajax.php', 'status' => 200, 'route' => '/wp-admin/admin-ajax.php add_to_cart', 'kind' => 'ajax', 'queries' => 12),
	array('method' => 'GET', 'path' => '/checkout/', 'status' => 500, 'queries' => 8, 'route' => '', 'kind' => 'page'),
);
foreach ($requests as $i => $req) {
	$c = new Ulmetry_Collector($settings, $spool, $sender);
	$c->request = $req;
	if ($i === 0) {
		$c->on_error(E_USER_WARNING, 'Ulmetry harness warning: stock count missing', ABSPATH_OR('/var/www/wp-content/plugins/shop/stock.php'), 88);
		$c->on_error(E_USER_NOTICE, 'below the minimum level, not recorded', 'x.php', 1);
	}
	$rec = $c->record($i === 2);
	if ($i === 0) {
		check('warning recorded, notice skipped', count($rec['logs']) === 1);
		check('log carries the request trace ID', $rec['logs'][0]['traceId'] === $rec['span']['traceId']);
	}
	if ($i === 2) {
		check('500 marks the span as an error', isset($rec['span']['status']) && $rec['span']['status']['code'] === 2);
	}
	check("request $i spooled", $spool->append($rec));
}
function ABSPATH_OR($p) { return $p; }

$st = $spool->status();
check('spool holds 3 lines', $st['spool_bytes'] > 0 && count(file($spool->dir() . '/current.jsonl')) === 3);
check('first flush is due (never sent before)', $spool->due());

// ---- Sending ----
if (!$key) {
	check('ULMETRY_KEY set', false, 'set ULMETRY_KEY to an ingest key of the test server');
} else {
	$ok = $spool->flush(function ($records) use ($settings, $sender) {
		return $sender->send(Ulmetry_Payload::exports($records, $settings, array('host' => 'harness.local', 'wp_version' => '6.7')));
	});
	check('flush sent to ' . $url, $ok, $sender->last_error);
	clearstatcache();
	check('spool empty after a successful send', !is_file($spool->dir() . '/current.jsonl') && count($spool->pending()) === 0);
	check('not due again right away', !$spool->due());
}

// ---- Server down: back off, keep the data ----
$down = new Ulmetry_Spool(tmpdir());
$down->append(array('logs' => array(array('body' => array('stringValue' => 'x')))));
$dead = new Ulmetry_Sender('http://127.0.0.1:9', 'k'); // nothing listens on port 9
$t0 = microtime(true);
$ok = $down->flush(function ($records) use ($settings, $dead) {
	return $dead->send(Ulmetry_Payload::exports($records, $settings, array()));
});
check('unreachable server: flush reports failure', !$ok, $dead->last_error);
check('unreachable server: fails within the timeout', microtime(true) - $t0 < Ulmetry_Sender::TIMEOUT + 1.5);
check('unreachable server: batch kept for later', count($down->pending()) === 1);
check('unreachable server: backing off', !$down->due());
$st = $down->status();
check('status shows the backoff', $st['backoff'] > time());

// ---- Bounded: at most MAX_PENDING batches kept ----
$many = new Ulmetry_Spool(tmpdir());
for ($i = 0; $i < Ulmetry_Spool::MAX_PENDING + 3; $i++) {
	$many->append(array('logs' => array()));
	$many->flush(function () { return false; }, time() + $i * 100);
}
check('old batches dropped beyond the limit', count($many->pending()) <= Ulmetry_Spool::MAX_PENDING, count($many->pending()) . ' kept');

// ---- Over the plan limit: dropped, not retried ----
$drop = new Ulmetry_Sender($url, 'ulm_wrong_key');
check('wrong key: treated as handled (no retry storm)', $drop->post('/v1/logs', '{"resourceLogs":[]}') === true, $drop->last_error);

echo $failed ? "\n$failed check(s) failed\n" : "\nall checks passed\n";
exit($failed ? 1 : 0);
