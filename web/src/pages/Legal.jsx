// Legal pages (privacy policy, terms, DPA): public, no login needed, and
// the footer links that point to them from the login, sign-up and status
// pages. Only published documents are linked.
import { useEffect, useState } from 'preact/hooks';
import { api } from '../api.js';
import { Logo } from '../components/Logo.jsx';
import { Markdown } from '../components/Markdown.jsx';
import { fmtDateTime } from '../format.js';
import { Link } from '../router.jsx';

export const LEGAL_TITLES = { privacy: 'Privacy policy', terms: 'Terms of service', dpa: 'Data Processing Agreement' };

// useLegal returns the published versions ({ terms: 2, … }), or {} while loading.
export function useLegal(skip = false) {
  const [v, setV] = useState({});
  useEffect(() => { if (!skip) api.legal().then(setV).catch(() => {}); }, [skip]);
  return v;
}

// LegalLinks shows links to the published documents (nothing if none).
// `external` makes them full page loads (the status page's own domain has
// no app router).
export function LegalLinks({ versions, external }) {
  const kinds = Object.keys(LEGAL_TITLES).filter((k) => versions[k]);
  if (kinds.length === 0) return null;
  return (
    <nav class="legal-links" aria-label="Legal">
      {kinds.map((k, i) => (
        <>
          {i > 0 && ' · '}
          {external ? <a href={`/legal/${k}`}>{LEGAL_TITLES[k]}</a> : <Link href={`/legal/${k}`}>{LEGAL_TITLES[k]}</Link>}
        </>
      ))}
    </nav>
  );
}

export function LegalPage({ kind }) {
  const [doc, setDoc] = useState(null);
  const [error, setError] = useState(null);
  useEffect(() => {
    setDoc(null);
    api.legalDoc(kind).then(setDoc).catch((e) => setError(e.status === 404 ? 'This document has not been published.' : e.message));
  }, [kind]);
  useEffect(() => { document.title = `${LEGAL_TITLES[kind] || 'Legal'} · Ulmetry`; }, [kind]);
  return (
    <div class="legal-wrap">
      <header class="legal-head">
        <Link href="/" class="brand"><Logo /> Ulmetry</Link>
      </header>
      <article class="card legal-doc">
        <h1>{LEGAL_TITLES[kind] || 'Legal'}</h1>
        {error && <p class="muted">{error}</p>}
        {doc && <p class="muted small">Version {doc.version}, published {fmtDateTime(doc.published_at)}</p>}
        {doc && <Markdown text={doc.body} />}
      </article>
    </div>
  );
}
