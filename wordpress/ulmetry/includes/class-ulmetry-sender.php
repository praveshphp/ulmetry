<?php
/**
 * Sends OTLP/JSON exports to the Ulmetry server: /v1/traces and /v1/logs
 * with the ingest key. Uses WordPress's HTTP API when available (it
 * honours proxy settings), else curl.
 */

if (!defined('ABSPATH') && !defined('ULMETRY_TEST')) {
	exit;
}

class Ulmetry_Sender {
	const TIMEOUT = 3; // seconds; a slow server must not hold PHP workers

	private $base;
	private $key;
	/** @var string Last error, for the settings page. */
	public $last_error = '';

	public function __construct($url, $key) {
		$this->base = rtrim(trim($url), '/');
		$this->key  = trim($key);
	}

	/**
	 * Posts one export. Returns true when the server accepted it, and also
	 * when it refused it on purpose (over the plan limit, suspended, bad
	 * data): retrying those would never succeed. False means "try later".
	 */
	public function post($path, $json) {
		if ($json === null || $json === '') {
			return true;
		}
		list($code, $headers, $body, $err) = $this->request($this->base . $path, $json);
		if ($err !== '') {
			$this->last_error = $err;
			return false;
		}
		if ($code >= 200 && $code < 300) {
			$this->last_error = '';
			return true;
		}
		$this->last_error = 'HTTP ' . $code . ': ' . substr(trim((string) $body), 0, 200);
		if ($code === 401) {
			return true; // wrong key: data is dropped until the key is fixed (settings page shows it)
		}
		$drop = isset($headers['ulm-drop']) && $headers['ulm-drop'] === '1';
		if ($drop || $code === 400 || $code === 403 || $code === 413) {
			return true;
		}
		return false; // 429 without Ulm-Drop, 5xx: try again later
	}

	/** Sends both exports; true only if both were handled. */
	public function send(array $exports) {
		list($traces, $logs) = $exports;
		$ok1 = $this->post('/v1/traces', $traces);
		$ok2 = $this->post('/v1/logs', $logs);
		return $ok1 && $ok2;
	}

	/** Returns array(status, headers (lower-case keys), body, error). */
	private function request($url, $json) {
		$headers = array(
			'Content-Type'  => 'application/json',
			'Authorization' => 'Bearer ' . $this->key,
		);
		if (function_exists('wp_remote_post')) {
			$res = wp_remote_post($url, array(
				'timeout'    => self::TIMEOUT,
				'headers'    => $headers,
				'body'       => $json,
				'user-agent' => 'ulmetry-wordpress/' . (defined('ULMETRY_VERSION') ? ULMETRY_VERSION : 'dev'),
			));
			if (is_wp_error($res)) {
				return array(0, array(), '', $res->get_error_message());
			}
			$h = array();
			foreach ((array) wp_remote_retrieve_headers($res) as $k => $v) {
				$h[strtolower($k)] = is_array($v) ? end($v) : (string) $v;
			}
			return array((int) wp_remote_retrieve_response_code($res), $h, wp_remote_retrieve_body($res), '');
		}
		if (!function_exists('curl_init')) {
			return array(0, array(), '', 'neither the WordPress HTTP API nor curl is available');
		}
		$h  = array();
		$ch = curl_init($url);
		$lines = array();
		foreach ($headers as $k => $v) {
			$lines[] = $k . ': ' . $v;
		}
		curl_setopt_array($ch, array(
			CURLOPT_POST           => true,
			CURLOPT_POSTFIELDS     => $json,
			CURLOPT_HTTPHEADER     => $lines,
			CURLOPT_RETURNTRANSFER => true,
			CURLOPT_TIMEOUT        => self::TIMEOUT,
			CURLOPT_CONNECTTIMEOUT => 2,
			CURLOPT_HEADERFUNCTION => function ($c, $line) use (&$h) {
				$parts = explode(':', $line, 2);
				if (count($parts) === 2) {
					$h[strtolower(trim($parts[0]))] = trim($parts[1]);
				}
				return strlen($line);
			},
		));
		$body = curl_exec($ch);
		$err  = $body === false ? curl_error($ch) : '';
		$code = (int) curl_getinfo($ch, CURLINFO_HTTP_CODE);
		if (PHP_VERSION_ID < 80000) {
			curl_close($ch); // a no-op since PHP 8.0, deprecated in 8.5
		}
		return array($code, $h, (string) $body, $err);
	}
}
