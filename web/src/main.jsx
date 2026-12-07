import { render } from 'preact';
import { useEffect, useState } from 'preact/hooks';
import { api } from './api.js';
import { Logo } from './components/Logo.jsx';
import { Host } from './pages/Host.jsx';
import { Forgot, Invite, Login, Reset, Signup, Verify } from './pages/Login.jsx';
import { Logs } from './pages/Logs.jsx';
import { Alerts } from './pages/Alerts.jsx';
import { APM } from './pages/APM.jsx';
import { CheckDetail } from './pages/CheckDetail.jsx';
import { StatusPublic } from './pages/StatusPublic.jsx';
import { Uptime } from './pages/Uptime.jsx';
import { Overview } from './pages/Overview.jsx';
import { Dashboards } from './pages/Dashboards.jsx';
import { Admin } from './pages/Admin.jsx';
import { Settings } from './pages/Settings.jsx';
import { Setup } from './pages/Setup.jsx';
import { Welcome } from './pages/Welcome.jsx';
import { LegalPage } from './pages/Legal.jsx';
import { Trace } from './pages/Trace.jsx';
import { Link, navigate, usePath } from './router.jsx';
import './styles.css';

// Apply a stored theme before the first render, so nothing flashes or
// draws with the wrong colours.
const storedTheme = localStorage.getItem('ulm.theme');
if (storedTheme) document.documentElement.dataset.theme = storedTheme;

// useTheme returns the effective theme ('light' | 'dark') and a toggle.
// The choice is stored; without one we follow the OS setting.
function useTheme() {
  const media = window.matchMedia('(prefers-color-scheme: dark)');
  const [stored, setStored] = useState(() => localStorage.getItem('ulm.theme'));
  const [osDark, setOsDark] = useState(media.matches);
  useEffect(() => {
    const on = (e) => setOsDark(e.matches);
    media.addEventListener('change', on);
    return () => media.removeEventListener('change', on);
  }, []);
  const theme = stored || (osDark ? 'dark' : 'light');
  const toggle = () => {
    const next = theme === 'dark' ? 'light' : 'dark';
    localStorage.setItem('ulm.theme', next);
    // Set the attribute before re-rendering: charts read the CSS colours in
    // their effects, and child effects run before the parent's.
    document.documentElement.dataset.theme = next;
    setStored(next);
  };
  return [theme, toggle];
}

// Pages reachable without a session (links from emails, sign-up).
const PUBLIC = { '/signup': Signup, '/forgot': Forgot, '/reset': Reset, '/verify': Verify, '/invite': Invite };

