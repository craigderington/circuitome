import './styles.css';
import { WsClient } from './net/WsClient';
import { SceneManager } from './scene/SceneManager';
import { HudOverlay } from './ui/HudOverlay';
import type { ControlMessage, RuntimePulseBatch, SymbolNode } from './types/graph';

const MAX_LOCAL_HISTORY = 1200;

function findNearestBatch(batches: RuntimePulseBatch[], targetMs: number): RuntimePulseBatch | null {
  if (batches.length === 0) {
    return null;
  }
  let lo = 0;
  let hi = batches.length - 1;
  while (lo < hi) {
    const mid = (lo + hi) >>> 1;
    if (batches[mid].timestampMs < targetMs) {
      lo = mid + 1;
    } else {
      hi = mid;
    }
  }
  const cand = batches[lo];
  if (lo > 0) {
    const prev = batches[lo - 1];
    if (Math.abs(prev.timestampMs - targetMs) < Math.abs(cand.timestampMs - targetMs)) {
      return prev;
    }
  }
  return cand;
}

function bootstrap(): void {
  const appRoot = document.getElementById('app');
  const viewport = document.getElementById('viewport');
  if (!appRoot || !viewport) {
    return;
  }

  let paused = false;
  let initialRevision: number | null = null;
  let historyFromMs = 0;
  let historyToMs = 0;
  let scrubFetchTimer: number | null = null;
  let lastHistoryFetchMs = 0;
  let historyCache: RuntimePulseBatch[] = [];

  let sceneManager: SceneManager;
  let hud: HudOverlay;
  let wsClient: WsClient;

  const setPausedState = (nextPaused: boolean, notifyServer: boolean): void => {
    paused = nextPaused;
    sceneManager.setPaused(paused);
    hud.setPausedState(paused);
    if (notifyServer) {
      wsClient.sendControl({ type: 'set_paused', paused });
    }
  };

  const previewHistoricalTimestamp = (targetMs: number, notifyServer: boolean): void => {
    if (!paused) {
      setPausedState(true, notifyServer);
    }
    hud.setScrubPosition(targetMs);

    // Immediate instant preview from local ring cache if available
    const localHit = findNearestBatch(historyCache, targetMs);
    if (localHit && Math.abs(localHit.timestampMs - targetMs) <= 2000) {
      sceneManager.applyHistoricalBatch(localHit);
    }

    if (notifyServer) {
      wsClient.sendControl({ type: 'scrub_time', timestampMs: Math.round(targetMs) });
    }

    // Throttled fetch from server ring buffer for authoritative historical frames
    const now = performance.now();
    const runFetch = () => {
      scrubFetchTimer = null;
      lastHistoryFetchMs = performance.now();
      const winFrom = Math.max(0, targetMs - 1500);
      const winTo = targetMs + 1500;
      void wsClient.fetchHistory(winFrom, winTo).then((frames) => {
        if (!paused || frames.length === 0) {
          return;
        }
        const nearest = findNearestBatch(frames, targetMs);
        if (nearest) {
          sceneManager.applyHistoricalBatch(nearest);
        }
      });
    };

    if (now - lastHistoryFetchMs > 90) {
      if (scrubFetchTimer !== null) {
        window.clearTimeout(scrubFetchTimer);
      }
      runFetch();
    } else if (scrubFetchTimer === null) {
      scrubFetchTimer = window.setTimeout(runFetch, 90);
    }
  };

  const triggerOpenInNvim = (node: SymbolNode): void => {
    wsClient.sendControl({
      type: 'jump_editor',
      nodeId: node.id,
      file: node.file,
      line: node.startLine,
    });
    void wsClient
      .postJump({
        nodeId: node.id,
        file: node.file,
        line: node.startLine,
      })
      .then((res) => {
        if (res.ok) {
          hud.showToast(`JUMP → ${node.file}:${node.startLine}`);
        } else {
          hud.showToast(res.message ? `NVIM: ${res.message}` : `JUMP FAILED (${res.status})`);
        }
      });
  };

  sceneManager = new SceneManager(viewport, {
    onHover: (hit) => hud.updateHover(hit),
    onSelect: (node, callers, callees) => {
      hud.setSelectedSymbol(node, callers, callees);
    },
    onLabelsUpdate: (labels, visible) => hud.updateDistrictLabels(labels, visible),
    onMetrics: (metrics) => hud.updateMetrics(metrics),
    onNotice: (msg) => hud.showToast(msg),
  });

  hud = new HudOverlay(appRoot, {
    onToggleCalls: (enabled) => sceneManager.setCallsVisible(enabled),
    onToggleImports: (enabled) => sceneManager.setImportsVisible(enabled),
    onToggleLabels: (enabled) => sceneManager.setLabelsVisible(enabled),
    onToggleBloom: (enabled) => sceneManager.setBloomEnabled(enabled),
    onToggleHotPath: (enabled) => sceneManager.setHotPathOnly(enabled),
    onSelectSymbol: (node, flyTo) => {
      sceneManager.selectNode(node.id, flyTo);
    },
    onClearSelection: () => sceneManager.selectNode(null, false),
    onOpenInNvim: (node) => triggerOpenInNvim(node),
    onFocusNode: (node) => sceneManager.focusNodeById(node.id),
    onTogglePaused: (nextPaused) => {
      setPausedState(nextPaused, true);
      if (nextPaused && historyToMs > 0) {
        const latest = historyCache[historyCache.length - 1] ?? null;
        if (latest) {
          hud.setScrubPosition(latest.timestampMs);
        }
      }
    },
    onScrubTimestamp: (ts) => previewHistoricalTimestamp(ts, true),
    onSnapLive: () => {
      setPausedState(false, true);
      hud.showToast('STREAM LIVE');
    },
    onExportScreenshot: () => sceneManager.exportScreenshot(),
    getTelemetry: (nodeId) => sceneManager.getNodeTelemetry(nodeId),
  });

  const handleControlMessage = (msg: ControlMessage): void => {
    switch (msg.type) {
      case 'focus_node':
        if (msg.nodeId) {
          sceneManager.focusNodeById(msg.nodeId);
        }
        break;
      case 'set_paused':
        if (typeof msg.paused === 'boolean') {
          setPausedState(msg.paused, false);
        }
        break;
      case 'scrub_time':
        if (typeof msg.timestampMs === 'number' && msg.timestampMs > 0) {
          previewHistoricalTimestamp(msg.timestampMs, false);
        }
        break;
      case 'filter_query':
        sceneManager.setFilterQuery(msg.query ?? '');
        break;
      case 'jump_editor':
        if (msg.file) {
          hud.showToast(`EDITOR JUMP → ${msg.file}:${msg.line ?? 1}`);
        }
        break;
      default:
        break;
    }
  };

  wsClient = new WsClient({
    onTopology: (snapshot) => {
      sceneManager.loadTopology(snapshot);
      hud.setTopology(snapshot);
      if (initialRevision === null) {
        initialRevision = snapshot.revision;
      } else if (snapshot.revision !== initialRevision) {
        initialRevision = snapshot.revision;
        hud.showToast(`TOPOLOGY RELOADED (REV ${snapshot.revision})`);
      }
    },
    onPulse: (batch) => {
      // Always track local 60s rolling window so scrubber stays responsive
      historyCache.push(batch);
      if (historyCache.length > MAX_LOCAL_HISTORY) {
        historyCache.shift();
      }
      if (batch.timestampMs > historyToMs) {
        historyToMs = batch.timestampMs;
        const localFrom = historyCache[0]?.timestampMs ?? Math.max(0, historyToMs - 60_000);
        if (historyFromMs === 0 || historyFromMs < historyToMs - 60_000) {
          historyFromMs = Math.max(localFrom, historyToMs - 60_000);
        }
        hud.updateHistoryBounds(historyFromMs, historyToMs);
      }

      if (!paused) {
        sceneManager.ingestPulse(batch);
      }
    },
    onControl: (msg) => handleControlMessage(msg),
    onStatus: (status) => {
      if (status.historyFromMs > 0) historyFromMs = status.historyFromMs;
      if (status.historyToMs > 0) historyToMs = status.historyToMs;
      paused = status.paused;
      sceneManager.setPaused(paused);
      hud.setServerStatus(status);
    },
    onConnectionChange: (connected) => {
      sceneManager.setWsConnected(connected);
      hud.setConnectionState(connected);
    },
  });

  sceneManager.start();
  wsClient.start();

  window.addEventListener('beforeunload', () => {
    wsClient.stop();
    hud.dispose();
    sceneManager.dispose();
  });
}

bootstrap();
