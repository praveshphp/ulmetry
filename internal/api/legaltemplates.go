package api

import "strings"

// templateMarker starts the note at the top of every starter template.
// Publishing is refused while it is still there, so a template can't go
// live by accident.
const templateMarker = "Draft template:"

// legalTemplate returns a plain-English starter text for a legal document
// (Markdown). These are starting points, not legal advice: the operator
// fills in the [bracketed] parts and has them reviewed by a lawyer.
func legalTemplate(kind, site string) string {
	var t string
	switch kind {
	case "privacy":
		t = privacyTemplate
	case "terms":
		t = termsTemplate
	case "dpa":
		t = dpaTemplate
	}
	if site == "" {
		site = "[your website]"
	}
	return strings.ReplaceAll(t, "{{site}}", site)
}

const draftNote = `> ` + templateMarker + ` replace every [bracketed] part, check that each section matches how you actually run the service, and have the text reviewed by a lawyer. Delete this note before publishing.

`

const privacyTemplate = draftNote + `# Privacy policy

Last updated: [date]

[Company name] ("we", "us") runs the monitoring service at {{site}} (the "Service"). This policy explains what personal data we process, why, and your rights.

## Who is responsible

[Company name], [postal address], [country]. Contact: [privacy contact email].

For the monitoring data our customers send to the Service, the customer is the controller and we process it on their behalf (see our Data Processing Agreement). This policy covers the data we control: accounts, billing and use of the website.

## What we collect

- **Account data:** your email address, a hash of your password, two-factor settings, the organisations you belong to and your role in them.
- **Billing data:** handled by our payment provider, Stripe. We store the Stripe customer and subscription IDs, never your card number.
- **Usage data:** sign-in times, IP addresses used for rate limiting and security, and which plan limits your organisation uses.
- **Cookies:** a sign-in cookie, and, when you arrive from a link that names where it was posted (for example ` + "`?ref=newsletter`" + `), a cookie holding only that word for 30 days so we know which places bring sign-ups. We use no advertising or third-party analytics cookies.
- **Monitoring data:** metrics, logs, traces and uptime results sent by your agents and applications. Logs and traces can contain personal data; organisations can have email addresses, IP addresses, tokens and card numbers removed before storage (Settings → Organisation → Log scrubbing).
- **Self-hosted servers:** if you run Ulmetry on your own server with a licence key, that server sends us once a day its random server ID, licence ID, software version, operating system and the number of hosts and organisations on it, so we can renew your key and see how licences are used. It never sends host names, metrics, logs or traces.

## Why we use it

- To provide the Service you signed up for (contract).
- To keep the Service secure and prevent abuse (legitimate interest).
- To bill paid plans and meet tax and accounting duties (contract, legal obligation).
- To send service emails: account confirmation, password resets, invitations, trial and billing notices (contract).

We do not sell personal data and do not use it for advertising.

## How long we keep it

- Monitoring data: for the retention period of your organisation's plan, then deleted automatically.
- Account data: while your account exists. Deleting your account (Settings → My account) deletes it, along with organisations where you are the only member.
- Billing records: as long as tax law requires ([number] years in [country]).
- Backups: [number] days, after which deleted data is gone from backups too.

## Who else processes it

- [Hosting provider], [country]: servers and storage.
- Stripe, Inc.: payments.
- [Email provider]: sending service emails.

[If data leaves the EU/EEA or UK, name the safeguard, e.g. the European Commission's Standard Contractual Clauses.]

## Your rights

You can access, correct, export or delete your personal data, object to or restrict its processing, and complain to your data protection authority ([authority name]). Most of this you can do yourself in the dashboard; for anything else, email [privacy contact email].

## Security

Connections are encrypted with TLS, passwords are hashed, API keys are stored as hashes, notification secrets are encrypted, and servers use encrypted disks. [Add anything else you do.]

## Changes

We will announce material changes by email or in the dashboard before they take effect.
`

