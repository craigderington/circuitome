// Canonical wire-format types mirroring pkg/graph/schema.go.
// Any change here MUST be kept in lockstep with pkg/graph/schema.go.

export const SCHEMA_VERSION = '1.0.0' as const;

export type SymbolKind = 'func' | 'method' | 'struct' | 'interface' | 'file';

export type EdgeKind = 'call' | 'import' | 'implements';

export type PulseKind = 'normal' | 'alloc' | 'error';

export type ControlType =
  | 'focus_node'
  | 'jump_editor'
  | 'scrub_time'
  | 'set_paused'
  | 'filter_query';

export type WSMessageType = 'topology' | 'pulse' | 'control' | 'status';

export interface Rect2D {
  x: number;
  z: number;
  w: number;
  d: number;
}

export interface Vec3 {
  x: number;
  y: number;
  z: number;
}

export interface Size3 {
  w: number;
  h: number;
  d: number;
}

export interface District {
  id: string;
  name: string;
  path: string;
  bounds: Rect2D;
}

export interface SymbolMetrics {
  loc: number;
  complexity: number;
  fanIn: number;
  fanOut: number;
}

export interface SymbolNode {
  id: string;
  name: string;
  signature?: string;
  kind: SymbolKind;
  lang: string;
  file: string;
  startLine: number;
  endLine: number;
  districtId: string;
  metrics: SymbolMetrics;
  pos: Vec3;
  size: Size3;
}

export interface CallEdge {
  id: string;
  sourceId: string;
  targetId: string;
  kind: EdgeKind;
  weight: number;
}

export interface TopologySnapshot {
  schemaVersion: string;
  repoRoot: string;
  generatedAt: string;
  revision: number;
  districts: District[];
  nodes: SymbolNode[];
  edges: CallEdge[];
}

export interface NodeTelemetry {
  callsPerSec: number;
  cpuHeat: number;
  allocBytes: number;
  errorCount: number;
}

export interface EdgePulse {
  edgeId: string;
  intensity: number;
  kind: PulseKind;
}

export interface RuntimePulseBatch {
  timestampMs: number;
  nodeHeat: Record<string, NodeTelemetry>;
  edgePulses: EdgePulse[];
}

export interface ControlMessage {
  type: ControlType;
  nodeId?: string;
  file?: string;
  line?: number;
  timestampMs?: number;
  paused?: boolean;
  query?: string;
}

export interface ServerStatus {
  collectorMode: string;
  paused: boolean;
  viewportCount: number;
  historyFromMs: number;
  historyToMs: number;
}

export interface WSEnvelope {
  type: WSMessageType;
  topology?: TopologySnapshot;
  pulse?: RuntimePulseBatch;
  control?: ControlMessage;
  status?: ServerStatus;
}
