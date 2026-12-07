// Pages shown without a session: sign in (with the 2FA step), sign up,
// password reset, email verification and accepting an invite. Link tokens
// travel in the URL fragment (#token), which browsers never send to the
// server or put in Referer headers.
import { useEffect, useState } from 'preact/hooks';
import { api } from '../api.js';
import { Logo } from '../components/Logo.jsx';
import { Link, navigate } from '../router.jsx';
import { LegalLinks, useLegal } from './Legal.jsx';

const hashToken = () => decodeURIComponent(location.hash.slice(1));

function Card({ title, sub, children, onSubmit }) {
  const legal = useLegal();
  return (
    <div class="login-wrap">
      <form class="card login" onSubmit={(e) => { e.preventDefault(); onSubmit?.(); }}>
        <h1><Logo /> Ulmetry</h1>
        {title && <h2 class="login-title">{title}</h2>}
        {sub && <p>{sub}</p>}
        {children}
      </form>
      <LegalLinks versions={legal} />
    </div>
  );
}

// Terms is the "I accept" checkbox, shown once terms are published.
function Terms({ versions, checked, onChange }) {
  if (!versions.terms) return null;
  return (
    <div class="check-row terms-row">
      <input id="terms" type="checkbox" required checked={checked} onChange={(e) => onChange(e.target.checked)} />
      <label for="terms">I accept the <a href="/legal/terms" target="_blank" rel="noopener">terms of service</a>
        {versions.privacy ? <> and have read the <a href="/legal/privacy" target="_blank" rel="noopener">privacy policy</a></> : null}</label>
    </div>
  );
}

function Input({ id, label, ...rest }) {
  return (
    <>
      <label for={id}>{label}</label>
      <input id={id} {...rest} />
    </>
  );
}

// useSubmit runs an async action with busy/error state.
function useSubmit() {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState(null);
  const run = async (fn) => {
    setBusy(true);
    setError(null);
    try {
      await fn();
    } catch (err) {
      setError(err);
    } finally {
      setBusy(false);
    }
  };
  return [busy, error, run, setError];
}

const Err = ({ error }) => error && <div class="error" role="alert">{error.message}</div>;

export function Login({ onLogin }) {
  const [cfg, setCfg] = useState({ signup: 'off', email: false });
  const [email, setEmail] = useState('');
  const [password, setPassword] = useState('');
  const [ticket, setTicket] = useState(null); // set when the password was right and 2FA is on
  const [code, setCode] = useState('');
  const [resent, setResent] = useState(false);
  const [busy, error, run] = useSubmit();
  useEffect(() => { api.authConfig().then(setCfg).catch(() => {}); }, []);

  const submit = () => run(async () => {
    const res = await api.login(email, password);
    if (res.two_factor) setTicket(res.ticket);
    else onLogin(res);
  });
  const submitCode = () => run(async () => onLogin(await api.loginSecondStep(ticket, code)));

  if (ticket) {
    return (
      <Card title="Two-factor login" sub="Enter the 6-digit code from your authenticator app, or one of your recovery codes." onSubmit={submitCode}>
        <Input id="code" label="Code" autocomplete="one-time-code" inputmode="numeric" required value={code} onInput={(e) => setCode(e.target.value)} autofocus />
        <button class="btn primary" type="submit" disabled={busy}>{busy ? 'Checking…' : 'Sign in'}</button>
        <Err error={error} />
        <p class="alt"><a href="/login" onClick={(e) => { e.preventDefault(); setTicket(null); setCode(''); }}>Start over</a></p>
      </Card>
    );
  }
  return (
    <Card sub="Sign in to your dashboard" onSubmit={submit}>
      <Input id="email" label="Email" type="email" autocomplete="username" required value={email} onInput={(e) => setEmail(e.target.value)} autofocus />
      <Input id="password" label="Password" type="password" autocomplete="current-password" required value={password} onInput={(e) => setPassword(e.target.value)} />
      <button class="btn primary" type="submit" disabled={busy}>{busy ? 'Signing in…' : 'Sign in'}</button>
      <Err error={error} />
      {error?.code === 'unverified' && cfg.email && (
        resent ? <p class="alt">If the account exists, a new link is on its way.</p>
          : <p class="alt"><a href="#" onClick={(e) => { e.preventDefault(); api.resendVerification(email).finally(() => setResent(true)); }}>Send the confirmation link again</a></p>
      )}
      <p class="alt">
        <Link href="/forgot">Forgot password?</Link>
        {cfg.signup === 'open' && <> · <Link href="/signup">Create an account</Link></>}
      </p>
      {cfg.signup === 'invite' && <p class="alt muted">New here? Ask your team for an invitation.</p>}
    </Card>
  );
}