function App() {
  const path = usePath();
  const [me, setMe] = useState(undefined); // undefined = checking, null = logged out
  const [theme, toggleTheme] = useTheme();

  useEffect(() => {
    api.me().then(setMe).catch(() => setMe(null));
  }, []);

  const loggedOut = () => setMe(null);
  const onLogin = (m) => { setMe(m); if (path === '/login' || PUBLIC[path]) navigate('/'); };

  // On a status page's own domain the server marks the page with the
  // org slug: show only that status page.
  const statusMeta = document.querySelector('meta[name="ulm-status"]')?.content;
  if (statusMeta) return <StatusPublic slug={statusMeta} ownDomain />;

  // Legal pages are public, signed in or not.
  const legalMatch = path.match(/^\/legal\/(privacy|terms|dpa)$/);
  if (legalMatch) return <LegalPage kind={legalMatch[1]} />;

  // The public status page needs no login and has no app chrome.
  const statusMatch = path.match(/^\/status\/([a-z0-9-]+)$/i);
  if (statusMatch) return <StatusPublic slug={statusMatch[1]} />;

  // Email links work whether or not someone is signed in.
  const Public = PUBLIC[path];
  if (Public && (me === null || path === '/invite' || path === '/verify')) return <Public onLogin={onLogin} />;

  if (me === undefined) return null;
  if (me === null) return <Login onLogin={onLogin} />;

  const hostMatch = path.match(/^\/hosts\/(\d+)$/);
  const checkMatch = path.match(/^\/uptime\/(\d+)$/);
  const apmMatch = path.match(/^\/apm(?:\/(.+))?$/);
  const traceMatch = path.match(/^\/traces\/([0-9a-fA-F]{32})$/);
  const dashMatch = path.match(/^\/dashboards(?:\/(\d+))?$/);
  const settingsMatch = path.match(/^\/settings(?:\/(members|keys|billing|selfhost|account))?$/);
  const adminMatch = path.match(/^\/admin(?:\/(plans|users|license|selfhost|probes|legal|launch|website|growth|server))?$/);
  // Without an org (removed from it), or while the org demands 2FA the
  // user hasn't set up, only the account page works.
  const blocked = !me.org || me.needs_2fa;
  const section = blocked ? 'settings' : path.startsWith('/logs') ? 'logs' : path.startsWith('/uptime') ? 'uptime' : path.startsWith('/alerts') ? 'alerts'
    : apmMatch || traceMatch ? 'apm' : path === '/setup' ? 'setup' : settingsMatch ? 'settings' : adminMatch || path === '/server' ? 'admin' : dashMatch ? 'dashboards' : 'hosts';
  let page;
  if (section === 'settings') page = <Settings me={me} tab={blocked ? 'account' : settingsMatch?.[1] || 'org'} onMe={setMe} onUnauthorized={loggedOut} />;
  else if (section === 'admin' && me.user.super_admin) page = <Admin me={me} tab={path === '/server' ? 'server' : adminMatch?.[1] || 'orgs'} onUnauthorized={loggedOut} />;
  else if (traceMatch) page = <Trace id={traceMatch[1]} />;
  else if (dashMatch) page = <Dashboards id={dashMatch[1]} theme={theme} onUnauthorized={loggedOut} />;
  else if (path === '/welcome') page = <Welcome me={me} />;
  else if (section === 'setup') page = <Setup me={me} />;
  else if (hostMatch) page = <Host id={hostMatch[1]} theme={theme} onUnauthorized={loggedOut} />;
  else if (checkMatch) page = <CheckDetail id={checkMatch[1]} theme={theme} onUnauthorized={loggedOut} />;
  else if (apmMatch) page = <APM service={apmMatch[1]} theme={theme} onUnauthorized={loggedOut} />;
  else if (section === 'logs') page = <Logs onUnauthorized={loggedOut} />;
  else if (section === 'uptime') page = <Uptime onUnauthorized={loggedOut} />;
  else if (section === 'alerts') page = <Alerts onUnauthorized={loggedOut} />;
  else page = <Overview onUnauthorized={loggedOut} />;

  const logout = async () => {
    await api.logout().catch(() => {});
    setMe(null);
  };
  // From the demo to the sign-up form: sign the demo login out first.
  const leaveDemo = async () => {
    await api.logout().catch(() => {});
    location.href = '/signup?ref=demo';
  };

  const links = blocked ? [['/settings/account', 'settings', 'Settings']] : [
    ['/', 'hosts', 'Hosts'], ['/dashboards', 'dashboards', 'Dashboards'], ['/logs', 'logs', 'Logs'], ['/apm', 'apm', 'APM'],
    ['/uptime', 'uptime', 'Uptime'], ['/alerts', 'alerts', 'Alerts'], ['/setup', 'setup', 'Setup'], ['/settings', 'settings', 'Settings'],
  ];
  // Demo visitors share one read-only login: no settings to look at.
  if (me.demo) links.splice(links.findIndex((l) => l[1] === 'settings'), 1);
  if (me.user.super_admin) links.push(['/admin', 'admin', 'Admin']);

  return (
    <>
      <header class="topbar">
        <Link href="/" class="brand"><Logo /> Ulmetry</Link>
        <nav>
          {links.map(([href, key, label]) => (
            <Link href={href} class={section === key ? 'active' : ''} aria-current={section === key ? 'page' : undefined}>{label}</Link>
          ))}
        </nav>
        <span class="spacer" />
        <OrgSwitcher me={me} onMe={(m) => { setMe(m); navigate('/'); }} />
        <span class="who">{me.demo ? "Demo visitor" : me.user.email}</span>
        <button class="btn ghost" onClick={toggleTheme} aria-label="Toggle dark mode">{theme === 'dark' ? '☀' : '☾'}</button>
        <button class="btn" onClick={logout}>Sign out</button>
      </header>
      <main>
        <Notices me={me} onLeaveDemo={leaveDemo} />
        {page}
      </main>
    </>
  );
}

