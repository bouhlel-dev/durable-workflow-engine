export const API = (import.meta.env.VITE_API_BASE_URL as string | undefined) ?? '';

export type Run = {
  id: string;
  workflowId: string;
  workflowName: string;
  workflowVersion: number;
  status: 'scheduled' | 'queued' | 'running' | 'succeeded' | 'failed' | 'cancelled';
  idempotencyKey: string | null;
  input: Record<string, unknown>;
  scheduledFor: string;
  startedAt: string | null;
  finishedAt: string | null;
  createdAt: string;
  traceId: string;
  stepTotal: number;
  stepDone: number;
  stepFailed: number;
};

export type Step = {
  id: string;
  name: string;
  activity: string;
  status: 'blocked' | 'queued' | 'leased' | 'running' | 'succeeded' | 'failed' | 'cancelled' | 'dead_letter';
  attempt: number;
  maxAttempts: number;
  dependsOn: string[];
  input: Record<string, unknown>;
  output: Record<string, unknown> | null;
  error: { message?: string; type?: string } | null;
  leaseOwner: string | null;
  idempotencyKey: string;
  startedAt: string | null;
  finishedAt: string | null;
  durationMs: number;
};

export type RunEvent = {
  id: number;
  type: string;
  stepRunId: string | null;
  payload: Record<string, unknown>;
  occurredAt: string;
};

export type TraceSpan = {
  id: string;
  parent?: string;
  name: string;
  service: string;
  kind?: string;
  offsetMs: number;
  durationMs: number;
  depth: number;
  attributes?: Record<string, string>;
};

export type RunTrace = { traceId: string; spans: TraceSpan[] };

export type LogLine = {
  seq: number;
  at: string;
  level: 'info' | 'warn' | 'error';
  type: string;
  source: string;
  message: string;
  payload: Record<string, unknown>;
};

export type Workflow = {
  id: string;
  name: string;
  version: number;
  status: string;
  concurrencyLimit: number;
  createdAt: string;
  spec: {
    description?: string;
    concurrencyLimit?: number;
    steps: {
      id: string;
      kind: string;
      dependsOn?: string[];
      input?: unknown;
      retry?: { maxAttempts?: number; initialBackoff?: string; maxBackoff?: string };
      timeout?: string;
    }[];
  };
};

export type DeadLetter = {
  id: string;
  stepRunId: string;
  runId: string;
  workflowName: string;
  stepName: string;
  reason: string;
  payload: Record<string, unknown>;
  createdAt: string;
  resolvedAt: string | null;
};

export type Schedule = {
  id: string;
  workflowName: string;
  cron: string;
  input: Record<string, unknown>;
  nextRunAt: string;
  enabled: boolean;
};

export type WorkerInfo = { id: string; lastSeenAt: string; tasks: number; handled: number; active: boolean };

export type Artifact = {
  id: string;
  runId: string | null;
  kind: string;
  filename: string;
  contentType: string | null;
  sizeBytes: number;
  createdAt: string;
};

export type Stats = {
  runs: Record<string, number>;
  queueDepth: number;
  running: number;
  deadLetters: number;
  workers: number;
  workflows: number;
};

export type RunDetail = { run: Run; steps: Step[]; events: RunEvent[] };

async function request<T>(path: string, init?: RequestInit): Promise<T> {
  const response = await fetch(`${API}${path}`, init);
  if (!response.ok) {
    let detail = `${response.status} ${response.statusText}`;
    try {
      const body = (await response.json()) as { error?: string };
      if (body.error) detail = body.error;
    } catch {
      /* a non-JSON gateway error keeps the status text */
    }
    throw new Error(detail);
  }
  if (response.status === 204) return undefined as T;
  return (await response.json()) as T;
}

const json = (method: string, body?: unknown): RequestInit => ({
  method,
  headers: { 'Content-Type': 'application/json' },
  body: body === undefined ? undefined : JSON.stringify(body),
});

