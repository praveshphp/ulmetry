<?php
/**
 * Plugin Name:       Ulmetry
 * Plugin URI:        https://github.com/praveshphp/ulmetry
 * Description:       Sends page timings and PHP errors to your Ulmetry server (OpenTelemetry), without slowing pages down. Works on shared hosting.
 * Version:           0.8.0
 * Requires at least: 5.6
 * Requires PHP:      7.4
 * Author:            Ulmetry
 * License:           MIT
 * Text Domain:       ulmetry
 *
 * How it works: every request records one "span" (method, path, status,
 * duration, database query count) and any PHP warnings or errors. They are
 * appended to a small spool file in wp-content/uploads; about every ten
 * seconds one request sends the spool as a single OpenTelemetry export,
 * after the visitor's response is finished where PHP-FPM allows it. If
 * the Ulmetry server is unreachable, sending pauses for a minute and the
 * data waits (up to a few batches) instead of slowing the site.
 */

if (!defined('ABSPATH')) {
	exit; // loaded outside WordPress
}

define('ULMETRY_VERSION', '0.8.0');
define('ULMETRY_DIR', __DIR__);

require_once ULMETRY_DIR . '/includes/class-ulmetry-payload.php';
require_once ULMETRY_DIR . '/includes/class-ulmetry-spool.php';
require_once ULMETRY_DIR . '/includes/class-ulmetry-sender.php';
require_once ULMETRY_DIR . '/includes/class-ulmetry-collector.php';
require_once ULMETRY_DIR . '/includes/class-ulmetry-settings.php';

/**
 * Settings, with wp-config.php constants taking precedence (so the key can
 * stay out of the database): ULMETRY_URL, ULMETRY_KEY, ULMETRY_SERVICE.
 */
function ulmetry_settings() {
	$saved = get_option('ulmetry_settings', array());
	if (!is_array($saved)) {
		$saved = array();
	}
	$s = array_merge(array(
		'url'       => '',
		'key'       => '',
		'service'   => '',
		'errors'    => 1,
		'min_level' => 'warning',
	), $saved);
	if (defined('ULMETRY_URL')) {
		$s['url'] = ULMETRY_URL;
	}
	if (defined('ULMETRY_KEY')) {
		$s['key'] = ULMETRY_KEY;
	}
	if (defined('ULMETRY_SERVICE')) {
		$s['service'] = ULMETRY_SERVICE;
	}
	if ($s['service'] === '') {
		$host         = wp_parse_url(home_url(), PHP_URL_HOST);
		$s['service'] = $host ? $host : 'wordpress';
	}
	return $s;
}

/** The spool folder inside uploads (writable on every host). */
function ulmetry_spool() {
	$up = wp_upload_dir(null, false);
	return new Ulmetry_Spool(trailingslashit($up['basedir']) . 'ulmetry-spool');
}

function ulmetry_boot() {
	$s = ulmetry_settings();
	if (is_admin()) {
		Ulmetry_Settings::register();
	}
	if ($s['url'] === '' || $s['key'] === '') {
		return; // not set up yet: record nothing
	}
	$collector = new Ulmetry_Collector($s, ulmetry_spool(), new Ulmetry_Sender($s['url'], $s['key']));
	$collector->start();
}

// Start as early as a normal plugin can, so errors in themes and other
// plugins are caught too.
ulmetry_boot();
