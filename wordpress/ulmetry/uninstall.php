<?php
/**
 * Removes the plugin's settings and spool folder when it is deleted.
 */
if (!defined('WP_UNINSTALL_PLUGIN')) {
	exit;
}
delete_option('ulmetry_settings');
require_once __DIR__ . '/includes/class-ulmetry-spool.php';
$ulmetry_up = wp_upload_dir(null, false);
(new Ulmetry_Spool(trailingslashit($ulmetry_up['basedir']) . 'ulmetry-spool'))->remove();
