// Small form building blocks shared by the check, rule and channel editors.
import { useState } from 'preact/hooks';

let nextId = 0;
const useId = () => useState(() => `f${++nextId}`)[0];

export function Field({ label, hint, children }) {
  return (
    <label class="field">
      <span class="field-label">{label}</span>
      {children}
      {hint && <span class="field-hint">{hint}</span>}
    </label>
  );
}

export function Text({ label, hint, value, onInput, ...rest }) {
  return (
    <Field label={label} hint={hint}>
      <input class="input" value={value ?? ''} onInput={(e) => onInput(e.target.value)} {...rest} />
    </Field>
  );
}

export function Num({ label, hint, value, onInput, ...rest }) {
  return (
    <Field label={label} hint={hint}>
      <input class="input" type="number" value={value ?? ''} onInput={(e) => onInput(e.target.value === '' ? '' : Number(e.target.value))} {...rest} />
    </Field>
  );
}

export function Select({ label, hint, value, onChange, options }) {
  return (
    <Field label={label} hint={hint}>
      <select class="input" value={value} onChange={(e) => onChange(e.target.value)}>
        {options.map((o) => <option value={o.value}>{o.label}</option>)}
      </select>
    </Field>
  );
}

export function Check({ label, checked, onChange }) {
  const id = useId();
  return (
    <div class="check-row">
      <input id={id} type="checkbox" checked={checked} onChange={(e) => onChange(e.target.checked)} />
      <label for={id}>{label}</label>
    </div>
  );
}

// Badge shows a state with a dot and a word (status colour is never the
// only signal).
export function Badge({ kind, children }) {
  return <span class={`status ${kind}`}><span class="dot" />{children}</span>;
}

// useForm keeps a form object and returns [form, set(field)(value)].
export function useForm(initial) {
  const [form, setForm] = useState(initial);
  const set = (k) => (v) => setForm((f) => ({ ...f, [k]: v }));
  return [form, set, setForm];
}
