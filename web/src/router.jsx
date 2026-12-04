// A tiny client-side router: enough for a few pages without a dependency.
// Links push a history entry; the App re-renders on 'navigate' / 'popstate'.
import { useEffect, useState } from 'preact/hooks';

export function navigate(path) {
  if (path !== location.pathname + location.search) {
    history.pushState(null, '', path);
    window.dispatchEvent(new Event('navigate'));
  }
}

export function usePath() {
  const [path, setPath] = useState(location.pathname);
  useEffect(() => {
    const update = () => setPath(location.pathname);
    window.addEventListener('popstate', update);
    window.addEventListener('navigate', update);
    return () => {
      window.removeEventListener('popstate', update);
      window.removeEventListener('navigate', update);
    };
  }, []);
  return path;
}

export function Link({ href, children, ...rest }) {
  const onClick = (e) => {
    // Let the browser handle new-tab / modified clicks.
    if (e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
    e.preventDefault();
    navigate(href);
  };
  return <a href={href} onClick={onClick} {...rest}>{children}</a>;
}
