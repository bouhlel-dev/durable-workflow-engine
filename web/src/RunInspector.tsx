import { useEffect, useMemo, useState, type ReactNode } from 'react';
import { api, formatDuration, runDuration, shortId, type LogLine, type RunDetail as Detail, type RunEvent, type RunTrace, type Step } from './api';
import { Banner, Copy, Empty, Panel, RunId, StatusChip, Time, useLocale } from './ui';

type Tab = 'steps' | 'graph' | 'trace' | 'results' | 'logs' | 'events';

export function RunInspector({ run, onChanged }: { run: string | null; onChanged: () => void }) {
  const { t } = useLocale();
  const [detail, setDetail] = useState<Detail | null>(null);
  const [logs, setLogs] = useState<LogLine[]>([]);
  const [trace, setTrace] = useState<RunTrace | null>(null);
  const [traceError, setTraceError] = useState('');
  const [tab, setTab] = useState<Tab>('steps');
  const [error, setError] = useState('');

  const load = useMemo(
    () => async () => {
      if (!run) return;
      const [nextDetail, nextLogs] = await Promise.all([api.run(run), api.logs(run)]);
      setDetail(nextDetail);
      setLogs(nextLogs.items);
    },
    [run],
  );

  useEffect(() => {
    if (!run) {
      setDetail(null);
      setLogs([]);
      return;
    }
    let alive = true;
    setError('');
    setTrace(null);
    setTraceError('');
    void load().catch((e: Error) => alive && setError(e.message));
    return () => {
      alive = false;
    };
  }, [run, load]);

  // Fetched only when the tab opens: a run submitted before tracing existed has no
  // trace, and that belongs in the panel body rather than an error banner.
  useEffect(() => {
    if (!run || tab !== 'trace' || trace || traceError) return;
    let alive = true;
    api
      .trace(run)
      .then((next) => alive && setTrace(next))
      .catch((e: Error) => alive && setTraceError(e.message));
    return () => {
      alive = false;
    };
  }, [run, tab, trace, traceError]);

  if (!run) return <Panel title={t.detail.actions}>{t.detail.selectRun}</Panel>;

  const summary = detail?.run;
  const names: Record<Tab, string> = { steps: t.detail.timeline, graph: t.detail.dag, trace: t.detail.trace, results: t.detail.results, logs: t.detail.logs, events: t.detail.events };
  const counts: Partial<Record<Tab, number>> = { trace: trace?.spans.length, logs: logs.length, events: detail?.events.length };
  const act = async (fn: () => Promise<unknown>) => {
    setError('');
    try {
      await fn();
      await load();
      onChanged();
    } catch (e) {
      setError(e instanceof Error ? e.message : t.requestFailed);
    }
  };

  return (
    <div className="stack">
      {error && (
        <Banner kind="error" onClose={() => setError('')}>
          {error}
        </Banner>
      )}
      <Panel
        title={summary ? `${summary.workflowName} · v${summary.workflowVersion}` : t.loading}
        actions={
          <>
            <button className="btn btn-sm" onClick={() => void load()}>
              {t.refresh}
            </button>
            {summary && ['failed', 'cancelled'].includes(summary.status) && (
              <button className="btn btn-sm" onClick={() => void act(() => api.retryRun(run))}>
                {t.detail.retryRun}
              </button>
            )}
            {summary && ['queued', 'running', 'scheduled'].includes(summary.status) && (
              <button className="btn btn-sm btn-danger" onClick={() => window.confirm(t.detail.confirmCancel) && void act(() => api.cancelRun(run))}>
                {t.detail.cancelRun}
              </button>
            )}
          </>
        }
      >
        {!summary ? (
          t.loading
        ) : (
          <div className="stack">
            <div style={{ display: 'flex', gap: 10, alignItems: 'center', flexWrap: 'wrap' }}>
              <StatusChip status={summary.status} />
              <RunId id={summary.id} />
            </div>
            <dl className="kv">
              <dt>{t.runs.progress}</dt>
              <dd className="mono">
                {summary.stepDone}/{summary.stepTotal}
                {summary.stepFailed > 0 ? ` · ${summary.stepFailed} ✕` : ''}
              </dd>
              <dt>{t.runs.duration}</dt>
              <dd className="mono">{runDuration(summary) ? formatDuration(runDuration(summary) as number) : '—'}</dd>
              <dt>{t.detail.idempotencyKey}</dt>
              <dd className="mono">{summary.idempotencyKey ?? t.detail.none}</dd>
              <dt>{t.detail.started}</dt>
              <dd>
                <Time value={summary.startedAt} />
              </dd>
              <dt>{t.detail.finished}</dt>
              <dd>
                <Time value={summary.finishedAt} />
              </dd>
            </dl>
          </div>
        )}
      </Panel>

      <section className="panel">
        <div className="tabs" role="tablist">
          {(['steps', 'graph', 'trace', 'results', 'logs', 'events'] as Tab[]).map((key) => (
            <button key={key} role="tab" aria-selected={tab === key} onClick={() => setTab(key)}>
              {counts[key] ? `${names[key]} (${counts[key]})` : names[key]}
            </button>
          ))}
        </div>
        <div className="panel-body tight">
          {!detail ? (
            <div style={{ padding: 14 }}>{t.loading}</div>
          ) : tab === 'steps' ? (
            <StepTable steps={detail.steps} onChanged={onChanged} />
          ) : tab === 'graph' ? (
            <div className="graph-wrap">
              <StepGraph steps={detail.steps} />
            </div>
          ) : tab === 'trace' ? (
            <TraceWaterfall trace={trace} error={traceError} />
          ) : tab === 'results' ? (
            <div style={{ padding: 14 }}>
              <Results steps={detail.steps} />
            </div>
          ) : tab === 'logs' ? (
            <LogView lines={logs} />
          ) : (
            <EventTable events={detail.events} steps={detail.steps} />
          )}
        </div>
      </section>
    </div>
  );
}

