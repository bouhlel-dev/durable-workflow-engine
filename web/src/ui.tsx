import { createContext, useContext, useMemo, useState, type ReactNode } from 'react';
import { shortId } from './api';
import { dictionaries, locales, type Dictionary, type Locale } from './i18n';

type LocaleState = { locale: Locale; setLocale: (l: Locale) => void; t: Dictionary; dateFmt: Intl.DateTimeFormat };

const LocaleContext = createContext<LocaleState | null>(null);

export function LocaleProvider({ children }: { children: ReactNode }) {
  const [locale, setLocale] = useState<Locale>(() => {
    const stored = localStorage.getItem('workflow-engine-locale');
    return stored === 'fr' || stored === 'ja' ? stored : 'en';
  });
  const value = useMemo<LocaleState>(() => {
    localStorage.setItem('workflow-engine-locale', locale);
    document.documentElement.lang = locale;
    return { locale, setLocale, t: dictionaries[locale], dateFmt: new Intl.DateTimeFormat(locale, { hour: '2-digit', minute: '2-digit', second: '2-digit' }) };
  }, [locale]);
  return <LocaleContext.Provider value={value}>{children}</LocaleContext.Provider>;
}

export function useLocale(): LocaleState {
  const ctx = useContext(LocaleContext);
  if (!ctx) throw new Error('useLocale must be used inside LocaleProvider');
  return ctx;
}

export function LocaleSwitch() {
  const { locale, setLocale } = useLocale();
  return (
    <div className="seg" role="group" aria-label="Language">
      {locales.map((item) => (
        <button key={item.code} aria-pressed={locale === item.code} onClick={() => setLocale(item.code)}>
          {item.label}
        </button>
      ))}
    </div>
  );
}

export function StatusChip({ status }: { status: string }) {
  const { t } = useLocale();
  const label = (t.status as Record<string, string>)[status] ?? status;
  return <span className={`chip ${status}`}>{label}</span>;
}

export function Time({ value, withSeconds = true }: { value: string | null; withSeconds?: boolean }) {
  const { locale } = useLocale();
  if (!value) return <span className="hint">—</span>;
  const date = new Date(value);
  const text = withSeconds
    ? date.toLocaleTimeString(locale, { hour: '2-digit', minute: '2-digit', second: '2-digit' })
    : date.toLocaleTimeString(locale, { hour: '2-digit', minute: '2-digit' });
  return <span title={date.toLocaleString()}>{text}</span>;
}

export function Copy({ value, label }: { value: string; label?: string }) {
  const { t } = useLocale();
  const [copied, setCopied] = useState(false);
  return (
    <span className="mono nowrap">
      {label ? shortId(value, label.length) : value}
      <button
        className="copy-btn"
        onClick={(e) => {
          e.stopPropagation();
          void navigator.clipboard?.writeText(value);
          setCopied(true);
          setTimeout(() => setCopied(false), 1200);
        }}
        title={value}
      >
        {copied ? t.copied : t.copy}
      </button>
    </span>
  );
}

export function RunId({ id }: { id: string }) {
  const { t } = useLocale();
  return <Copy value={id} label={t.detail.runId} />;
}

export function Panel({ title, actions, children, bodyClass }: { title?: string; actions?: ReactNode; children: ReactNode; bodyClass?: string }) {
  return (
    <section className="panel">
      {(title || actions) && (
        <div className="panel-head">
          <h3>{title}</h3>
          <div className="btn-group">{actions}</div>
        </div>
      )}
      <div className={`panel-body ${bodyClass ?? ''}`}>{children}</div>
    </section>
  );
}

export function Banner({ kind, children, onClose }: { kind?: 'error' | 'warn'; children: ReactNode; onClose?: () => void }) {
  return (
    <div className={`banner ${kind ?? ''}`} role={kind === 'error' ? 'alert' : 'status'}>
      <span>{children}</span>
      {onClose && <button className="copy-btn" onClick={onClose}>{'✕'}</button>}
    </div>
  );
}

export function Empty({ children }: { children: ReactNode }) {
  return <p className="hint" style={{ padding: '18px 2px' }}>{children}</p>;
}
