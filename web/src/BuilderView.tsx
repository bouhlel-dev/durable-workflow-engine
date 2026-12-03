import { useCallback, useEffect, useMemo, useState } from 'react';
import {
  addEdge,
  Background,
  Controls,
  Handle,
  Position,
  ReactFlow,
  useEdgesState,
  useNodesState,
  type Connection,
  type Edge,
  type Node,
  type ReactFlowInstance,
} from '@xyflow/react';
import '@xyflow/react/dist/style.css';
import { api, type Workflow } from './api';
import { Banner, Empty, Panel, useLocale } from './ui';

type BuilderNode = Node<{ kind: string }, 'step'>;

export function BuilderView({ revision, onPublished }: { revision: number; onPublished: () => void }) {
  const { t } = useLocale();
  const [activities, setActivities] = useState<string[]>([]);
  const [workflows, setWorkflows] = useState<Workflow[]>([]);
  const [nodes, setNodes, onNodesChange] = useNodesState<BuilderNode>(seed());
  const [edges, setEdges, onEdgesChange] = useEdgesState<Edge>(defaultEdges(seed()));
  const [name, setName] = useState('document-pipeline');
  const [description, setDescription] = useState('');
  const [concurrency, setConcurrency] = useState(5);
  const [flow, setFlow] = useState<ReactFlowInstance<BuilderNode, Edge> | null>(null);
  const [message, setMessage] = useState<{ tone?: 'error'; text: string } | null>(null);

  useEffect(() => {
    void Promise.all([api.activities(), api.workflows()])
      .then(([a, w]) => {
        setActivities(a.items);
        setWorkflows(w.items);
      })
      .catch((e: Error) => setMessage({ tone: 'error', text: e.message }));
  }, [revision]);

  const onConnect = useCallback((connection: Connection) => setEdges((eds) => addEdge({ ...connection, animated: false, type: 'smoothstep' }, eds)), [setEdges]);

  const onDrop = useCallback(
    (event: React.DragEvent) => {
      event.preventDefault();
      const kind = event.dataTransfer.getData('application/workflow-kind');
      if (!kind || !flow) return;
      const id = uniqueId(kind, nodes.map((n) => n.id));
      setNodes((items) =>
        items.concat({
          id,
          type: 'step',
          position: flow.screenToFlowPosition({ x: event.clientX, y: event.clientY }),
          data: { kind },
        }),
      );
    },
    [flow, nodes, setNodes],
  );

  const errors = useMemo(() => validate(nodes, name), [nodes, name]);

  const publish = async () => {
    setMessage(null);
    const spec = {
      description,
      concurrencyLimit: concurrency,
      steps: nodes.map((node) => ({
        id: node.id,
        kind: node.data.kind,
        dependsOn: edges.filter((e) => e.target === node.id).map((e) => e.source as string),
        retry: { maxAttempts: 3, initialBackoff: '2s' },
        timeout: '5m',
      })),
    };
    try {
      const published = await api.publishWorkflow({ name, status: 'published', spec });
      setMessage({ text: `${t.builder.published} ${published.name} v${published.version}` });
      onPublished();
    } catch (e) {
      setMessage({ tone: 'error', text: e instanceof Error ? e.message : t.requestFailed });
    }
  };

  const loadTemplate = (workflow: Workflow) => {
    const laid = layout(workflow);
    setNodes(laid.nodes);
    setEdges(laid.edges);
    setName(workflow.name);
    setDescription(workflow.spec.description ?? '');
    setConcurrency(workflow.spec.concurrencyLimit ?? 0);
    setTimeout(() => flow?.fitView({ duration: 300 }), 60);
  };

  return (
    <div className="grid-2">
      <Panel title={t.builder.heading}>
        <div className="stack">
          {message && (
            <Banner kind={message.tone} onClose={() => setMessage(null)}>
              {message.text}
            </Banner>
          )}
          <div className="toolbar-form">
            <div className="field">
              <label>{t.builder.name}</label>
              <input value={name} onChange={(e) => setName(e.target.value)} style={{ width: 190 }} />
            </div>
            <div className="field">
              <label>{t.builder.concurrency}</label>
              <input type="number" min={0} value={concurrency} onChange={(e) => setConcurrency(Number(e.target.value))} style={{ width: 90 }} />
            </div>
            <div className="field" style={{ flex: 1, minWidth: 160 }}>
              <label>{t.builder.description}</label>
              <input value={description} onChange={(e) => setDescription(e.target.value)} />
            </div>
          </div>
          <div className="builder-grid">
            <aside>
              <div className="hint" style={{ marginBottom: 8 }}>
                {t.builder.palette}
              </div>
              {activities.map((kind) => (
                <div
                  key={kind}
                  className="palette-item"
                  draggable
                  onDragStart={(e) => e.dataTransfer.setData('application/workflow-kind', kind)}
                >
                  {kind}
                </div>
              ))}
            </aside>
            <div className="flow-holder" onDrop={onDrop} onDragOver={(e) => e.preventDefault()}>
              <ReactFlow
                nodes={nodes}
                edges={edges}
                onNodesChange={onNodesChange}
                onEdgesChange={onEdgesChange}
                onConnect={onConnect}
                onInit={(instance) => setFlow(instance as ReactFlowInstance<BuilderNode, Edge>)}
                nodeTypes={nodeTypes}
                fitView
                deleteKeyCode={['Backspace', 'Delete']}
              >
                <Background gap={16} size={1} color="#e3e7ec" />
                <Controls />
              </ReactFlow>
            </div>
          </div>
          <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: 12 }}>
            <span className="hint">
              {nodes.length} {t.builder.steps} · {edges.length} edges
            </span>
            <button className="btn btn-primary" onClick={() => void publish()} disabled={errors.length > 0}>
              {t.builder.publish}
            </button>
          </div>
          {errors.length > 0 && (
            <Banner kind="error">
              {t.builder.validation}: {errors.join(' · ')}
            </Banner>
          )}
        </div>
      </Panel>

      <Panel title={t.builder.publishedList} bodyClass="tight">
        <table>
          <thead>
            <tr>
              <th>{t.runs.workflow}</th>
              <th className="num">{t.runs.version}</th>
              <th className="num">{t.runs.progress}</th>
              <th></th>
            </tr>
          </thead>
          <tbody>
            {workflows.slice(0, 12).map((workflow) => (
              <tr key={workflow.id} onClick={() => loadTemplate(workflow)}>
                <td>
                  <span className="row-title">{workflow.name}</span>
                  <div className="row-sub">{workflow.status}</div>
                </td>
                <td className="num">v{workflow.version}</td>
                <td className="num">{workflow.spec.steps.length}</td>
                <td style={{ textAlign: 'right' }}>
                  <button className="btn btn-sm">{t.builder.heading}</button>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
        {!workflows.length && <Empty>{t.empty}</Empty>}
      </Panel>
    </div>
  );
}

const nodeTypes = { step: StepCard };

function StepCard({ data, selected }: { data: { kind: string }; selected?: boolean }) {
  return (
    <div className={`flow-node ${selected ? 'selected' : ''}`}>
      <Handle type="target" position={Position.Top} />
      <div className="flow-node-kind">{data.kind}</div>
      <Handle type="source" position={Position.Bottom} />
    </div>
  );
}

function seed(): BuilderNode[] {
  return [
    { id: 'extract', type: 'step', position: { x: 0, y: 0 }, data: { kind: 'document.extract' } },
    { id: 'translate-fr', type: 'step', position: { x: -110, y: 150 }, data: { kind: 'document.translate' } },
    { id: 'translate-ja', type: 'step', position: { x: 110, y: 150 }, data: { kind: 'document.translate' } },
  ];
}

function defaultEdges(items: BuilderNode[]): Edge[] {
  return items
    .filter((n) => n.id !== 'extract')
    .map((n) => ({ id: `extract->${n.id}`, source: 'extract', target: n.id, type: 'smoothstep' }));
}

function uniqueId(kind: string, taken: string[]) {
  const base = kind.split('.').pop() ?? 'step';
  let index = 1;
  while (taken.includes(`${base}-${index}`)) index += 1;
  return `${base}-${index}`;
}

function validate(nodes: BuilderNode[], name: string): string[] {
  const out: string[] = [];
  if (name.trim().length < 2) out.push('builder.needName');
  if (!nodes.length) out.push('builder.needSteps');
  if (new Set(nodes.map((n) => n.id)).size !== nodes.length) out.push('builder.duplicateName');
  return out;
}

function layout(workflow: Workflow): { nodes: BuilderNode[]; edges: Edge[] } {
  const steps = workflow.spec.steps;
  const depth = new Map<string, number>();
  const rank = (id: string, trail: Set<string>): number => {
    if (depth.has(id)) return depth.get(id) as number;
    if (trail.has(id)) return 0;
    trail.add(id);
    const step = steps.find((s) => s.id === id);
    const value = step && step.dependsOn?.length ? Math.max(...step.dependsOn.map((d) => rank(d, trail))) + 1 : 0;
    depth.set(id, value);
    return value;
  };
  steps.forEach((s) => rank(s.id, new Set()));
  const perColumn = new Map<number, number>();
  const nodes = steps.map((step) => {
    const level = depth.get(step.id) ?? 0;
    const index = perColumn.get(level) ?? 0;
    perColumn.set(level, index + 1);
    return {
      id: step.id,
      type: 'step' as const,
      position: { x: 60 + index * 230, y: 40 + level * 150 },
      data: { kind: step.kind },
    } as BuilderNode;
  });
  const edges = steps.flatMap((step) =>
    (step.dependsOn ?? []).map((dep) => ({ id: `${dep}->${step.id}`, source: dep, target: step.id, type: 'smoothstep' as const })),
  );
  return { nodes, edges };
}
