import type {
  ControlMessage,
  RuntimePulseBatch,
  ServerStatus,
  TopologySnapshot,
  WSEnvelope,
} from '../types/graph';

export interface WsClientHandlers {
  onTopology?: (snapshot: TopologySnapshot) => void;
  onPulse?: (batch: RuntimePulseBatch) => void;
  onControl?: (msg: ControlMessage) => void;
  onStatus?: (status: ServerStatus) => void;
  onConnectionChange?: (connected: boolean) => void;
}

export interface JumpPayload {
  nodeId?: string;
  file?: string;
  line?: number;
}

export interface JumpResult {
  ok: boolean;
  status: number;
  message?: string;
}

function normalizeTopology(raw: TopologySnapshot): TopologySnapshot {
  return {
    schemaVersion: raw.schemaVersion ?? '1.0.0',
    repoRoot: raw.repoRoot ?? '',
    generatedAt: raw.generatedAt ?? '',
    revision: typeof raw.revision === 'number' ? raw.revision : 0,
    districts: Array.isArray(raw.districts) ? raw.districts : [],
    nodes: Array.isArray(raw.nodes) ? raw.nodes : [],
    edges: Array.isArray(raw.edges) ? raw.edges : [],
  };
}

function normalizePulseBatch(raw: RuntimePulseBatch): RuntimePulseBatch {
  return {
    timestampMs: typeof raw.timestampMs === 'number' ? raw.timestampMs : Date.now(),
    nodeHeat: raw.nodeHeat && typeof raw.nodeHeat === 'object' ? raw.nodeHeat : {},
    edgePulses: Array.isArray(raw.edgePulses) ? raw.edgePulses : [],
  };
}

export class WsClient {
  private readonly handlers: WsClientHandlers;
  private socket: WebSocket | null = null;
  private reconnectTimer: number | null = null;
  private reconnectAttempt = 0;
  private closedByUser = false;
  private connected = false;
  private lastRevision = -1;

  constructor(handlers: WsClientHandlers) {
    this.handlers = handlers;
  }

  public start(): void {
    this.closedByUser = false;
    void this.hydrateTopology();
    this.connect();
  }

  public stop(): void {
    this.closedByUser = true;
    if (this.reconnectTimer !== null) {
      window.clearTimeout(this.reconnectTimer);
      this.reconnectTimer = null;
    }
    if (this.socket) {
      this.socket.onopen = null;
      this.socket.onmessage = null;
      this.socket.onclose = null;
      this.socket.onerror = null;
      this.socket.close();
      this.socket = null;
    }
    this.setConnected(false);
  }

  public isConnected(): boolean {
    return this.connected;
  }

  public async hydrateTopology(): Promise<TopologySnapshot | null> {
    try {
      const resp = await fetch('/api/topology', {
        headers: { Accept: 'application/json' },
      });
      if (!resp.ok) {
        return null;
      }
      const data = (await resp.json()) as TopologySnapshot;
      const snapshot = normalizeTopology(data);
      if (snapshot.revision !== this.lastRevision || this.lastRevision === -1) {
        this.lastRevision = snapshot.revision;
        this.handlers.onTopology?.(snapshot);
      }
      return snapshot;
    } catch {
      return null;
    }
  }

  public sendControl(msg: ControlMessage): void {
    if (!this.socket || this.socket.readyState !== WebSocket.OPEN) {
      return;
    }
    const envelope: WSEnvelope = {
      type: 'control',
      control: msg,
    };
    try {
      this.socket.send(JSON.stringify(envelope));
    } catch {
      // Ignore send failure during socket teardown.
    }
  }

