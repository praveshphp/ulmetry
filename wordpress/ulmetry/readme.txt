=== Ulmetry ===
Contributors: ulmetry
Tags: monitoring, apm, performance, errors, opentelemetry
Requires at least: 5.6
Tested up to: 6.7
Requires PHP: 7.4
Stable tag: 0.8.0
License: MIT

Page timings and PHP errors from your WordPress site in Ulmetry, without slowing it down.

== Description ==

Ulmetry monitors servers, apps and websites. This plugin sends, from your site:

* every request's method, path, status code, duration and number of database queries (shown under APM: request rate, errors, latency, slowest routes, and a trace for slow or failed requests);
* PHP fatal errors, warnings and (optionally) notices, linked to the request they happened in (shown under Logs).

It works on shared hosting: plain PHP, no extension. Data is collected in a small file and sent about every ten seconds in one request, after the visitor's page is finished where the host allows it. If your Ulmetry server is unreachable, sending pauses and nothing on the site slows down.

== Installation ==

1. In Ulmetry, create an ingest key (Settings → API keys).
2. Upload the zip under Plugins → Add New → Upload Plugin, and activate it.
3. Under Settings → Ulmetry, enter your Ulmetry ingest address and the key, and press "Send a test".

To keep the key out of the database, put it in wp-config.php instead:

    define('ULMETRY_URL', 'https://ingest.example.com');
    define('ULMETRY_KEY', 'ulm_…');
    define('ULMETRY_SERVICE', 'my-shop');   // optional: the name shown in APM (default: the site's host name)

== Changelog ==

= 0.8.0 =
* First release.
