import { render } from 'preact';
import { useEffect, useState } from 'preact/hooks';
import { api } from './api.js';
import { Logo } from './components/Logo.jsx';
import { Host } from './pages/Host.jsx';
import { Login } from './pages/Login.jsx';
import { Logs } from './pages/Logs.jsx';
import { Overview } from './pages/Overview.jsx';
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

function App() {
  const path = usePath();
  const [me, setMe] = useState(undefined); // undefined = checking, null = logged out
  const [theme, toggleTheme] = useTheme();

  useEffect(() => {
    api.me().then(setMe).catch(() => setMe(null));
  }, []);

  const loggedOut = () => setMe(null);

  if (me === undefined) return null;
  if (me === null) {
    return <Login onLogin={(m) => { setMe(m); if (path === '/login') navigate('/'); }} />;
  }

  const hostMatch = path.match(/^\/hosts\/(\d+)$/);
  const onLogs = path === '/logs';
  let page;
  if (hostMatch) page = <Host id={hostMatch[1]} theme={theme} onUnauthorized={loggedOut} />;
  else if (onLogs) page = <Logs onUnauthorized={loggedOut} />;
  else page = <Overview onUnauthorized={loggedOut} />;

  const logout = async () => {
    await api.logout().catch(() => {});
    setMe(null);
  };

  return (
    <>
      <header class="topbar">
        <Link href="/" class="brand"><Logo /> Ulmetry</Link>
        <nav>
          <Link href="/" class={!onLogs ? 'active' : ''}>Hosts</Link>
          <Link href="/logs" class={onLogs ? 'active' : ''}>Logs</Link>
        </nav>
        <span class="spacer" />
        <span class="who">{me.org.name} · {me.user.email}</span>
        <button class="btn ghost" onClick={toggleTheme} aria-label="Toggle dark mode">{theme === 'dark' ? '☀' : '☾'}</button>
        <button class="btn" onClick={logout}>Sign out</button>
      </header>
      <main>{page}</main>
    </>
  );
}

render(<App />, document.getElementById('app'));