const termsTemplate = draftNote + `# Terms of service

Last updated: [date]

These terms are an agreement between you (or the organisation you sign up for) and [Company name] ("we", "us") for the monitoring service at {{site}} (the "Service"). By creating an account you accept them.

## The Service

The Service collects and displays metrics, logs, traces and uptime results that you send to it, and alerts you about them. Features and plan limits are described on [pricing page link].

## Your account

- Give a valid email address and keep your password and API keys secret. You are responsible for what happens under your account and keys.
- You must be at least [16/18] years old and able to enter into this agreement.
- Owners of an organisation manage its members and are responsible for them.

## Acceptable use

Do not use the Service to:

- monitor systems or addresses you are not allowed to monitor, or to attack, overload or scan third parties;
- send data you have no right to send, or unlawful content;
- interfere with the Service, other customers, or our limits and security measures;
- resell the Service without our written permission.

We may suspend an organisation that breaks these rules or puts the Service at risk, and will tell you why.

## Your data

Your monitoring data stays yours. We process it only to provide the Service, as described in our Privacy Policy and Data Processing Agreement. It is kept for your plan's retention period. You can delete your organisation and its data at any time.

## Trials, plans and payment

- New organisations start with a free trial of [number] days. When it ends, new data is no longer accepted until you choose a paid plan; existing data stays readable for its retention period.
- Paid plans are billed monthly in advance for the base fee, and in arrears for usage above the included amounts, through Stripe. Prices exclude [VAT/sales tax] unless stated.
- If a payment fails, we warn you; if it is still unpaid after 7 days, data intake is paused until it is paid.
- You can cancel at any time in the customer portal; the plan then ends at [the end of the billing period / immediately]. [State your refund policy.]
- We may change prices with [30] days' notice by email.

## Self-hosted licences

- Running Ulmetry on your own server needs a licence key from us: free for the number of hosts we offer for free (if any), paid per host monthly or yearly for more. A licence covers one server.
- The server checks in with us once a day (see the Privacy Policy for what it sends). Renewals arrive through the check-in. If it can't reach us, it keeps working until the key expires and for 14 days after.
- When a key expires or is withdrawn, the server stops accepting new data; data already stored stays readable. We may withdraw a key that is shared between servers, unpaid or used against these terms.
- You may not remove or work around the licence check, or share keys.

## Availability

We aim to keep the Service available but do not guarantee uninterrupted operation. [If you offer an SLA, refer to it here.]

## Liability

The Service is provided "as is". To the extent the law allows, we are not liable for indirect or consequential losses, lost profits or lost data, and our total liability is limited to the fees you paid in the [12] months before the claim. Nothing here limits liability that cannot be limited by law.

## Ending the agreement

You may stop using the Service and delete your account at any time. We may end it with [30] days' notice, or immediately for serious breaches of these terms.

## Changes

We may update these terms. Material changes will be announced by email or in the dashboard at least [30] days before they apply.

## Law and disputes

These terms are governed by the laws of [country/state]. Courts in [city] have jurisdiction, unless consumer law gives you another choice.

Contact: [support email], [postal address].
`

const dpaTemplate = draftNote + `# Data Processing Agreement

Last updated: [date]

This Data Processing Agreement ("DPA") forms part of the Terms of Service between the customer ("Controller") and [Company name] ("Processor") for the monitoring service at {{site}} (the "Service"). It applies when the Processor processes personal data on the Controller's behalf under the GDPR, the UK GDPR or similar laws.

## 1. Subject and duration

The Processor processes personal data contained in monitoring data (metrics, logs, traces, uptime results) that the Controller sends to the Service, for as long as the Controller uses the Service and the data's retention period lasts.

## 2. Nature and purpose

Storing, indexing, searching, displaying and alerting on monitoring data, solely to provide the Service.

## 3. Types of data and data subjects

Depending on what the Controller sends: IP addresses, email addresses, user IDs, URLs and request details, and other data in log lines and trace attributes, relating to the Controller's end users, staff and visitors. The Controller should not send special categories of data. Optional log scrubbing (Settings → Organisation) removes email addresses, IP addresses, tokens and card numbers before storage.

## 4. Processor obligations

The Processor will:

- process personal data only on the Controller's documented instructions (these terms and the Controller's settings in the Service);
- ensure that people authorised to process it are bound by confidentiality;
- apply the security measures in section 6;
- engage sub-processors only as described in section 5;
- help the Controller, as far as reasonably possible, to respond to data subjects' requests and to meet its security, breach notification and impact assessment duties;
- notify the Controller without undue delay, and within [48] hours, after becoming aware of a personal data breach;
- delete the data at the end of the service (when the organisation is deleted, or at the end of its retention period), unless law requires keeping it; data in backups is overwritten within [number] days;
- make available the information needed to show compliance, and allow reasonable audits with [30] days' notice.

## 5. Sub-processors

The Controller authorises these sub-processors:

| Sub-processor | Purpose | Location |
| --- | --- | --- |
| [Hosting provider] | Servers and storage | [country] |
| [Email provider] | Alert and service emails | [country] |

The Processor will announce new sub-processors [30] days in advance; the Controller may object on reasonable grounds and, if no solution is found, end the agreement.

## 6. Security measures

- TLS for all connections to the Service; encrypted disks at rest.
- Strict separation of each organisation's data (separate storage per organisation; every query is scoped to the organisation).
- Hashed passwords and API keys, optional two-factor login, rate-limited sign-in.
- Access to production systems limited to authorised staff.
- Regular backups; [describe how backups are protected].

## 7. International transfers

[If personal data leaves the EU/EEA or UK: the Standard Contractual Clauses (module 2, controller to processor) are incorporated by reference, or name another safeguard.]

## 8. Liability and precedence

Liability follows the Terms of Service. If this DPA conflicts with the Terms of Service on data protection, this DPA prevails.

Contact for data protection matters: [privacy contact email].
`