function StepTable({ steps, onChanged }: { steps: Step[]; onChanged: () => void }) {
  const { t } = useLocale();
  const [open, setOpen] = useState<string | null>(null);
  return (
    <table className="steps">
      <thead>
        <tr>
          <th>{t.detail.step}</th>
          <th>{t.detail.state}</th>
          <th className="num">{t.detail.attempt}</th>
          <th className="num">{t.runs.duration}</th>
          <th>{t.detail.worker}</th>
          <th></th>
        </tr>
      </thead>
      <tbody>
        {steps.map((step) => (
          <StepRow key={step.id} step={step} open={open === step.id} toggle={() => setOpen(open === step.id ? null : step.id)} onRetry={onChanged} />
        ))}
      </tbody>
    </table>
  );
}

function StepRow({ step, open, toggle, onRetry }: { step: Step; open: boolean; toggle: () => void; onRetry: () => void }) {
  const { t } = useLocale();
  const retryable = ['failed', 'dead_letter', 'cancelled'].includes(step.status);
  return (
    <>
      <tr onClick={toggle} aria-selected={open}>
        <td>
          <span className={`dot ${step.status}`} />
          <span className="row-title">{step.name}</span>
          <div className="row-sub">{step.activity}</div>
        </td>
        <td>
          <StatusChip status={step.status} />
        </td>
        <td className="num">
          {step.attempt}/{step.maxAttempts}
        </td>
        <td className="num">{step.durationMs ? formatDuration(step.durationMs) : '—'}</td>
        <td className="row-sub">{step.leaseOwner ? shortId(step.leaseOwner, 6) : '—'}</td>
        <td style={{ textAlign: 'right' }}>
          {retryable && (
            <button
              className="btn btn-sm"
              onClick={(e) => {
                e.stopPropagation();
                void api.retryStep(step.id).then(onRetry);
              }}
            >
              {t.detail.retryStep}
            </button>
          )}
        </td>
      </tr>
      {open && (
        <tr>
          <td colSpan={6} className="step-detail">
            <dl className="kv">
              <dt>{t.detail.idempotencyKey}</dt>
              <dd className="mono">{step.idempotencyKey}</dd>
              {step.dependsOn.length > 0 && (
                <>
                  <dt>dependsOn</dt>
                  <dd className="mono">{step.dependsOn.join(', ')}</dd>
                </>
              )}
            </dl>
            <JsonBlock label={t.detail.input} value={step.input} />
            {step.error && <JsonBlock label={t.detail.error} value={step.error} tone="error" />}
            {step.output && <JsonBlock label={t.detail.output} value={step.output} />}
          </td>
        </tr>
      )}
    </>
  );
}

