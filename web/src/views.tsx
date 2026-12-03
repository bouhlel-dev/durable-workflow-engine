import { Fragment, useEffect, useState } from 'react';
import { api, type DeadLetter, type Schedule, type Stats, type WorkerInfo, type Workflow } from './api';
import { Banner, Copy, Empty, Panel, StatusChip, Time, useLocale } from './ui';

export function DeadLettersView({ revision, onChanged }: { revision: number; onChanged: () => void }) {
  const { t } = useLocale();
  const [items, setItems] = useState<DeadLetter[]>([]);
  const [error, setError] = useState('');

  useEffect(() => {
    let alive = true;
    api
      .deadLetters()
      .then((page) => alive && setItems(page.items))
      .catch((e: Error) => alive && setError(e.message));
    return () => {
      alive = false;
    };
  }, [revision]);

  const act = async (fn: () => Promise<unknown>) => {
    setError('');
    try {
      await fn();
      setItems((await api.deadLetters()).items);
      onChanged();
    } catch (e) {
      setError(e instanceof Error ? e.message : t.requestFailed);
    }
  };

  const open = items.filter((item) => !item.resolvedAt).length;

  return (
    <Panel title={`${t.deadLetters.heading} · ${open} ${t.deadLetters.open.toLowerCase()}`}>
      <div className="stack">
        {error && <Banner kind="error">{error}</Banner>}
        <table>
          <thead>
            <tr>
              <th>{t.runs.workflow}</th>
              <th>{t.detail.step}</th>
              <th>{t.deadLetters.reason}</th>
              <th className="num">{t.deadLetters.since}</th>
              <th>{t.detail.state}</th>
              <th></th>
            </tr>
          </thead>
          <tbody>
            {items.map((item) => (
              <tr key={item.id}>
                <td>
                  <span className="row-title">{item.workflowName}</span>
                  <div className="row-sub">
                    <Copy value={item.runId} label={item.runId} />
                  </div>
                </td>
                <td className="mono">{item.stepName}</td>
                <td style={{ maxWidth: 420 }}>
                  <span title={item.reason}>{item.reason}</span>
                </td>
                <td className="num">
                  <Time value={item.createdAt} />
                </td>
                <td>{item.resolvedAt ? <span className="chip succeeded">{t.deadLetters.resolved}</span> : <StatusChip status="dead_letter" />}</td>
                <td style={{ textAlign: 'right', whiteSpace: 'nowrap' }}>
                  <button className="btn btn-sm" onClick={() => void act(() => api.retryStep(item.stepRunId))}>
                    {t.deadLetters.retry}
                  </button>{' '}
                  {!item.resolvedAt && (
                    <button className="btn btn-sm" onClick={() => void act(() => api.resolveDeadLetter(item.id))}>
                      {t.deadLetters.resolve}
                    </button>
                  )}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
        {!items.length && <Empty>{t.deadLetters.empty}</Empty>}
      </div>
    </Panel>
  );
}

export function SchedulesView({ revision, onChanged }: { revision: number; onChanged: () => void }) {
  const { t } = useLocale();
  const [items, setItems] = useState<Schedule[]>([]);
  const [workflows, setWorkflows] = useState<Workflow[]>([]);
  const [workflow, setWorkflow] = useState('document-pipeline');
  const [cron, setCron] = useState('*/5 * * * *');
  const [message, setMessage] = useState<{ tone?: 'error'; text: string } | null>(null);

  useEffect(() => {
    let alive = true;
    void Promise.all([api.schedules(), api.workflows()])
      .then(([schedulePage, workflowPage]) => {
        if (!alive) return;
        setItems(schedulePage.items);
        setWorkflows(workflowPage.items);
        const published = workflowPage.items.find((w) => w.status === 'published');
        if (published) setWorkflow((current) => (current === 'document-pipeline' && !workflowPage.items.some((w) => w.name === current) ? published.name : current));
      })
      .catch((e: Error) => alive && setMessage({ tone: 'error', text: e.message }));
    return () => {
      alive = false;
    };
  }, [revision]);

  const act = async (fn: () => Promise<unknown>, text: string) => {
    setMessage(null);
    try {
      await fn();
      setItems((await api.schedules()).items);
      onChanged();
      setMessage({ text });
    } catch (e) {
      setMessage({ tone: 'error', text: e instanceof Error ? e.message : t.requestFailed });
    }
  };

  const names = [...new Set(workflows.filter((w) => w.status === 'published').map((w) => w.name))];

  return (
    <Panel title={t.schedules.heading}>
      <div className="stack">
        {message && (
          <Banner kind={message.tone} onClose={() => setMessage(null)}>
            {message.text}
          </Banner>
        )}
        <div className="toolbar-form">
          <div className="field">
            <label>{t.schedules.workflow}</label>
            <select value={workflow} onChange={(e) => setWorkflow(e.target.value)}>
              {names.map((name) => (
                <option key={name} value={name}>
                  {name}
                </option>
              ))}
            </select>
          </div>
          <div className="field">
            <label>{t.schedules.cron}</label>
            <input value={cron} onChange={(e) => setCron(e.target.value)} style={{ width: 150, fontFamily: 'var(--mono)' }} />
          </div>
          <button className="btn btn-primary" onClick={() => void act(() => api.createSchedule(workflow, cron, {}), t.schedules.created)}>
            {t.schedules.create}
          </button>
        </div>
        <p className="hint">{t.schedules.cronHint}</p>
        <table>
          <thead>
            <tr>
              <th>{t.runs.workflow}</th>
              <th>{t.schedules.cron}</th>
              <th className="num">{t.schedules.next}</th>
              <th></th>
            </tr>
          </thead>
          <tbody>
            {items.map((item) => (
              <tr key={item.id}>
                <td className="row-title">{item.workflowName}</td>
                <td className="mono">{item.cron}</td>
                <td className="num">{new Date(item.nextRunAt).toLocaleString()}</td>
                <td style={{ textAlign: 'right' }}>
                  <button className="btn btn-sm btn-danger" onClick={() => void act(() => api.deleteSchedule(item.id), t.schedules.deleted)}>
                    {t.schedules.delete}
                  </button>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
        {!items.length && <Empty>{t.schedules.empty}</Empty>}
      </div>
    </Panel>
  );
}

export function WorkersView({ revision }: { revision: number }) {
  const { t } = useLocale();
  const [items, setItems] = useState<WorkerInfo[]>([]);
  const [error, setError] = useState('');

  useEffect(() => {
    let alive = true;
    api
      .workers()
      .then((page) => alive && setItems(page.items))
      .catch((e: Error) => alive && setError(e.message));
    return () => {
      alive = false;
    };
  }, [revision]);

  return (
    <Panel title={t.workers.heading}>
      <div className="stack">
        {error && <Banner kind="error">{error}</Banner>}
        <table>
          <thead>
            <tr>
              <th>{t.workers.id}</th>
              <th className="num">{t.workers.lastSeen}</th>
              <th className="num">{t.workers.tasks}</th>
              <th className="num">{t.workers.handled}</th>
              <th>{t.workers.state}</th>
            </tr>
          </thead>
          <tbody>
            {items.map((worker) => (
              <tr key={worker.id}>
                <td className="mono">{worker.id}</td>
                <td className="num">
                  <Time value={worker.lastSeenAt} />
                </td>
                <td className="num">{worker.tasks}</td>
                <td className="num">{worker.handled}</td>
                <td>
                  {worker.active ? <span className="chip succeeded">{t.workers.active}</span> : <span className="chip cancelled">{t.workers.idle}</span>}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
        {!items.length && <Empty>{t.workers.empty}</Empty>}
      </div>
    </Panel>
  );
}

export function ObservabilityView({ stats }: { stats: Stats | null }) {
  const { t } = useLocale();
  const links = [
    { label: t.observability.grafana, url: 'http://localhost:3001/d/workflow-engine/workflow-engine?orgId=1&refresh=5s' },
    { label: t.observability.prometheus, url: 'http://localhost:9090/targets' },
    { label: 'API /metrics', url: 'http://localhost:8088/metrics' },
    { label: t.observability.tempo, url: 'http://localhost:3200/status/version' },
  ];
  return (
    <div className="grid-2">
      <Panel title={t.observability.links}>
        <div className="stack">
          <div className="links-list">
            {links.map((link) => (
              <a key={link.url} href={link.url} target="_blank" rel="noreferrer">
                <span>{link.label}</span>
                <span className="url">{link.url.replace('http://', '')}</span>
              </a>
            ))}
          </div>
        </div>
      </Panel>
      <Panel title={t.observability.metrics}>
        {!stats ? (
          t.loading
        ) : (
          <dl className="kv">
            <dt>queue_depth</dt>
            <dd className="mono">{stats.queueDepth}</dd>
            <dt>steps_in_flight</dt>
            <dd className="mono">{stats.running}</dd>
            <dt>dead_letters_open</dt>
            <dd className="mono">{stats.deadLetters}</dd>
            <dt>workers_active</dt>
            <dd className="mono">{stats.workers}</dd>
            {Object.entries(stats.runs)
              .filter(([key]) => key !== 'total')
              .map(([key, value]) => (
                <Fragment key={key}>
                  <dt>runs_{key}</dt>
                  <dd className="mono">{value}</dd>
                </Fragment>
              ))}
          </dl>
        )}
      </Panel>
    </div>
  );
}