export const api = {
  stats: () => request<Stats>('/v1/stats'),
  activities: () => request<{ items: string[] }>('/v1/activities'),
  workers: () => request<{ items: WorkerInfo[] }>('/v1/workers'),
  workflows: () => request<{ items: Workflow[] }>('/v1/workflows'),
  publishWorkflow: (payload: { name: string; status: string; spec: unknown }) =>
    request<Workflow>('/v1/workflows', json('POST', payload)),
  runs: (filters: { status?: string; workflow?: string; limit?: number } = {}) => {
    const query = new URLSearchParams();
    if (filters.status && filters.status !== 'all') query.set('status', filters.status);
    if (filters.workflow && filters.workflow !== 'all') query.set('workflow', filters.workflow);
    query.set('limit', String(filters.limit ?? 60));
    return request<{ items: Run[] }>(`/v1/runs?${query}`);
  },
  run: (id: string) => request<RunDetail>(`/v1/runs/${id}`),
  logs: (id: string) => request<{ items: LogLine[] }>(`/v1/runs/${id}/logs`),
  trace: (id: string) => request<RunTrace>(`/v1/runs/${id}/trace`),
  submitRun: (workflow: string, input: unknown, idempotencyKey?: string, runAt?: string) =>
    request<{ run: Run; idempotentReplay: boolean }>(`/v1/workflows/${workflow}/runs`, {
      ...json('POST', { input, ...(runAt ? { runAt } : {}) }),
      headers: { 'Content-Type': 'application/json', ...(idempotencyKey ? { 'Idempotency-Key': idempotencyKey } : {}) },
    }),
  cancelRun: (id: string) => request<never>(`/v1/runs/${id}/cancel`, json('POST')),
  retryRun: (id: string) => request<{ retriedSteps: number }>(`/v1/runs/${id}/retry`, json('POST')),
  retryStep: (id: string) => request<never>(`/v1/steps/${id}/retry`, json('POST')),
  deadLetters: () => request<{ items: DeadLetter[] }>('/v1/dead-letters?limit=60'),
  resolveDeadLetter: (id: string) => request<never>(`/v1/dead-letters/${id}/resolve`, json('POST')),
  schedules: () => request<{ items: Schedule[] }>('/v1/schedules'),
  createSchedule: (workflow: string, cron: string, input: unknown) =>
    request<Schedule>(`/v1/workflows/${workflow}/schedules`, json('POST', { cron, input })),
  deleteSchedule: (id: string) => request<never>(`/v1/schedules/${id}`, { method: 'DELETE' }),
  artifacts: () => request<{ items: Artifact[] }>('/v1/artifacts?limit=20'),
  upload: (file: File) => {
    const body = new FormData();
    body.append('file', file);
    return request<{ artifact: Artifact; path: string }>('/v1/artifacts', { method: 'POST', body });
  },
  artifactContentUrl: (id: string) => `${API}/v1/artifacts/${id}/content`,
};

export function formatDuration(ms: number): string {
  if (!Number.isFinite(ms) || ms <= 0) return '—';
  if (ms < 1000) return `${Math.round(ms)} ms`;
  if (ms < 60_000) return `${(ms / 1000).toFixed(1)} s`;
  const minutes = Math.floor(ms / 60_000);
  const seconds = Math.round((ms % 60_000) / 1000);
  return minutes > 59 ? `${Math.floor(minutes / 60)}h${minutes % 60}m` : `${minutes}m${String(seconds).padStart(2, '0')}s`;
}

export function runDuration(run: Run): number | null {
  if (!run.startedAt) return null;
  const end = run.finishedAt ? new Date(run.finishedAt).getTime() : Date.now();
  return end - new Date(run.startedAt).getTime();
}

export function shortId(value: string, keep = 8): string {
  return value.length > keep * 2 ? `${value.slice(0, keep)}…${value.slice(-4)}` : value;
}