// OrgSwitcher shows the open org; with several, it switches between them.
function OrgSwitcher({ me, onMe }) {
  if (!me.org) return <span class="who">No organisation</span>;
  if (me.orgs.length < 2) return <span class="who org-name">{me.org.name}</span>;
  const change = async (e) => {
    try {
      onMe(await api.switchOrg(Number(e.target.value)));
    } catch {
      e.target.value = me.org.id;
    }
  };
  return (
    <select class="input inline org-switch" value={me.org.id} onChange={change} aria-label="Organisation">
      {me.orgs.map((o) => <option value={o.id}>{o.name}</option>)}
    </select>
  );
}

// Notices are org-wide warnings: suspension, trial, limits, 2FA.
function Notices({ me, onLeaveDemo }) {
  const out = [];
  if (me.demo) out.push(['info', <>This is a live demo: you can look at everything but not change it. <button type="button" class="btn primary" onClick={onLeaveDemo}>Create your own account</button></>]);
  const q = me.quota;
  // Self-hosted server: licence warnings, for super-admins only.
  if (me.license_notice) out.push(['warning', <>{me.license_notice} <Link href="/admin/license">Open Admin → Licence</Link>.</>]);
  if (!me.org) {
    out.push(['warning', <>You are not a member of any organisation{me.can_create_orgs ? ': create one under Settings, or' : ''} ask for an invitation.</>]);
  } else {
    const owner = me.user.role === 'owner';
    const upgrade = owner ? <> <Link href="/settings/billing">Choose a plan</Link>.</> : ' Ask an owner to choose a plan.';
    const offer = me.trial_offer && <div class="offer">{me.trial_offer}</div>;
    const trialOver = me.org.trial_ends_at && me.org.trial_ends_at * 1000 < Date.now();
    if (me.org.suspended) out.push(['critical', <>This organisation is suspended ({me.org.suspended}). Data is not accepted and settings are read-only.</>]);
    else if (q?.blocked && trialOver) out.push(['critical', <>Your free trial has ended: new data is not accepted. Your data so far stays readable.{upgrade}{offer}</>]);
    else if (q?.blocked) out.push(['critical', q.blocked]);
    if (me.org.billing_status === 'past_due') out.push(['critical', <>A payment failed. {me.user.role === 'owner' ? <>Update the card under <Link href="/settings/billing">Settings → Billing</Link></> : 'Ask an owner to update the card'} within 7 days, or data stops being accepted.</>]);
    if (me.needs_2fa) out.push(['warning', <>{me.org.name} requires two-factor login. Set it up below to open the dashboard.</>]);
    if (me.org.trial_ends_at && !trialOver && !me.org.suspended) {
      // Shown during the whole trial, louder in its last week.
      const days = Math.ceil((me.org.trial_ends_at * 1000 - Date.now()) / 86400000);
      out.push([days <= 7 ? 'warning' : 'info', <>Your free trial ends in {days} day{days === 1 ? '' : 's'} ({new Date(me.org.trial_ends_at * 1000).toLocaleDateString()}).
        After that, new data is not accepted until a plan is chosen.{upgrade}{offer}</>]);
    }
    if (q?.over?.length) out.push(['warning', <>Over the plan limit for {q.over.join(', ')}: new data of that kind is being dropped. See <Link href="/settings">Settings</Link>.</>]);
  }
  return out.map(([kind, text]) => <div class={`callout ${kind}`} role="status">{text}</div>);
}

render(<App />, document.getElementById('app'));
