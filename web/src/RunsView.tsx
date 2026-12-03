import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { api, formatDuration, runDuration, shortId, type Run, type Workflow } from './api';
import { RunInspector } from './RunInspector';
import { Banner, Empty, StatusChip, Time, useLocale } from './ui';

const statusFilters = ['all', 'queued', 'running', 'succeeded', 'failed', 'cancelled'] as const;

export function RunsView({ revision }: { revision: number }) {
  const { t, locale } = useLocale();
  const [runs, setRuns] = useState<Run[]>([]);
  const [workflows, setWorkflows] = useState<Workflow[]>([]);
  const [status, setStatus] = useState<string>('all');
  const [workflow, setWorkflow] = useState('all');
  const [query, setQuery] = useState('');
  const [selected, setSelected] = useState<string | null>(null);
  const [error, setError] = useState('');

  const load = useCallback(async () => {
    try {
      const [runPage, workflowPage] = await Promise.all([api.runs({ status, workflow }), api.workflows()]);
      setRuns(runPage.items);
      setWorkflows(workflowPage.items);
      setError('');
      setSelected((current) => current ?? runPage.items[0]?.id ?? null);
    } catch (e) {
      setError(e instanceof Error ? e.message : t.requestFailed);
    }
  }, [status, workflow, t.requestFailed]);

  useEffect(() => {
    void load();
  }, [load, revision]);

  const visible = useMemo(() => {
    const needle = query.trim().toLowerCase();
    if (!needle) return runs;
    return runs.filter((run) => run.id.toLowerCase().includes(needle) || run.workflowName.toLowerCase().includes(needle));
  }, [runs, query]);

  const names = useMemo(() => [...new Set(workflows.map((w) => w.name))], [workflows]);

  return (
    <>
      {error && <Banner kind="error">{error}</Banner>}
      <div className="split">
        <section className="panel">
          <div className="panel-head">
            <h3>{t.runs.heading}</h3>
            <DemoLauncher workflows={names} onSubmitted={() => void load()} />
          </div>
          <div className="panel-body" style={{ paddingBottom: 10 }}>
            <div className="filters">
              <div className="seg">
                {statusFilters.map((key) => (
                  <button key={key} aria-pressed={status === key} onClick={() => setStatus(key)}>
                    {t.status[key]}
                  </button>
                ))}
              </div>
              <select value={workflow} onChange={(e) => setWorkflow(e.target.value)} aria-label={t.runs.workflow}>
                <option value="all">{t.runs.allWorkflows}</option>
                {names.map((name) => (
                  <option key={name} value={name}>
                    {name}
                  </option>
                ))}
              </select>
              <input value={query} onChange={(e) => setQuery(e.target.value)} placeholder={t.runs.search} style={{ flex: 1, minWidth: 150 }} />
            </div>
          </div>
          <div className="table-wrap">
            <table>
              <thead>
                <tr>
                  <th>{t.runs.workflow}</th>
                  <th>{t.detail.state}</th>
                  <th className="num">{t.runs.progress}</th>
                  <th className="num">{t.runs.duration}</th>
                  <th className="num">{t.runs.created}</th>
                </tr>
              </thead>
              <tbody>
                {visible.map((run) => {
                  const elapsed = runDuration(run);
                  return (
                    <tr key={run.id} aria-selected={selected === run.id} onClick={() => setSelected(run.id)}>
                      <td>
                        <span className="row-title">{run.workflowName}</span>
                        <div className="row-sub">
                          v{run.workflowVersion} · {shortId(run.id, 6)}
                        </div>
                      </td>
                      <td>
                        <StatusChip status={run.status} />
                      </td>
                      <td className="num">
                        <span className={`progress ${run.stepFailed ? 'failed' : ''}`}>
                          <span className={`bar ${run.stepFailed ? 'failed' : ''}`}>
                            <i style={{ width: `${run.stepTotal ? (run.stepDone / run.stepTotal) * 100 : 0}%` }} />
                          </span>
                          {run.stepDone}/{run.stepTotal}
                        </span>
                      </td>
                      <td className="num">{elapsed ? formatDuration(elapsed) : '—'}</td>
                      <td className="num">
                        <Time value={run.createdAt} withSeconds={false} />
                        {run.status === 'scheduled' && <div className="row-sub">{new Date(run.scheduledFor).toLocaleTimeString(locale)}</div>}
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
            {!visible.length && <Empty>{t.runs.empty}</Empty>}
          </div>
        </section>

        <RunInspector run={selected} onChanged={() => void load()} />
      </div>
    </>
  );
}

function DemoLauncher({ workflows, onSubmitted }: { workflows: string[]; onSubmitted: () => void }) {
  const { t } = useLocale();
  const [open, setOpen] = useState(false);
  const demo = workflows.includes('document-pipeline') ? 'document-pipeline' : workflows[0];

  return (
    <>
      <button className="btn btn-sm" onClick={() => setOpen(true)} disabled={!demo}>
        {t.runs.submitDemo}
      </button>
      {open && <DemoDialog workflow={demo} onClose={() => setOpen(false)} onSubmitted={onSubmitted} />}
    </>
  );
}

function DemoDialog({ workflow, onClose, onSubmitted }: { workflow: string; onClose: () => void; onSubmitted: () => void }) {
  const { t } = useLocale();
  const input = useRef<HTMLInputElement>(null);
  const [file, setFile] = useState<File | null>(null);
  const [busy, setBusy] = useState(false);
  const [status, setStatus] = useState('');
  const [error, setError] = useState('');

  const submit = async () => {
    if (!file) return;
    setBusy(true);
    setError('');
    try {
      const uploaded = await api.upload(file);
      const submitted = await api.submitRun(workflow, { path: uploaded.path });
      setStatus(submitted.idempotentReplay ? t.detail.replayed : t.demo.running);
      onSubmitted();
      setTimeout(onClose, 900);
    } catch (e) {
      setError(e instanceof Error ? e.message : t.requestFailed);
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="modal-backdrop" onClick={onClose}>
      <div className="modal" onClick={(e) => e.stopPropagation()}>
        <header>
          <h3>{t.demo.heading}</h3>
          <button className="copy-btn" onClick={onClose}>
            {t.close}
          </button>
        </header>
        <p className="hint">{t.demo.body}</p>
        <div className="field">
          <label>{t.demo.file}</label>
          <input
            ref={input}
            type="file"
            accept=".pdf,.png,.jpg,.jpeg,.tif,.tiff"
            onChange={(e) => setFile(e.target.files?.[0] ?? null)}
          />
          <span className="hint">{file ? file.name : t.demo.noFile}</span>
        </div>
        <p className="hint">{t.demo.llmOff}</p>
        {error && <Banner kind="error">{error}</Banner>}
        {status && <Banner>{status}</Banner>}
        <footer>
          <button className="btn" onClick={onClose}>
            {t.close}
          </button>
          <button className="btn btn-primary" disabled={!file || busy} onClick={() => void submit()}>
            {busy ? <span className="spinner" /> : null}
            {busy ? t.demo.uploading : t.demo.start}
          </button>
        </footer>
      </div>
    </div>
  );
}