function JsonBlock({ label, value, tone }: { label: string; value: unknown; tone?: 'error' }) {
  return (
    <div>
      <div className="hint" style={{ marginBottom: 4, color: tone === 'error' ? 'var(--failed)' : undefined }}>
        {label}
      </div>
      <pre className="json">{typeof value === 'string' ? value : JSON.stringify(value, null, 2)}</pre>
    </div>
  );
}

function TraceWaterfall({ trace, error }: { trace: RunTrace | null; error: string }) {
  const { t } = useLocale();
  if (error) return <Empty>{error}</Empty>;
  if (!trace) return <div style={{ padding: 14 }}>{t.loading}</div>;
  if (!trace.spans.length) return <Empty>{t.detail.noSpans}</Empty>;
  const total = Math.max(...trace.spans.map((span) => span.offsetMs + span.durationMs), 1);
  return (
    <div className="trace">
      <div className="trace-head">
        <span>{t.detail.traceId}</span>
        <Copy value={trace.traceId} label={trace.traceId} />
        <span className="total mono">
          {trace.spans.length} {t.detail.spans} · {formatDuration(total)}
        </span>
      </div>
      {trace.spans.map((span) => (
        <div key={span.id} className="trace-row">
          <div className="trace-label" style={{ paddingLeft: span.depth * 13 }}>
            <span className="svc">{span.service}</span>
            <span className="nm" title={span.name}>
              {span.name}
            </span>
          </div>
          <div className="trace-track">
            <span className="trace-bar" data-service={span.service} style={{ left: `${(span.offsetMs / total) * 100}%`, width: `${Math.max((span.durationMs / total) * 100, 1)}%` }} />
          </div>
          <div className="trace-ms">{formatDuration(span.durationMs)}</div>
        </div>
      ))}
    </div>
  );
}

function LogView({ lines }: { lines: LogLine[] }) {
  const { t } = useLocale();
  if (!lines.length) return <Empty>{t.detail.noLogs}</Empty>;
  return (
    <div className="log">
      {lines.map((line) => (
        <div key={line.seq} className={`log-line ${line.level}`}>
          <span className="ts">{new Date(line.at).toLocaleTimeString()}</span>
          <span className="lv">{line.level.toUpperCase()}</span>
          <span>
            {line.source ? `[${line.source}] ` : ''}
            {line.message}
          </span>
        </div>
      ))}
    </div>
  );
}

function EventTable({ events, steps }: { events: RunEvent[]; steps: Step[] }) {
  const names = useMemo(() => new Map(steps.map((s) => [s.id, s.name])), [steps]);
  return (
    <table>
      <thead>
        <tr>
          <th className="num">seq</th>
          <th>event</th>
          <th>step</th>
          <th>payload</th>
        </tr>
      </thead>
      <tbody>
        {events.map((event) => (
          <tr key={event.id}>
            <td className="num">{event.id}</td>
            <td>
              <code>{event.type}</code>
            </td>
            <td className="row-sub">{event.stepRunId ? names.get(event.stepRunId) ?? shortId(event.stepRunId, 4) : '—'}</td>
            <td className="row-sub">{JSON.stringify(event.payload)}</td>
          </tr>
        ))}
      </tbody>
    </table>
  );
}

function Results({ steps }: { steps: Step[] }) {
  const { t } = useLocale();
  const extract = steps.find((s) => s.activity === 'document.extract');
  const translations = steps.filter((s) => s.activity === 'document.translate');
  const summary = steps.find((s) => s.activity === 'document.summarize');
  if (!extract && !translations.length && !summary) return <Empty>{t.empty}</Empty>;
  const asText = (value: unknown) => (typeof value === 'string' ? value : '');
  return (
    <div className="docs">
      {extract?.output && (
        <Block title={`${t.detail.extracted} · ${asText(extract.output.detectedLanguage).toUpperCase()} · ${String(extract.output.pages ?? 1)}p`}>
          {asText(extract.output.text) || t.detail.none}
        </Block>
      )}
      {translations.map((step) => (
        <Block key={step.id} title={`${t.detail.translation}: ${String(step.output?.targetLanguage ?? step.name)}`} meta={asText(step.output?.engine)}>
          {step.output ? asText(step.output.text) || t.detail.none : t.detail.none}
        </Block>
      ))}
      {summary?.output && (
        <Block title={t.detail.summary} meta={asText(summary.output.engine)}>
          {asText(summary.output.summary) || t.detail.none}
        </Block>
      )}
    </div>
  );
}

