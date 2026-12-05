<?php
/**
 * Settings → Ulmetry: the server address and ingest key, what to record,
 * a "Send a test" button and the sending status.
 */

if (!defined('ABSPATH')) {
	exit;
}

class Ulmetry_Settings {
	public static function register() {
		add_action('admin_menu', array(__CLASS__, 'menu'));
		add_action('admin_init', array(__CLASS__, 'init'));
		add_action('admin_post_ulmetry_test', array(__CLASS__, 'send_test'));
		add_filter('plugin_action_links_' . plugin_basename(ULMETRY_DIR . '/ulmetry.php'), array(__CLASS__, 'links'));
	}

	public static function links($links) {
		array_unshift($links, '<a href="' . esc_url(admin_url('options-general.php?page=ulmetry')) . '">' . esc_html__('Settings', 'ulmetry') . '</a>');
		return $links;
	}

	public static function menu() {
		add_options_page('Ulmetry', 'Ulmetry', 'manage_options', 'ulmetry', array(__CLASS__, 'page'));
	}

	public static function init() {
		register_setting('ulmetry', 'ulmetry_settings', array('sanitize_callback' => array(__CLASS__, 'sanitize')));
	}

	public static function sanitize($in) {
		$in  = is_array($in) ? $in : array();
		$old = get_option('ulmetry_settings', array());
		$out = array(
			'url'       => esc_url_raw(trim(isset($in['url']) ? $in['url'] : '')),
			'service'   => sanitize_text_field(isset($in['service']) ? $in['service'] : ''),
			'errors'    => empty($in['errors']) ? 0 : 1,
			'min_level' => in_array(isset($in['min_level']) ? $in['min_level'] : '', array('error', 'warning', 'notice'), true) ? $in['min_level'] : 'warning',
		);
		// An empty key field keeps the saved key (it is never shown back).
		$key        = isset($in['key']) ? trim($in['key']) : '';
		$out['key'] = $key !== '' ? sanitize_text_field($key) : (isset($old['key']) ? $old['key'] : '');
		return $out;
	}