export function Signup({ onLogin }) {
  const [form, setForm] = useState({ email: '', password: '', org: '' });
  const legal = useLegal();
  const [accepted, setAccepted] = useState(false);
  const [sent, setSent] = useState(null);
  const [busy, error, run] = useSubmit();
  const set = (k) => (e) => setForm({ ...form, [k]: e.target.value });
  const submit = () => run(async () => {
    // Where the visitor came from (?ref= or ?utm_source= on the sign-up
    // link), for Admin → Growth. The server also checks the website's cookie.
    const q = new URLSearchParams(location.search);
    const res = await api.signup(form.email, form.password, form.org, accepted, q.get('ref') || q.get('utm_source') || '');
    if (res.verify) setSent(res.email);
    else { onLogin(res); navigate('/welcome'); }
  });
  if (sent) {
    return (
      <Card title="Check your email" sub={`We sent a confirmation link to ${sent}. Open it to finish creating your account.`}>
        <p class="alt"><Link href="/">Back to sign in</Link></p>
      </Card>
    );
  }
  return (
    <Card title="Create your account" sub="Monitor servers, logs, apps and websites." onSubmit={submit}>
      <Input id="email" label="Work email" type="email" autocomplete="username" required value={form.email} onInput={set('email')} autofocus />
      <Input id="password" label="Password (8+ characters)" type="password" autocomplete="new-password" minLength={8} required value={form.password} onInput={set('password')} />
      <Input id="org" label="Organisation or team name" autocomplete="organization" value={form.org} onInput={set('org')} placeholder="Acme Inc." />
      <Terms versions={legal} checked={accepted} onChange={setAccepted} />
      <button class="btn primary" type="submit" disabled={busy}>{busy ? 'Creating…' : 'Create account'}</button>
      <Err error={error} />
      <p class="alt">Already have an account? <Link href="/">Sign in</Link></p>
    </Card>
  );
}

export function Forgot() {
  const [email, setEmail] = useState('');
  const [done, setDone] = useState(false);
  const [busy, error, run] = useSubmit();
  const submit = () => run(async () => { await api.forgotPassword(email); setDone(true); });
  if (done) {
    return (
      <Card title="Check your email" sub={`If ${email} has an account, a reset link is on its way. It works for an hour.`}>
        <p class="alt"><Link href="/">Back to sign in</Link></p>
      </Card>
    );
  }
  return (
    <Card title="Reset your password" sub="We'll email you a link to choose a new one." onSubmit={submit}>
      <Input id="email" label="Email" type="email" autocomplete="username" required value={email} onInput={(e) => setEmail(e.target.value)} autofocus />
      <button class="btn primary" type="submit" disabled={busy}>{busy ? 'Sending…' : 'Send reset link'}</button>
      <Err error={error} />
      <p class="alt"><Link href="/">Back to sign in</Link></p>
    </Card>
  );
}

export function Reset() {
  const [password, setPassword] = useState('');
  const [done, setDone] = useState(false);
  const [busy, error, run] = useSubmit();
  const submit = () => run(async () => { await api.resetPassword(hashToken(), password); setDone(true); });
  if (done) {
    return (
      <Card title="Password changed" sub="Sign in with your new password. Other devices were signed out.">
        <p class="alt"><Link href="/">Sign in</Link></p>
      </Card>
    );
  }
  return (
    <Card title="Choose a new password" onSubmit={submit}>
      <Input id="password" label="New password (8+ characters)" type="password" autocomplete="new-password" minLength={8} required value={password} onInput={(e) => setPassword(e.target.value)} autofocus />
      <button class="btn primary" type="submit" disabled={busy}>{busy ? 'Saving…' : 'Save password'}</button>
      <Err error={error} />
    </Card>
  );
}

export function Verify() {
  const [state, setState] = useState('checking');
  const [error, setError] = useState(null);
  useEffect(() => {
    api.verifyEmail(hashToken()).then(() => setState('done')).catch((e) => { setError(e); setState('failed'); });
  }, []);
  return (
    <Card title={state === 'done' ? 'Email confirmed' : state === 'failed' ? 'Link not valid' : 'Confirming…'}
      sub={state === 'done' ? 'Your account is ready.' : undefined}>
      <Err error={error} />
      {state !== 'checking' && <p class="alt"><Link href="/">Sign in</Link></p>}
    </Card>
  );
}

export function Invite({ onLogin }) {
  const token = hashToken();
  const [inv, setInv] = useState(null);
  const [password, setPassword] = useState('');
  const legal = useLegal();
  const [accepted, setAccepted] = useState(false);
  const [busy, error, run, setError] = useSubmit();
  useEffect(() => { api.showInvite(token).then(setInv).catch(setError); }, []);
  const submit = () => run(async () => {
    const res = await api.acceptInvite(token, password, accepted);
    if (res.login) { navigate('/'); location.reload(); return; } // 2FA: sign in normally
    onLogin(await api.me());
    navigate('/');
  });
  if (!inv) return <Card title="Invitation">{error ? <Err error={error} /> : <p>Loading…</p>}</Card>;
  return (
    <Card title={`Join ${inv.org}`} sub={`${inv.invited_by || 'Someone'} invited ${inv.email} to join as ${inv.role}.`} onSubmit={submit}>
      <Input id="password" label={inv.has_account ? `Your password for ${inv.email}` : 'Choose a password (8+ characters)'}
        type="password" autocomplete={inv.has_account ? 'current-password' : 'new-password'} minLength={inv.has_account ? undefined : 8}
        required value={password} onInput={(e) => setPassword(e.target.value)} autofocus />
      {!inv.has_account && <Terms versions={legal} checked={accepted} onChange={setAccepted} />}
      <button class="btn primary" type="submit" disabled={busy}>{busy ? 'Joining…' : inv.has_account ? 'Accept invitation' : 'Create account and join'}</button>
      <Err error={error} />
    </Card>
  );
}