function Block({ title, meta, children }: { title: string; meta?: string; children: ReactNode }) {
  return (
    <div className="doc-block">
      <header>
        <span>{title}</span>
        {meta && <span className="hint mono">{meta}</span>}
      </header>
      <div className="text">{children}</div>
    </div>
  );
}

const NODE_W = 178;
const NODE_H = 74;

export function StepGraph({ steps }: { steps: Step[] }) {
  const layout = useMemo(() => positionSteps(steps), [steps]);
  const bounds = useMemo(() => {
    let maxX = 0;
    let maxY = 0;
    layout.forEach((p) => {
      maxX = Math.max(maxX, p.x + NODE_W + 24);
      maxY = Math.max(maxY, p.y + NODE_H + 24);
    });
    return { width: Math.max(maxX, 320), height: Math.max(maxY, 220) };
  }, [layout]);
  const byName = useMemo(() => new Map(steps.map((s) => [s.name, s.id])), [steps]);
  return (
    <div className="graph-inner" style={{ width: bounds.width, height: bounds.height }}>
      <svg className="graph-edges" width={bounds.width} height={bounds.height} aria-hidden="true">
        <defs>
          <marker id="wf-arrow" viewBox="0 0 10 10" refX="8" refY="5" markerWidth="6" markerHeight="6" orient="auto-start-reverse">
            <path d="M 0 0 L 10 5 L 0 10 z" fill="var(--line-strong)" />
          </marker>
        </defs>
        {steps.flatMap((step) =>
          step.dependsOn.map((dep) => {
            const from = layout.get(byName.get(dep) ?? '');
            const to = layout.get(step.id);
            if (!from || !to) return null;
            const x1 = from.x + NODE_W / 2;
            const y1 = from.y + NODE_H;
            const x2 = to.x + NODE_W / 2;
            const y2 = to.y;
            return <path key={`${dep}-${step.id}`} d={`M ${x1} ${y1} C ${x1} ${y1 + 26}, ${x2} ${y2 - 26}, ${x2} ${y2}`} fill="none" stroke="var(--line-strong)" strokeWidth={1.5} markerEnd="url(#wf-arrow)" />;
          }),
        )}
      </svg>
      {steps.map((step) => {
        const at = layout.get(step.id);
        if (!at) return null;
        return (
          <article key={step.id} className={`step-node ${step.status}`} style={{ left: at.x, top: at.y }}>
            <div className="name">
              <span className={`dot ${step.status}`} />
              {step.name}
            </div>
            <div className="kind">{step.activity}</div>
            <div className="meta">
              <span>
                {step.attempt}/{step.maxAttempts}
              </span>
              <span>{step.durationMs ? formatDuration(step.durationMs) : '—'}</span>
            </div>
          </article>
        );
      })}
    </div>
  );
}

function positionSteps(steps: Step[]) {
  const byName = new Map(steps.map((s) => [s.name, s]));
  const depth = new Map<string, number>();
  const rank = (name: string, trail: Set<string>): number => {
    const known = depth.get(name);
    if (known !== undefined) return known;
    if (trail.has(name)) return 0;
    trail.add(name);
    const step = byName.get(name);
    const value = step && step.dependsOn.length ? Math.max(...step.dependsOn.map((dep) => rank(dep, trail))) + 1 : 0;
    depth.set(name, value);
    return value;
  };
  steps.forEach((step) => rank(step.name, new Set()));
  const columns = new Map<number, string[]>();
  steps.forEach((step) => {
    const level = depth.get(step.name) ?? 0;
    columns.set(level, [...(columns.get(level) ?? []), step.id]);
  });
  const placed = new Map<string, { x: number; y: number }>();
  [...columns.entries()]
    .sort((a, b) => a[0] - b[0])
    .forEach(([level, ids]) => ids.forEach((id, index) => placed.set(id, { x: 24 + level * (NODE_W + 46), y: 20 + index * (NODE_H + 24) })));
  return placed;
}
