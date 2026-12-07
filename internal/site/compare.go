package site

// comparisons are the "Ulmetry vs X" pages (/compare/<key>). Each one is
// off until the super-admin turns it on in Admin → Website, after reading
// it: other products change their plans, so the claims here stay general
// and every page says when it was last checked.
//
// Keep every claim true and fair. When a competitor is the better choice,
// the page says so.
var comparisons = map[string]comparison{
	"datadog": {
		Name:  "Datadog",
		Title: "Ulmetry vs Datadog",
		Lede:  "Datadog is a large monitoring platform with hundreds of integrations. Ulmetry covers the core of it (server metrics, logs, APM, uptime and alerts) for people who run a handful to a few hundred Linux servers and want one simple bill.",
		Rows: []compareRow{
			{"Hosted for you", "Yes", "Yes"},
			{"Run it on your own server", "Yes, one program with storage built in", "No, cloud only"},
			{"How you pay", "One plan: a monthly fee plus hosts, log gigabytes and trace spans", "Each product (infrastructure, logs, APM, synthetics and more) is priced on its own"},
			{"Server metrics and Docker", "Yes, Linux", "Yes, Linux, Windows, Kubernetes and more"},
			{"Logs with live tail", "Yes", "Yes"},
			{"APM from access logs, no code changes", "Yes: Nginx, Apache, OpenLiteSpeed", "Through its integrations and agents"},
			{"Traces", "OpenTelemetry", "Its own agents and OpenTelemetry"},
			{"Uptime checks and status pages", "Included", "Synthetics is a separate product"},
			{"WordPress plugin", "Yes", "Not built in"},
		},
		ThemBetter: []string{
			"You run Kubernetes at scale, Windows servers, or need integrations with many cloud services.",
			"You want security monitoring, real-user monitoring or session replay in the same tool.",
		},
		UsBetter: []string{
			"You run Linux servers with websites, WordPress or PHP apps and want everything on one screen.",
			"You want to keep the data on your own server, or a bill you can predict.",
			"You want uptime checks, status pages and server monitoring without buying several products.",
		},
	},
	"new-relic": {
		Name:  "New Relic",
		Title: "Ulmetry vs New Relic",
		Lede:  "New Relic is a full observability platform with deep language agents. Ulmetry is smaller and simpler: one agent per Linux server, APM from your access logs, and OpenTelemetry when you want traces.",
		Rows: []compareRow{
			{"Hosted for you", "Yes", "Yes"},
			{"Run it on your own server", "Yes, one program with storage built in", "No, cloud only"},
			{"How you pay", "One plan: a monthly fee plus hosts, log gigabytes and trace spans", "By data ingested, plus a fee per full user"},
			{"Server metrics and Docker", "Yes, Linux", "Yes, many platforms"},
			{"Logs with live tail", "Yes", "Yes"},
			{"APM", "From access logs with no code changes; traces through OpenTelemetry", "Language agents (PHP, Java, Node and more) and OpenTelemetry"},
			{"Uptime checks and status pages", "Uptime checks and public status pages on your own domain", "Synthetic monitoring"},
			{"WordPress plugin", "Yes", "Not built in"},
		},
		ThemBetter: []string{
			"You want code-level detail from a language agent without setting up OpenTelemetry.",
			"You need browser, mobile or real-user monitoring.",
		},
		UsBetter: []string{
			"You want to see slow pages from your web server's logs without changing any code.",
			"You want to keep the data on your own server.",
			"Your team grows and you don't want the bill to grow with every person you invite.",
		},
	},
	"uptimerobot": {
		Name:  "UptimeRobot",
		Title: "Ulmetry vs UptimeRobot",
		Lede:  "UptimeRobot tells you when a site is down. Ulmetry does that too, and also shows why: the server's CPU, memory and disk, the error log lines and the slow pages from the same minute.",
		Rows: []compareRow{
			{"Uptime checks (HTTP, ports, ping)", "Yes, from more than one region", "Yes"},
			{"Certificate expiry alerts", "Yes", "Yes"},
			{"Public status pages on your own domain", "Yes", "Yes"},
			{"Server metrics (CPU, memory, disk, Docker)", "Yes", "No"},
			{"Logs", "Yes, searchable and live", "No"},
			{"Slow pages and errors per URL", "Yes, from access logs and OpenTelemetry", "No"},
			{"Run it on your own server", "Yes", "No"},
		},
		ThemBetter: []string{
			"You only want to know whether a site answers, and nothing on the server itself.",
		},
		UsBetter: []string{
			"You also run the servers behind the sites and want to know why something broke, not only that it did.",
			"You want uptime, server health, logs and slow pages in one place.",
		},
	},
}

// compareChecked is when the comparison pages were last checked against
// the other products' websites. Update it when the pages are reviewed.
const compareChecked = "December 2026"

type comparison struct {
	Name, Title, Lede    string
	Rows                 []compareRow
	ThemBetter, UsBetter []string
}

type compareRow struct{ Topic, Us, Them string }

// compareOrder is the order of comparison pages in Admin and the footer.
var compareOrder = []string{"datadog", "new-relic", "uptimerobot"}