  public async postJump(payload: JumpPayload): Promise<JumpResult> {
    try {
      const resp = await fetch('/api/jump', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(payload),
      });
      let message: string | undefined;
      try {
        const text = await resp.text();
        if (text) {
          try {
            const parsed = JSON.parse(text) as { message?: string; error?: string; status?: string };
            message = parsed.message ?? parsed.error ?? parsed.status ?? text;
          } catch {
            message = text;
          }
        }
      } catch {
        // Ignore body parse error.
      }
      return {
        ok: resp.ok,
        status: resp.status,
        message,
      };
    } catch (err) {
      return {
        ok: false,
        status: 0,
        message: err instanceof Error ? err.message : 'Network error',
      };
    }
  }

  public async fetchHistory(fromMs: number, toMs: number): Promise<RuntimePulseBatch[]> {
    const from = Math.max(0, Math.floor(fromMs));
    const to = Math.max(from, Math.floor(toMs));
    try {
      const resp = await fetch(`/api/history?from=${from}&to=${to}`, {
        headers: { Accept: 'application/json' },
      });
      if (!resp.ok) {
        return [];
      }
      const raw: unknown = await resp.json();
      if (Array.isArray(raw)) {
        return (raw as RuntimePulseBatch[]).map(normalizePulseBatch);
      }
      if (raw && typeof raw === 'object') {
        const obj = raw as { frames?: unknown; batches?: unknown; history?: unknown };
        const list = obj.frames ?? obj.batches ?? obj.history;
        if (Array.isArray(list)) {
          return (list as RuntimePulseBatch[]).map(normalizePulseBatch);
        }
      }
      return [];
    } catch {
      return [];
    }
  }

  private buildWsUrl(): string {
    const protocol = window.location.protocol === 'https:' ? 'wss:' : 'ws:';
    return `${protocol}//${window.location.host}/ws`;
  }

  private connect(): void {
    if (this.closedByUser) {
      return;
    }
    if (this.socket && (this.socket.readyState === WebSocket.OPEN || this.socket.readyState === WebSocket.CONNECTING)) {
      return;
    }

    let ws: WebSocket;
    try {
      ws = new WebSocket(this.buildWsUrl());
    } catch {
      this.scheduleReconnect();
      return;
    }

    this.socket = ws;

    ws.onopen = () => {
      this.reconnectAttempt = 0;
      this.setConnected(true);
    };

    ws.onmessage = (event: MessageEvent) => {
      if (typeof event.data !== 'string') {
        return;
      }
      let env: WSEnvelope;
      try {
        env = JSON.parse(event.data) as WSEnvelope;
      } catch {
        return;
      }
      this.dispatchEnvelope(env);
    };

    ws.onerror = () => {
      // onclose handles reconnect cleanly.
    };

    ws.onclose = () => {
      if (this.socket === ws) {
        this.socket = null;
      }
      this.setConnected(false);
      if (!this.closedByUser) {
        this.scheduleReconnect();
      }
    };
  }

  private dispatchEnvelope(env: WSEnvelope): void {
    switch (env.type) {
      case 'topology':
        if (env.topology) {
          const snapshot = normalizeTopology(env.topology);
          this.lastRevision = snapshot.revision;
          this.handlers.onTopology?.(snapshot);
        }
        break;
      case 'pulse':
        if (env.pulse) {
          this.handlers.onPulse?.(normalizePulseBatch(env.pulse));
        }
        break;
      case 'control':
        if (env.control) {
          this.handlers.onControl?.(env.control);
        }
        break;
      case 'status':
        if (env.status) {
          this.handlers.onStatus?.(env.status);
        }
        break;
      default:
        break;
    }
  }

  private scheduleReconnect(): void {
    if (this.reconnectTimer !== null || this.closedByUser) {
      return;
    }
    const delayMs = Math.min(500 * Math.pow(1.8, this.reconnectAttempt), 5000);
    this.reconnectAttempt += 1;
    this.reconnectTimer = window.setTimeout(() => {
      this.reconnectTimer = null;
      this.connect();
    }, delayMs);
  }

  private setConnected(next: boolean): void {
    if (this.connected !== next) {
      this.connected = next;
      this.handlers.onConnectionChange?.(next);
    }
  }
}
