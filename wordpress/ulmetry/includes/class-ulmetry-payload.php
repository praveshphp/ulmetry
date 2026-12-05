<?php
/**
 * Builds OpenTelemetry (OTLP/JSON) exports from recorded requests. Pure
 * PHP with no WordPress calls, so it can be tested on its own.
 */

if (!defined('ABSPATH') && !defined('ULMETRY_TEST')) {
	exit;
}

class Ulmetry_Payload {
	/** Random hex ID of $bytes bytes (16 for traces, 8 for spans). */
	public static function id($bytes) {
		return bin2hex(random_bytes($bytes));
	}

	/** An OTLP attribute (string, int, float or bool value). */
	public static function attr($key, $value) {
		if (is_bool($value)) {
			$v = array('boolValue' => $value);
		} elseif (is_int($value)) {
			$v = array('intValue' => (string) $value); // 64-bit ints are strings in OTLP/JSON
		} elseif (is_float($value)) {
			$v = array('doubleValue' => $value);
		} else {
			$v = array('stringValue' => (string) $value);
		}
		return array('key' => $key, 'value' => $v);
	}

	/**
	 * Severity number and text for a PHP error level (OTLP numbers: 5 debug,
	 * 9 info, 13 warn, 17 error, 21 fatal).
	 */
	public static function severity($errno) {
		switch ($errno) {
			case E_ERROR:
			case E_PARSE:
			case E_CORE_ERROR:
			case E_COMPILE_ERROR:
				return array(21, 'FATAL');
			case E_USER_ERROR:
			case E_RECOVERABLE_ERROR:
				return array(17, 'ERROR');
			case E_WARNING:
			case E_USER_WARNING:
			case E_CORE_WARNING:
			case E_COMPILE_WARNING:
				return array(13, 'WARN');
			case E_NOTICE:
			case E_USER_NOTICE:
				return array(9, 'INFO');
			default: // deprecations, strict standards
				return array(5, 'DEBUG');
		}
	}

	/** PHP's own name for an error level ("PHP Warning"). */
	public static function level_name($errno) {
		$names = array(
			E_ERROR => 'Fatal error', E_PARSE => 'Parse error', E_CORE_ERROR => 'Fatal error',
			E_COMPILE_ERROR => 'Fatal error', E_USER_ERROR => 'Fatal error', E_RECOVERABLE_ERROR => 'Recoverable fatal error',
			E_WARNING => 'Warning', E_USER_WARNING => 'Warning', E_CORE_WARNING => 'Warning', E_COMPILE_WARNING => 'Warning',
			E_NOTICE => 'Notice', E_USER_NOTICE => 'Notice', E_DEPRECATED => 'Deprecated', E_USER_DEPRECATED => 'Deprecated',
		);
		return 'PHP ' . (isset($names[$errno]) ? $names[$errno] : 'Error');
	}

	/** Resource attributes shared by spans and logs. */
	public static function resource(array $settings, array $env) {
		$attrs = array(
			self::attr('service.name', $settings['service']),
			self::attr('telemetry.sdk.name', 'ulmetry-wordpress'),
			self::attr('telemetry.sdk.version', defined('ULMETRY_VERSION') ? ULMETRY_VERSION : 'dev'),
			self::attr('telemetry.sdk.language', 'php'),
			self::attr('process.runtime.version', PHP_VERSION),
		);
		if (!empty($env['host'])) {
			$attrs[] = self::attr('host.name', $env['host']);
		}
		if (!empty($env['wp_version'])) {
			$attrs[] = self::attr('wordpress.version', $env['wp_version']);
		}
		return array('attributes' => $attrs);
	}

	/**
	 * Turns spooled records into one traces export and one logs export.
	 * Each record: {span: {...}, logs: [...]}, as made by
	 * Ulmetry_Collector::record(). Returns array(tracesJson|null, logsJson|null).
	 */
	public static function exports(array $records, array $settings, array $env) {
		$scope    = array('name' => 'ulmetry-wordpress', 'version' => defined('ULMETRY_VERSION') ? ULMETRY_VERSION : 'dev');
		$resource = self::resource($settings, $env);
		$spans    = array();
		$logs     = array();
		foreach ($records as $r) {
			if (!empty($r['span'])) {
				$spans[] = $r['span'];
			}
			if (!empty($r['logs'])) {
				foreach ($r['logs'] as $l) {
					$logs[] = $l;
				}
			}
		}
		$traces = null;
		if ($spans) {
			$traces = json_encode(array('resourceSpans' => array(array(
				'resource'   => $resource,
				'scopeSpans' => array(array('scope' => $scope, 'spans' => $spans)),
			))), JSON_UNESCAPED_SLASHES | JSON_PARTIAL_OUTPUT_ON_ERROR);
		}
		$logsJson = null;
		if ($logs) {
			$logsJson = json_encode(array('resourceLogs' => array(array(
				'resource'  => $resource,
				'scopeLogs' => array(array('scope' => $scope, 'logRecords' => $logs)),
			))), JSON_UNESCAPED_SLASHES | JSON_PARTIAL_OUTPUT_ON_ERROR);
		}
		return array($traces, $logsJson);
	}
}
