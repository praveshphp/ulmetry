<?php
/**
 * The spool: requests append one JSON line each; a flush takes the whole
 * file at once. File locks keep concurrent PHP workers from mixing lines
 * or flushing twice. Plain files work on every host (no shared memory, no
 * database writes per page view).
 */

if (!defined('ABSPATH') && !defined('ULMETRY_TEST')) {
	exit;
}

class Ulmetry_Spool {
	const FLUSH_EVERY   = 10;        // seconds between sends
	const FLUSH_SIZE    = 262144;    // or as soon as the spool reaches 256 KB
	const MAX_SPOOL     = 4194304;   // stop recording beyond 4 MB (server away for long)
	const MAX_PENDING   = 5;         // unsent batches kept while the server is away
	const BACKOFF       = 60;        // seconds to wait after a failed send

	private $dir;

	public function __construct($dir) {
		$this->dir = rtrim($dir, '/\\');
	}

	public function dir() {
		return $this->dir;
	}

	/** Creates the folder, closed to web visitors. */
	private function ensure_dir() {
		if (is_dir($this->dir)) {
			return true;
		}
		if (!@mkdir($this->dir, 0755, true)) {
			return false;
		}
		@file_put_contents($this->dir . '/index.php', "<?php // Silence is golden.\n");
		@file_put_contents($this->dir . '/.htaccess', "Require all denied\nDeny from all\n");
		return true;
	}

	private function path($name) {
		return $this->dir . '/' . $name;
	}

	/** Appends one record (an array) as a JSON line. */
	public function append(array $record) {
		if (!$this->ensure_dir()) {
			return false;
		}
		$file = $this->path('current.jsonl');
		if (@filesize($file) > self::MAX_SPOOL) {
			return false; // server unreachable for a long time: drop new data, not the site
		}
		$line = json_encode($record, JSON_UNESCAPED_SLASHES | JSON_PARTIAL_OUTPUT_ON_ERROR);
		if ($line === false) {
			return false;
		}
		// LOCK_EX with FILE_APPEND: one whole line per write, even with
		// many PHP workers writing at once.
		return @file_put_contents($file, $line . "\n", FILE_APPEND | LOCK_EX) !== false;
	}

	/** Whether it is time to send (and not backing off after a failure). */
	public function due($now = null) {
		$now  = $now === null ? time() : $now;
		$file = $this->path('current.jsonl');
		clearstatcache();
		$pending = $this->pending();
		if (!is_file($file) && !$pending) {
			return false;
		}
		if ($now < (int) @file_get_contents($this->path('backoff'))) {
			return false;
		}
		$last = (int) @filemtime($this->path('last-flush'));
		return $pending || @filesize($file) >= self::FLUSH_SIZE || $now - $last >= self::FLUSH_EVERY;
	}

	/** Unsent batch files, oldest first. */
	public function pending() {
		$list = glob($this->path('batch-*.jsonl'));
		if (!$list) {
			return array();
		}
		sort($list);
		return $list;
	}

	/**
	 * Sends the spool with $send(records): the current file becomes a batch
	 * (atomic rename), then every batch is sent, oldest first. $send returns
	 * true when the server took (or deliberately refused) the data. Only one
	 * worker flushes at a time; the others return at once.
	 */
	public function flush(callable $send, $now = null) {
		$now = $now === null ? time() : $now;
		if (!$this->ensure_dir()) {
			return false;
		}
		$lock = @fopen($this->path('flush.lock'), 'c');
		if (!$lock || !flock($lock, LOCK_EX | LOCK_NB)) {
			return false; // someone else is flushing
		}
		@touch($this->path('last-flush'), $now);
		$current = $this->path('current.jsonl');
		if (is_file($current)) {
			// Batch names sort by time; uniqid separates batches in one second.
			@rename($current, $this->path(sprintf('batch-%010d-%s.jsonl', $now, uniqid())));
		}
		$batches = $this->pending();
		// Keep only the newest few while the server is away.
		while (count($batches) > self::MAX_PENDING) {
			@unlink(array_shift($batches));
		}
		$ok = true;
		foreach ($batches as $batch) {
			$records = $this->read($batch);
			if ($records && !call_user_func($send, $records)) {
				@file_put_contents($this->path('backoff'), (string) ($now + self::BACKOFF));
				$ok = false;
				break;
			}
			@unlink($batch);
		}
		if ($ok) {
			@unlink($this->path('backoff'));
		}
		flock($lock, LOCK_UN);
		fclose($lock);
		return $ok;
	}

	/** Reads a batch file into records (skipping broken lines). */
	private function read($file) {
		$out = array();
		$fh  = @fopen($file, 'r');
		if (!$fh) {
			return $out;
		}
		while (($line = fgets($fh)) !== false) {
			$r = json_decode($line, true);
			if (is_array($r)) {
				$out[] = $r;
			}
		}
		fclose($fh);
		return $out;
	}

	/** Status for the settings page. */
	public function status() {
		$file = $this->path('current.jsonl');
		return array(
			'spool_bytes' => is_file($file) ? (int) filesize($file) : 0,
			'pending'     => count($this->pending()),
			'last_flush'  => (int) @filemtime($this->path('last-flush')),
			'backoff'     => (int) @file_get_contents($this->path('backoff')),
		);
	}

	/** Removes the folder (uninstall). */
	public function remove() {
		foreach ((array) glob($this->path('*')) as $f) {
			@unlink($f);
		}
		@unlink($this->path('.htaccess'));
		@rmdir($this->dir);
	}
}
