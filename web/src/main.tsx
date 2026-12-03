import { useCallback, useEffect, useState } from 'react';
import ReactDOM from 'react-dom/client';
import { api, type Stats } from './api';
import { LocaleProvider, LocaleSwitch, useLocale } from './ui';
import { RunsView } from './RunsView';
import { BuilderView } from './BuilderView';
import { DeadLettersView, ObservabilityView, SchedulesView, WorkersView } from './views';
import './styles.css';

type Section = 'runs' | 'pipelines' | 'deadLetters' | 'schedules' | 'workers' | 'observability';

const sections: Section[] = ['runs', 'pipelines', 'deadLetters', 'schedules', 'workers', 'observability'];

function Shell() {
  const { t } = useLocale();
  const [section, setSection] = useState<Section>('runs');
  const [stats, setStats] = useState<Stats | null>(null);
  const [error, setError] = useState('');
  const [revision, setRevision] = useState(0);
  const [auto, setAuto] = useState(true);

  const refresh = useCallback(() => setRevision((value) => value + 1), []);

  useEffect(() => {
    let alive = true;
    api
      .stats()
      .then((next) => alive && (setStats(next), setError('')))
      .catch((e: Error) => alive && setError(e.message));
    return () => {
      alive = false;
    };
  }, [revision, auto]);

  useEffect(() => {
    if (!auto) return;
    const timer = setInterval(refresh, 4000);
    return () => clearInterval(timer);
  }, [auto, refresh]);

  const title: Record<Section, string> = {
    runs: t.nav.runs,
    pipelines: t.builder.heading,
    deadLetters: t.deadLetters.heading,
    schedules: t.schedules.heading,
    workers: t.workers.heading,
    observability: t.observability.heading,
  };
  const subtitle: Record<Section, string> = {
    runs: '',
    pipelines: t.builder.hint,
    deadLetters: t.deadLetters.body,
    schedules: t.schedules.body,
    workers: t.workers.body,
    observability: t.observability.body,
  };

  return (
    <div className="shell">
      <aside className="sidebar">
        <div className="brand">
          <div className="brand-mark">
            <span className="brand-glyph">
              <span />
            </span>
            <div>
              <h1>{t.appTitle}</h1>
              <div className="tag">{t.appTag}</div>
            </div>
          </div>
        </div>
        <nav className="nav">
          {sections.map((key) => (
            <button key={key} aria-current={section === key ? 'page' : undefined} onClick={() => setSection(key)}>
              <span>{t.nav[key]}</span>
              <Counter section={key} stats={stats} />
            </button>
          ))}
        </nav>
        <div className="sidebar-foot">
          <span>PostgreSQL · event-sourced</span>
          <a href="http://localhost:3001/d/workflow-engine" target="_blank" rel="noreferrer">
            Grafana ↗
          </a>
          <a href="http://localhost:9090/targets" target="_blank" rel="noreferrer">
            Prometheus ↗
          </a>
        </div>
      </aside>

      <div className="main">
        <header className="topbar">
          <div>
            <h2>{title[section]}</h2>
            {subtitle[section] && <div className="sub">{subtitle[section]}</div>}
          </div>
          <div className="topbar-tools">
            {error && <span className="chip failed">{t.requestFailed}</span>}
            <button className={`btn btn-sm ${auto ? '' : 'off'}`} aria-pressed={auto} onClick={() => setAuto(!auto)}>
              {t.autoRefresh}
            </button>
            <button className="btn btn-sm" onClick={refresh}>
              {t.refresh}
            </button>
            <LocaleSwitch />
          </div>
        </header>

        <div className="content">
          <StatsStrip stats={stats} />
          {section === 'runs' && <RunsView revision={revision} />}
          {section === 'pipelines' && <BuilderView revision={revision} onPublished={refresh} />}
          {section === 'deadLetters' && <DeadLettersView revision={revision} onChanged={refresh} />}
          {section === 'schedules' && <SchedulesView revision={revision} onChanged={refresh} />}
          {section === 'workers' && <WorkersView revision={revision} />}
          {section === 'observability' && <ObservabilityView stats={stats} />}
        </div>
      </div>
    </div>
  );
}

function Counter({ section, stats }: { section: Section; stats: Stats | null }) {
  const value =
    section === 'runs'
      ? stats?.runs.total ?? 0
      : section === 'deadLetters'
        ? stats?.deadLetters ?? 0
        : section === 'workers'
          ? stats?.workers ?? 0
          : section === 'pipelines'
            ? stats?.workflows ?? 0
            : null;
  if (value === null) return null;
  // The runs badge counts history, so it only turns red for work that is stuck:
  // a queue that is not draining. Dead letters always alert on their own count.
  const alert = (stats?.runs.queued ?? 0) > 0 || (section === 'deadLetters' && value > 0);
  return <span className={`count ${alert ? 'alert' : ''}`}>{value}</span>;
}

function StatsStrip({ stats }: { stats: Stats | null }) {
  const { t } = useLocale();
  if (!stats) return null;
  const items = [
    { label: t.stats.runs, value: stats.runs.total ?? 0, alarm: false },
    { label: t.stats.queued, value: stats.queueDepth, alarm: false },
    { label: t.stats.inFlight, value: stats.running, alarm: false },
    { label: t.stats.deadLetters, value: stats.deadLetters, alarm: stats.deadLetters > 0 },
    { label: t.stats.workers, value: stats.workers, alarm: stats.workers === 0 },
    { label: t.stats.workflows, value: stats.workflows, alarm: false },
  ];
  return (
    <div className="stats">
      {items.map((item) => (
        <div key={item.label} className={`stat ${item.alarm ? 'alarm' : ''}`}>
          <b>{item.value}</b>
          <span>{item.label}</span>
        </div>
      ))}
    </div>
  );
}

ReactDOM.createRoot(document.getElementById('root') as HTMLElement).render(
  <LocaleProvider>
    <Shell />
  </LocaleProvider>,
);
