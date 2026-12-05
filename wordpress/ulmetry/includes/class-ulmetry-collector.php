<?php
/**
 * Records the current request (one span) and the PHP errors raised during
 * it (log records), spools them at shutdown, and sends the spool when due.
 */

if (!defined('ABSPATH') && !defined('ULMETRY_TEST')) {
	exit;
}

class Ulmetry_Collector {
	const MAX_ERRORS = 20;   // per request; a loop of warnings must not flood the spool
	const MAX_MSG    = 4096;

	private $settings;
	private $spool;
	private $sender;
	private $start;
	private $trace_id;
	private $span_id;
	private $errors = array();
	private $prev_handler;
	private $min_errno;
	/** @var array Request facts (tests set them; WordPress fills them in). */
	public $request = array();

	public function __construct(array $settings, Ulmetry_Spool $spool, Ulmetry_Sender $sender) {
		$this->settings  = $settings;
		$this->spool     = $spool;
		$this->sender    = $sender;
		$this->start     = isset($_SERVER['REQUEST_TIME_FLOAT']) ? (float) $_SERVER['REQUEST_TIME_FLOAT'] : microtime(true);
		$this->trace_id  = Ulmetry_Payload::id(16);
		$this->span_id   = Ulmetry_Payload::id(8);
		$this->min_errno = self::min_level($settings['min_level']);
	}

	/** Lowest error level recorded: "error", "warning" (default) or "notice". */
	private static function min_level($name) {
		switch ($name) {
			case 'error':
				return 17; // OTLP severity numbers
			case 'notice':
				return 5;
			default:
				return 13;
		}
	}

	public function start() {
		if (!empty($this->settings['errors'])) {
			// Chain to the previous handler and return false, so PHP and other
			// plugins still handle the error as before.
			$this->prev_handler = set_error_handler(array($this, 'on_error'));
		}
		register_shutdown_function(array($this, 'on_shutdown'));
	}

	/** set_error_handler callback. */
	public function on_error($errno, $errstr, $errfile = '', $errline = 0) {
		$this->add_error($errno, $errstr, $errfile, $errline);
		if ($this->prev_handler) {
			return call_user_func($this->prev_handler, $errno, $errstr, $errfile, $errline);
		}
		return false;
	}

	public function add_error($errno, $errstr, $errfile, $errline) {
		list($sev, $text) = Ulmetry_Payload::severity($errno);
		if ($sev < $this->min_errno || count($this->errors) >= self::MAX_ERRORS) {
			return;
		}
		// Paths are shown relative to the WordPress folder, like PHP's log.
		$file = defined('ABSPATH') ? str_replace(ABSPATH, '', (string) $errfile) : (string) $errfile;
		$msg  = Ulmetry_Payload::level_name($errno) . ': ' . $errstr . ' in ' . $file . ':' . (int) $errline;
		$this->errors[] = array(
			'timeUnixNano'   => sprintf('%.0f', microtime(true) * 1e9),
			'severityNumber' => $sev,
			'severityText'   => $text,
			'body'           => array('stringValue' => substr($msg, 0, self::MAX_MSG)),
			'traceId'        => $this->trace_id,
			'spanId'         => $this->span_id,
			'attributes'     => array(
				Ulmetry_Payload::attr('code.filepath', $file),
				Ulmetry_Payload::attr('code.lineno', (int) $errline),
			),
		);
	}

	/** Shutdown: catch a fatal error, spool the request, send if due. */
	public function on_shutdown() {
		$last = error_get_last();
		$fatal = $last && in_array($last['type'], array(E_ERROR, E_PARSE, E_CORE_ERROR, E_COMPILE_ERROR), true);
		if ($fatal && !empty($this->settings['errors'])) {
			$this->add_error($last['type'], $last['message'], $last['file'], $last['line']);
		}
		$this->spool->append($this->record($fatal));
		if (!$this->spool->due()) {
			return;
		}
		// Finish the visitor's response first (PHP-FPM), so sending never
		// adds to their wait.
		if (function_exists('fastcgi_finish_request')) {
			@fastcgi_finish_request();
		}
		$this->flush();
	}

	/** Sends the spool now. */
	public function flush() {
		$settings = $this->settings;
		$sender   = $this->sender;
		$env      = $this->env();
		return $this->spool->flush(function ($records) use ($settings, $sender, $env) {
			return $sender->send(Ulmetry_Payload::exports($records, $settings, $env));
		});
	}