	public static function page() {
		if (!current_user_can('manage_options')) {
			return;
		}
		$s      = ulmetry_settings();
		$status = ulmetry_spool()->status();
		$test   = isset($_GET['ulmetry_test']) ? sanitize_text_field(wp_unslash($_GET['ulmetry_test'])) : '';
		?>
		<div class="wrap">
			<h1>Ulmetry</h1>
			<p><?php esc_html_e('Sends page timings and PHP errors from this site to your Ulmetry server. Copy the address and an ingest key from Ulmetry (Settings → API keys).', 'ulmetry'); ?></p>
			<?php if ($test === 'ok') : ?>
				<div class="notice notice-success"><p><?php esc_html_e('Test sent: look for "Ulmetry test" under Logs in Ulmetry.', 'ulmetry'); ?></p></div>
			<?php elseif ($test !== '') : ?>
				<div class="notice notice-error"><p><?php echo esc_html(sprintf(__('The test failed: %s', 'ulmetry'), $test)); ?></p></div>
			<?php endif; ?>
			<form method="post" action="options.php">
				<?php settings_fields('ulmetry'); ?>
				<table class="form-table" role="presentation">
					<tr>
						<th scope="row"><label for="ulmetry-url"><?php esc_html_e('Ingest URL', 'ulmetry'); ?></label></th>
						<td>
							<input id="ulmetry-url" class="regular-text" name="ulmetry_settings[url]" value="<?php echo esc_attr($s['url']); ?>" placeholder="https://ingest.example.com" <?php disabled(defined('ULMETRY_URL')); ?>>
							<?php if (defined('ULMETRY_URL')) : ?><p class="description"><?php esc_html_e('Set in wp-config.php (ULMETRY_URL).', 'ulmetry'); ?></p><?php endif; ?>
						</td>
					</tr>
					<tr>
						<th scope="row"><label for="ulmetry-key"><?php esc_html_e('Ingest key', 'ulmetry'); ?></label></th>
						<td>
							<input id="ulmetry-key" class="regular-text" type="password" autocomplete="off" name="ulmetry_settings[key]" value="" placeholder="<?php echo $s['key'] !== '' ? esc_attr__('saved (leave empty to keep it)', 'ulmetry') : 'ulm_…'; ?>" <?php disabled(defined('ULMETRY_KEY')); ?>>
							<p class="description"><?php esc_html_e('To keep the key out of the database, add define(\'ULMETRY_KEY\', \'ulm_…\'); to wp-config.php instead.', 'ulmetry'); ?></p>
						</td>
					</tr>
					<tr>
						<th scope="row"><label for="ulmetry-service"><?php esc_html_e('Service name', 'ulmetry'); ?></label></th>
						<td><input id="ulmetry-service" class="regular-text" name="ulmetry_settings[service]" value="<?php echo esc_attr($s['service']); ?>">
							<p class="description"><?php esc_html_e('How this site is listed in APM. Defaults to the site\'s host name.', 'ulmetry'); ?></p></td>
					</tr>
					<tr>
						<th scope="row"><?php esc_html_e('PHP errors', 'ulmetry'); ?></th>
						<td>
							<label><input type="checkbox" name="ulmetry_settings[errors]" value="1" <?php checked(!empty($s['errors'])); ?>> <?php esc_html_e('Send PHP errors and warnings to Logs', 'ulmetry'); ?></label><br>
							<label for="ulmetry-level"><?php esc_html_e('From level', 'ulmetry'); ?></label>
							<select id="ulmetry-level" name="ulmetry_settings[min_level]">
								<?php foreach (array('error' => __('Errors only', 'ulmetry'), 'warning' => __('Warnings and errors', 'ulmetry'), 'notice' => __('Notices, deprecations and up', 'ulmetry')) as $v => $label) : ?>
									<option value="<?php echo esc_attr($v); ?>" <?php selected($s['min_level'], $v); ?>><?php echo esc_html($label); ?></option>
								<?php endforeach; ?>
							</select>
						</td>
					</tr>
				</table>
				<?php submit_button(); ?>
			</form>

			<h2><?php esc_html_e('Status', 'ulmetry'); ?></h2>
			<ul>
				<li><?php echo esc_html(sprintf(__('Last send: %s', 'ulmetry'), $status['last_flush'] ? human_time_diff($status['last_flush']) . ' ' . __('ago', 'ulmetry') : __('never', 'ulmetry'))); ?></li>
				<li><?php echo esc_html(sprintf(__('Waiting to send: %1$s KB, %2$d batch(es)', 'ulmetry'), number_format_i18n($status['spool_bytes'] / 1024, 1), $status['pending'])); ?></li>
				<?php if ($status['backoff'] > time()) : ?>
					<li><strong><?php esc_html_e('The server could not be reached; sending pauses for a minute and retries.', 'ulmetry'); ?></strong></li>
				<?php endif; ?>
			</ul>
			<form method="post" action="<?php echo esc_url(admin_url('admin-post.php')); ?>">
				<input type="hidden" name="action" value="ulmetry_test">
				<?php wp_nonce_field('ulmetry_test'); ?>
				<?php submit_button(__('Send a test', 'ulmetry'), 'secondary', 'submit', false, $s['url'] === '' || $s['key'] === '' ? array('disabled' => 'disabled') : array()); ?>
			</form>
		</div>
		<?php
	}

	/** Sends one log record right away and reports the result. */
	public static function send_test() {
		if (!current_user_can('manage_options')) {
			wp_die(esc_html__('Not allowed.', 'ulmetry'));
		}
		check_admin_referer('ulmetry_test');
		$s      = ulmetry_settings();
		$sender = new Ulmetry_Sender($s['url'], $s['key']);
		$record = array('logs' => array(array(
			'timeUnixNano'   => sprintf('%.0f', microtime(true) * 1e9),
			'severityNumber' => 9,
			'severityText'   => 'INFO',
			'body'           => array('stringValue' => 'Ulmetry test from ' . home_url()),
		)));
		$env = array('host' => (string) wp_parse_url(home_url(), PHP_URL_HOST), 'wp_version' => get_bloginfo('version'));
		$ok  = $sender->post('/v1/logs', Ulmetry_Payload::exports(array($record), $s, $env)[1]);
		$res = $ok && $sender->last_error === '' ? 'ok' : ($sender->last_error !== '' ? $sender->last_error : 'unknown error');
		wp_safe_redirect(add_query_arg('ulmetry_test', rawurlencode($res), admin_url('options-general.php?page=ulmetry')));
		exit;
	}
}