	/** Facts about the site for the resource attributes. */
	private function env() {
		$host = function_exists('home_url') ? (string) wp_parse_url(home_url(), PHP_URL_HOST) : '';
		return array(
			'host'       => $host,
			'wp_version' => isset($GLOBALS['wp_version']) ? $GLOBALS['wp_version'] : '',
		);
	}

	/** The request as one SERVER span plus its error log records. */
	public function record($fatal = false) {
		$r      = $this->request_facts();
		$end    = microtime(true);
		$status = $fatal && $r['status'] < 500 ? 500 : $r['status'];
		$attrs  = array(
			Ulmetry_Payload::attr('http.request.method', $r['method']),
			Ulmetry_Payload::attr('url.path', $r['path']),
			Ulmetry_Payload::attr('http.response.status_code', $status),
			Ulmetry_Payload::attr('process.memory.peak', memory_get_peak_usage(true)),
		);
		if ($r['route'] !== '') {
			$attrs[] = Ulmetry_Payload::attr('http.route', $r['route']);
		}
		if ($r['queries'] > 0) {
			$attrs[] = Ulmetry_Payload::attr('db.query_count', $r['queries']);
		}
		if ($r['kind'] !== '') {
			$attrs[] = Ulmetry_Payload::attr('wordpress.request', $r['kind']);
		}
		$span = array(
			'traceId'           => $this->trace_id,
			'spanId'            => $this->span_id,
			'name'              => $r['method'] . ' ' . ($r['route'] !== '' ? $r['route'] : $r['path']),
			'kind'              => 2, // SERVER
			'startTimeUnixNano' => sprintf('%.0f', $this->start * 1e9),
			'endTimeUnixNano'   => sprintf('%.0f', $end * 1e9),
			'attributes'        => $attrs,
		);
		if ($status >= 500) {
			$span['status'] = array('code' => 2, 'message' => $fatal ? 'PHP fatal error' : 'HTTP ' . $status);
		}
		return array('span' => $span, 'logs' => $this->errors);
	}

	/** Method, path, status, route and query count of this request. */
	private function request_facts() {
		$r = array_merge(array(
			'method'  => isset($_SERVER['REQUEST_METHOD']) ? strtoupper($_SERVER['REQUEST_METHOD']) : 'GET',
			'path'    => '/',
			'status'  => 200,
			'route'   => '',
			'queries' => 0,
			'kind'    => '',
		), $this->request);
		if (!isset($this->request['path']) && isset($_SERVER['REQUEST_URI'])) {
			$p         = parse_url($_SERVER['REQUEST_URI'], PHP_URL_PATH);
			$r['path'] = $p ? $p : '/';
		}
		if (!isset($this->request['status'])) {
			$code        = http_response_code();
			$r['status'] = is_int($code) && $code > 0 ? $code : 200;
		}
		if (!isset($this->request['queries']) && isset($GLOBALS['wpdb']) && isset($GLOBALS['wpdb']->num_queries)) {
			$r['queries'] = (int) $GLOBALS['wpdb']->num_queries;
		}
		if (!isset($this->request['route'])) {
			list($r['route'], $r['kind']) = $this->wp_route($r['path']);
		}
		return $r;
	}

	/**
	 * A stable route name for WordPress's own endpoints (the server
	 * normalises ordinary page paths like /blog/123/ itself).
	 */
	private function wp_route($path) {
		if (defined('REST_REQUEST') && REST_REQUEST && isset($GLOBALS['wp']->query_vars['rest_route'])) {
			// The registered REST route pattern would be ideal; the namespace
			// plus first segment keeps the number of routes small.
			$parts = array_slice(explode('/', trim($GLOBALS['wp']->query_vars['rest_route'], '/')), 0, 3);
			return array('/wp-json/' . implode('/', $parts), 'rest');
		}
		if (function_exists('wp_doing_ajax') && wp_doing_ajax()) {
			$action = isset($_REQUEST['action']) ? preg_replace('/[^a-z0-9_\-]/i', '', (string) $_REQUEST['action']) : '';
			return array('/wp-admin/admin-ajax.php' . ($action !== '' ? ' ' . substr($action, 0, 64) : ''), 'ajax');
		}
		if (function_exists('wp_doing_cron') && wp_doing_cron()) {
			return array('/wp-cron.php', 'cron');
		}
		if (function_exists('is_admin') && is_admin()) {
			$page = basename($path);
			return array('/wp-admin/' . ($page !== '' && $page !== 'wp-admin' ? $page : 'index.php'), 'admin');
		}
		return array('', 'page');
	}
}
