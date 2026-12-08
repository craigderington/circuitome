import type { NodeTelemetry, ServerStatus, SymbolNode, TopologySnapshot } from '../types/graph';
import type { HoverHit } from '../scene/RaycastPicker';
import type { ProjectedLabel, SceneMetrics } from '../scene/SceneManager';

export interface HudCallbacks {
  onToggleCalls: (enabled: boolean) => void;
  onToggleImports: (enabled: boolean) => void;
  onToggleLabels: (enabled: boolean) => void;
  onToggleBloom: (enabled: boolean) => void;
  onToggleHotPath: (enabled: boolean) => void;
  onSelectSymbol: (node: SymbolNode, flyTo: boolean) => void;
  onClearSelection: () => void;
  onOpenInNvim: (node: SymbolNode) => void;
  onFocusNode: (node: SymbolNode) => void;
  onTogglePaused: (paused: boolean) => void;
  onScrubTimestamp: (timestampMs: number) => void;
  onSnapLive: () => void;
  onExportScreenshot: () => void;
  getTelemetry: (nodeId: string) => NodeTelemetry | undefined;
}

function repoDisplayName(repoRoot: string): string {
  if (!repoRoot) {
    return 'AWAITING TOPOLOGY';
  }
  const normalized = repoRoot.replace(/\/+$/, '');
  const parts = normalized.split(/[\\/]/);
  return parts[parts.length - 1] || normalized;
}

function formatBytes(bytes: number): string {
  if (bytes <= 0) return '0 B';
  if (bytes < 1024) return `${bytes} B`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`;
  return `${(bytes / (1024 * 1024)).toFixed(1)} MB`;
}

function fuzzyScore(query: string, target: string): number {
  if (!query) return 1;
  const q = query.toLowerCase();
  const t = target.toLowerCase();

  const exactIdx = t.indexOf(q);
  if (exactIdx === 0) return 1000 - t.length * 0.1;
  if (exactIdx > 0) return 600 - exactIdx * 2 - t.length * 0.1;

  let qi = 0;
  let score = 0;
  let streak = 0;
  for (let ti = 0; ti < t.length && qi < q.length; ti++) {
    if (t.charCodeAt(ti) === q.charCodeAt(qi)) {
      qi++;
      streak++;
      score += 10 + streak * 6;
    } else {
      streak = 0;
    }
  }
  return qi === q.length ? score - t.length * 0.15 : -1;
}

function isEditableElement(el: EventTarget | null): boolean {
  if (!(el instanceof HTMLElement)) {
    return false;
  }
  const tag = el.tagName;
  return tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT' || el.isContentEditable;
}

export class HudOverlay {
  private readonly callbacks: HudCallbacks;

  private readonly labelsLayer: HTMLDivElement;
  private readonly hudRoot: HTMLDivElement;
  private readonly labelPool: HTMLDivElement[] = [];

  // Status bar elements
  private readonly wsDot: HTMLSpanElement;
  private readonly repoEl: HTMLSpanElement;
  private readonly wsBadge: HTMLSpanElement;
  private readonly collectorBadge: HTMLSpanElement;
  private readonly nodesCountEl: HTMLElement;
  private readonly edgesCountEl: HTMLElement;
  private readonly fpsEl: HTMLElement;

  // Toggle buttons
  private readonly btnCalls: HTMLButtonElement;
  private readonly btnImports: HTMLButtonElement;
  private readonly btnLabels: HTMLButtonElement;
  private readonly btnBloom: HTMLButtonElement;
  private readonly btnHotPath: HTMLButtonElement;

  // Hover tooltip
  private readonly tooltipEl: HTMLDivElement;
  private readonly tooltipNameEl: HTMLSpanElement;
  private readonly tooltipKindEl: HTMLSpanElement;
  private readonly tooltipLocEl: HTMLDivElement;
  private readonly tooltipMetricsEl: HTMLDivElement;
  private currentHover: HoverHit | null = null;

  // Selected symbol drawer
  private readonly drawerEl: HTMLElement;
  private readonly drawerTitleEl: HTMLDivElement;
  private readonly drawerSubEl: HTMLDivElement;
  private readonly drawerKindEl: HTMLSpanElement;
  private readonly drawerSigEl: HTMLPreElement;
  private readonly drawerMetricsEl: HTMLDivElement;
  private readonly drawerTelemetryEl: HTMLDivElement;
  private readonly drawerCallersEl: HTMLDivElement;
  private readonly drawerCalleesEl: HTMLDivElement;
  private selectedNode: SymbolNode | null = null;

  // Timeline scrubber
  private readonly playBtn: HTMLButtonElement;
  private readonly timeReadoutEl: HTMLDivElement;
  private readonly sliderEl: HTMLInputElement;
  private readonly liveBtn: HTMLButtonElement;
  private paused = false;
  private historyFromMs = 0;
  private historyToMs = 0;
  private currentScrubMs = 0;
  private isDraggingSlider = false;

  // Fuzzy search modal
  private readonly searchBackdrop: HTMLDivElement;
  private readonly searchInput: HTMLInputElement;
  private readonly searchCountEl: HTMLSpanElement;
  private readonly searchResultsEl: HTMLDivElement;
  private searchOpen = false;
  private searchMatches: SymbolNode[] = [];
  private searchSelectedIdx = 0;
  private allNodes: SymbolNode[] = [];

  // Toast
  private readonly toastEl: HTMLDivElement;
  private toastTimer: number | null = null;

  // Toggle states
  private callsOn = true;
  private importsOn = true;
  private labelsOn = true;
  private bloomOn = true;
  private hotPathOn = false;

  private readonly handleKeyDownBound: (e: KeyboardEvent) => void;

  constructor(parent: HTMLElement, callbacks: HudCallbacks) {
    this.callbacks = callbacks;

    this.labelsLayer = document.createElement('div');
    this.labelsLayer.className = 'district-labels-layer';
    parent.appendChild(this.labelsLayer);

    this.hudRoot = document.createElement('div');
    this.hudRoot.className = 'hud-root';
    parent.appendChild(this.hudRoot);

    // 1. Top-Left Status Bar
    const statusBar = document.createElement('div');
    statusBar.className = 'hud-panel hud-status-bar';

    const brand = document.createElement('div');
    brand.className = 'brand-group';
    this.wsDot = document.createElement('span');
    this.wsDot.className = 'status-dot';
    const brandText = document.createElement('span');
    brandText.textContent = 'CARTOGRAPH';
    brand.append(this.wsDot, brandText);

    this.repoEl = document.createElement('span');
    this.repoEl.className = 'status-repo';
    this.repoEl.textContent = 'INITIALIZING...';

    this.wsBadge = document.createElement('span');
    this.wsBadge.className = 'status-badge ws-off';
    this.wsBadge.textContent = 'WS:OFF';

    this.collectorBadge = document.createElement('span');
    this.collectorBadge.className = 'status-badge';
    this.collectorBadge.textContent = 'IDLE';

    const metricsWrap = document.createElement('div');
    metricsWrap.className = 'status-metrics';
    const nSpan = document.createElement('span');
    nSpan.textContent = 'NODES ';
    this.nodesCountEl = document.createElement('b');
    this.nodesCountEl.textContent = '0';
    nSpan.appendChild(this.nodesCountEl);

    const eSpan = document.createElement('span');
    eSpan.textContent = 'EDGES ';
    this.edgesCountEl = document.createElement('b');
    this.edgesCountEl.textContent = '0';
    eSpan.appendChild(this.edgesCountEl);

    const fSpan = document.createElement('span');
    fSpan.textContent = 'FPS ';
    this.fpsEl = document.createElement('b');
    this.fpsEl.className = 'fps-val';
    this.fpsEl.textContent = '60';
    fSpan.appendChild(this.fpsEl);

    metricsWrap.append(nSpan, eSpan, fSpan);

    statusBar.append(
      brand,
      this.makeDivider(),
      this.repoEl,
      this.makeDivider(),
      this.wsBadge,
      this.collectorBadge,
      this.makeDivider(),
      metricsWrap,
    );
    this.hudRoot.appendChild(statusBar);

    // 2. Top-Right Layer Toolbar
    const toolbar = document.createElement('div');
    toolbar.className = 'hud-panel hud-toolbar';

    this.btnCalls = this.makeToggleBtn('CALLS', true, () => {
      this.callsOn = !this.callsOn;
      this.syncToggleButtons();
      this.callbacks.onToggleCalls(this.callsOn);
    });
    this.btnImports = this.makeToggleBtn('IMPORTS', true, () => {
      this.importsOn = !this.importsOn;
      this.syncToggleButtons();
      this.callbacks.onToggleImports(this.importsOn);
    });
    this.btnLabels = this.makeToggleBtn('LABELS', true, () => {
      this.labelsOn = !this.labelsOn;
      this.syncToggleButtons();
      this.callbacks.onToggleLabels(this.labelsOn);
    });
    this.btnBloom = this.makeToggleBtn('BLOOM', true, () => {
      this.bloomOn = !this.bloomOn;
      this.syncToggleButtons();
      this.callbacks.onToggleBloom(this.bloomOn);
    });
    this.btnHotPath = this.makeToggleBtn('HOT PATH', false, () => {
      this.hotPathOn = !this.hotPathOn;
      this.syncToggleButtons();
      this.callbacks.onToggleHotPath(this.hotPathOn);
    });

    const btnSearch = document.createElement('button');
    btnSearch.type = 'button';
    btnSearch.className = 'hud-btn search-btn';
    const searchLabel = document.createElement('span');
    searchLabel.textContent = 'SEARCH';
    const searchKbd = document.createElement('span');
    searchKbd.className = 'kbd';
    searchKbd.textContent = '⌘K';
    btnSearch.append(searchLabel, searchKbd);
    btnSearch.addEventListener('click', () => this.openSearch());

    const btnSnap = document.createElement('button');
    btnSnap.type = 'button';
    btnSnap.className = 'hud-btn';
    btnSnap.title = 'Export PNG screenshot (P)';
    btnSnap.textContent = 'PNG';
    btnSnap.addEventListener('click', () => this.callbacks.onExportScreenshot());

    toolbar.append(
      this.btnCalls,
      this.btnImports,
      this.btnLabels,
      this.btnBloom,
      this.btnHotPath,
      btnSearch,
      btnSnap,
    );
    this.hudRoot.appendChild(toolbar);

    // 3. Hover Tooltip
    this.tooltipEl = document.createElement('div');
    this.tooltipEl.className = 'hud-tooltip';
    const ttHeader = document.createElement('div');
    ttHeader.className = 'tooltip-header';
    this.tooltipNameEl = document.createElement('span');
    this.tooltipNameEl.className = 'tooltip-name';
    this.tooltipKindEl = document.createElement('span');
    this.tooltipKindEl.className = 'kind-tag';
    ttHeader.append(this.tooltipNameEl, this.tooltipKindEl);

    this.tooltipLocEl = document.createElement('div');
    this.tooltipLocEl.className = 'tooltip-loc';
    this.tooltipMetricsEl = document.createElement('div');
    this.tooltipMetricsEl.className = 'tooltip-grid';
    this.tooltipEl.append(ttHeader, this.tooltipLocEl, this.tooltipMetricsEl);
    this.hudRoot.appendChild(this.tooltipEl);

    // 4. Selected Symbol Inspector Drawer
    this.drawerEl = document.createElement('aside');
    this.drawerEl.className = 'hud-panel hud-drawer';

    const drawerHeader = document.createElement('div');
    drawerHeader.className = 'drawer-header';
    const titleWrap = document.createElement('div');
    titleWrap.className = 'drawer-title-wrap';
    this.drawerTitleEl = document.createElement('div');
    this.drawerTitleEl.className = 'drawer-title';
    this.drawerSubEl = document.createElement('div');
    this.drawerSubEl.className = 'drawer-sub';
    titleWrap.append(this.drawerTitleEl, this.drawerSubEl);

    const headerRight = document.createElement('div');
    headerRight.style.display = 'flex';
    headerRight.style.alignItems = 'center';
    headerRight.style.gap = '6px';
    this.drawerKindEl = document.createElement('span');
    this.drawerKindEl.className = 'kind-tag';
    const closeBtn = document.createElement('button');
    closeBtn.type = 'button';
    closeBtn.className = 'drawer-close';
    closeBtn.textContent = '×';
    closeBtn.title = 'Close inspector (Esc)';
    closeBtn.addEventListener('click', () => this.callbacks.onClearSelection());
    headerRight.append(this.drawerKindEl, closeBtn);
    drawerHeader.append(titleWrap, headerRight);

    const drawerBody = document.createElement('div');
    drawerBody.className = 'drawer-body';

    const sigSec = document.createElement('div');
    sigSec.appendChild(this.makeSectionLabel('SIGNATURE'));
    this.drawerSigEl = document.createElement('pre');
    this.drawerSigEl.className = 'drawer-signature';
    sigSec.appendChild(this.drawerSigEl);

    const metSec = document.createElement('div');
    metSec.appendChild(this.makeSectionLabel('STATIC METRICS'));
    this.drawerMetricsEl = document.createElement('div');
    this.drawerMetricsEl.className = 'metrics-grid';
    metSec.appendChild(this.drawerMetricsEl);

    const telSec = document.createElement('div');
    telSec.appendChild(this.makeSectionLabel('LIVE RUNTIME TELEMETRY'));
    this.drawerTelemetryEl = document.createElement('div');
    this.drawerTelemetryEl.className = 'telemetry-box';
    telSec.appendChild(this.drawerTelemetryEl);

    const callersSec = document.createElement('div');
    callersSec.appendChild(this.makeSectionLabel('CALLERS (CYAN)'));
    this.drawerCallersEl = document.createElement('div');
    this.drawerCallersEl.className = 'pill-list';
    callersSec.appendChild(this.drawerCallersEl);

    const calleesSec = document.createElement('div');
    calleesSec.appendChild(this.makeSectionLabel('CALLEES (AMBER)'));
    this.drawerCalleesEl = document.createElement('div');
    this.drawerCalleesEl.className = 'pill-list';
    calleesSec.appendChild(this.drawerCalleesEl);

    drawerBody.append(sigSec, metSec, telSec, callersSec, calleesSec);

    const drawerFooter = document.createElement('div');
    drawerFooter.className = 'drawer-footer';
    const openNvimBtn = document.createElement('button');
    openNvimBtn.type = 'button';
    openNvimBtn.className = 'action-primary';
    openNvimBtn.textContent = 'OPEN IN NVIM';
    openNvimBtn.addEventListener('click', () => {
      if (this.selectedNode) {
        this.callbacks.onOpenInNvim(this.selectedNode);
      }
    });
    const focusBtn = document.createElement('button');
    focusBtn.type = 'button';
    focusBtn.className = 'action-secondary';
    focusBtn.textContent = 'FOCUS';
    focusBtn.addEventListener('click', () => {
      if (this.selectedNode) {
        this.callbacks.onFocusNode(this.selectedNode);
      }
    });
    drawerFooter.append(openNvimBtn, focusBtn);

    this.drawerEl.append(drawerHeader, drawerBody, drawerFooter);
    this.hudRoot.appendChild(this.drawerEl);

    // 5. Bottom 60-second Timeline Scrubber
    const timeline = document.createElement('div');
    timeline.className = 'hud-panel hud-timeline';

    this.playBtn = document.createElement('button');
    this.playBtn.type = 'button';
    this.playBtn.className = 'hud-btn active timeline-play-btn';
    this.playBtn.textContent = 'PAUSE';
    this.playBtn.title = 'Play / Pause stream (Space)';
    this.playBtn.addEventListener('click', () => {
      this.callbacks.onTogglePaused(!this.paused);
    });

    this.timeReadoutEl = document.createElement('div');
    this.timeReadoutEl.className = 'timeline-readout';
    this.timeReadoutEl.textContent = '● LIVE';

    const sliderWrap = document.createElement('div');
    sliderWrap.className = 'timeline-slider-wrap';
    this.sliderEl = document.createElement('input');
    this.sliderEl.type = 'range';
    this.sliderEl.className = 'timeline-slider';
    this.sliderEl.min = '0';
    this.sliderEl.max = '1000';
    this.sliderEl.value = '1000';

    this.sliderEl.addEventListener('pointerdown', () => {
      this.isDraggingSlider = true;
    });
    this.sliderEl.addEventListener('pointerup', () => {
      this.isDraggingSlider = false;
    });
    this.sliderEl.addEventListener('input', () => {
      const targetMs = Number(this.sliderEl.value);
      if (Number.isFinite(targetMs) && targetMs > 0) {
        this.currentScrubMs = targetMs;
        this.updateTimelineReadout();
        this.callbacks.onScrubTimestamp(targetMs);
      }
    });
    sliderWrap.appendChild(this.sliderEl);

    this.liveBtn = document.createElement('button');
    this.liveBtn.type = 'button';
    this.liveBtn.className = 'hud-btn active';
    this.liveBtn.textContent = 'LIVE';
    this.liveBtn.title = 'Snap back to live telemetry stream';
    this.liveBtn.addEventListener('click', () => this.callbacks.onSnapLive());

    const hints = document.createElement('div');
    hints.className = 'timeline-hints';
    hints.textContent = 'WASD/QE FLY · 1-5 CAM · SPACE PAUSE · P PNG';

    timeline.append(this.playBtn, this.timeReadoutEl, sliderWrap, this.liveBtn, hints);
    this.hudRoot.appendChild(timeline);

    // 6. Fuzzy Search Modal (Cmd/Ctrl+K)
    this.searchBackdrop = document.createElement('div');
    this.searchBackdrop.className = 'search-backdrop';
    this.searchBackdrop.addEventListener('click', (e) => {
      if (e.target === this.searchBackdrop) {
        this.closeSearch();
      }
    });

    const modal = document.createElement('div');
    modal.className = 'search-modal';

    const inputRow = document.createElement('div');
    inputRow.className = 'search-input-row';
    const prompt = document.createElement('span');
    prompt.className = 'search-prompt';
    prompt.textContent = '>';
    this.searchInput = document.createElement('input');
    this.searchInput.type = 'text';
    this.searchInput.className = 'search-input';
    this.searchInput.placeholder = 'Fuzzy search symbols, files, packages...';
    this.searchInput.addEventListener('input', () => this.updateSearchResults());
    this.searchInput.addEventListener('keydown', (e) => this.onSearchKeyDown(e));

    this.searchCountEl = document.createElement('span');
    this.searchCountEl.className = 'search-count';
    inputRow.append(prompt, this.searchInput, this.searchCountEl);

    this.searchResultsEl = document.createElement('div');
    this.searchResultsEl.className = 'search-results';

    const searchFooter = document.createElement('div');
    searchFooter.className = 'search-footer';
    const sfLeft = document.createElement('span');
    sfLeft.textContent = '↑↓ NAVIGATE · ↵ FLY TO SYMBOL';
    const sfRight = document.createElement('span');
    sfRight.textContent = 'ESC CLOSE';
    searchFooter.append(sfLeft, sfRight);

    modal.append(inputRow, this.searchResultsEl, searchFooter);
    this.searchBackdrop.appendChild(modal);
    this.hudRoot.appendChild(this.searchBackdrop);

    // 7. Ephemeral Toast
    this.toastEl = document.createElement('div');
    this.toastEl.className = 'hud-toast';
    this.hudRoot.appendChild(this.toastEl);

    // Global Keyboard Shortcuts
    this.handleKeyDownBound = (e: KeyboardEvent) => this.onGlobalKeyDown(e);
    window.addEventListener('keydown', this.handleKeyDownBound);
  }

  public setTopology(snapshot: TopologySnapshot): void {
    this.allNodes = snapshot.nodes ?? [];
    this.repoEl.textContent = repoDisplayName(snapshot.repoRoot);
    this.repoEl.title = snapshot.repoRoot;
    this.nodesCountEl.textContent = String(this.allNodes.length);
    this.edgesCountEl.textContent = String((snapshot.edges ?? []).length);
    if (this.searchOpen) {
      this.updateSearchResults();
    }
  }

  public setConnectionState(connected: boolean): void {
    this.wsDot.classList.toggle('online', connected);
    this.wsBadge.textContent = connected ? 'WS:LIVE' : 'WS:OFF';
    this.wsBadge.classList.toggle('ws-live', connected);
    this.wsBadge.classList.toggle('ws-off', !connected);
  }

  public setServerStatus(status: ServerStatus): void {
    this.collectorBadge.textContent = (status.collectorMode || 'IDLE').toUpperCase();
    this.setPausedState(status.paused);
    this.updateHistoryBounds(status.historyFromMs, status.historyToMs);
  }

  public setPausedState(paused: boolean): void {
    this.paused = paused;
    this.playBtn.textContent = paused ? 'PLAY' : 'PAUSE';
    this.playBtn.classList.toggle('active', !paused);
    this.playBtn.classList.toggle('active-amber', paused);
    this.liveBtn.classList.toggle('active', !paused);
    if (!paused && this.historyToMs > 0) {
      this.currentScrubMs = this.historyToMs;
      if (!this.isDraggingSlider) {
        this.sliderEl.value = String(this.historyToMs);
      }
    }
    this.updateTimelineReadout();
  }

  public updateHistoryBounds(fromMs: number, toMs: number): void {
    if (toMs <= 0) {
      return;
    }
    const safeFrom = fromMs > 0 && fromMs < toMs ? fromMs : Math.max(0, toMs - 60_000);
    this.historyFromMs = safeFrom;
    this.historyToMs = toMs;

    this.sliderEl.min = String(safeFrom);
    this.sliderEl.max = String(toMs);

    if (!this.paused && !this.isDraggingSlider) {
      this.currentScrubMs = toMs;
      this.sliderEl.value = String(toMs);
    } else if (!this.isDraggingSlider && this.currentScrubMs > 0) {
      const clamped = Math.min(Math.max(this.currentScrubMs, safeFrom), toMs);
      this.currentScrubMs = clamped;
      this.sliderEl.value = String(clamped);
    }
    this.updateTimelineReadout();
  }

  public setScrubPosition(timestampMs: number): void {
    this.currentScrubMs = timestampMs;
    if (!this.isDraggingSlider && this.historyToMs > 0) {
      this.sliderEl.value = String(Math.min(Math.max(timestampMs, this.historyFromMs), this.historyToMs));
    }
    this.updateTimelineReadout();
  }

  public updateMetrics(metrics: SceneMetrics): void {
    this.fpsEl.textContent = String(metrics.fps);
    this.nodesCountEl.textContent = String(metrics.nodeCount);
    this.edgesCountEl.textContent = String(metrics.edgeCount);

    // Refresh live telemetry readouts in tooltip & inspector drawer at throttled HUD rate (~8 Hz)
    if (this.currentHover) {
      this.renderTooltipTelemetry(this.currentHover.node);
    }
    if (this.selectedNode) {
      this.renderDrawerTelemetry(this.selectedNode);
    }
  }

  public updateHover(hit: HoverHit | null): void {
    this.currentHover = hit;
    if (!hit) {
      this.tooltipEl.classList.remove('visible');
      return;
    }

    const { node, clientX, clientY } = hit;
    this.tooltipNameEl.textContent = node.name;
    this.tooltipKindEl.textContent = node.kind;
    this.tooltipKindEl.className = `kind-tag ${node.kind}`;
    this.tooltipLocEl.textContent = `${node.file}:${node.startLine}`;
    this.renderTooltipTelemetry(node);

    this.tooltipEl.classList.add('visible');

    // Clamp tooltip cleanly within viewport bounds
    const pad = 14;
    const rect = this.tooltipEl.getBoundingClientRect();
    let x = clientX + 16;
    let y = clientY + 16;
    if (x + rect.width + pad > window.innerWidth) {
      x = Math.max(pad, clientX - rect.width - 14);
    }
    if (y + rect.height + pad > window.innerHeight - 60) {
      y = Math.max(pad, clientY - rect.height - 14);
    }
    this.tooltipEl.style.transform = `translate3d(${Math.round(x)}px, ${Math.round(y)}px, 0)`;
  }

  public setSelectedSymbol(node: SymbolNode | null, callers: SymbolNode[], callees: SymbolNode[]): void {
    this.selectedNode = node;
    if (!node) {
      this.drawerEl.classList.remove('open');
      return;
    }

    this.drawerTitleEl.textContent = node.name;
    this.drawerSubEl.textContent = `${node.file}:${node.startLine}-${node.endLine} · ${node.lang.toUpperCase()}`;
    this.drawerKindEl.textContent = node.kind;
    this.drawerKindEl.className = `kind-tag ${node.kind}`;
    this.drawerSigEl.textContent = node.signature || `${node.kind} ${node.name}`;

    // Static metrics grid
    this.drawerMetricsEl.replaceChildren(
      this.makeMetricCell('LOC', String(node.metrics.loc)),
      this.makeMetricCell('CPLX', String(node.metrics.complexity)),
      this.makeMetricCell('FAN-IN', String(node.metrics.fanIn)),
      this.makeMetricCell('FAN-OUT', String(node.metrics.fanOut)),
    );

    this.renderDrawerTelemetry(node);
    this.renderNodePills(this.drawerCallersEl, callers, 'caller');
    this.renderNodePills(this.drawerCalleesEl, callees, 'callee');

    this.drawerEl.classList.add('open');
  }

  public updateDistrictLabels(labels: ProjectedLabel[], visible: boolean): void {
    this.labelsLayer.style.display = visible ? 'block' : 'none';
    if (!visible) {
      return;
    }

    // Grow pooled DOM nodes only when needed
    while (this.labelPool.length < labels.length) {
      const el = document.createElement('div');
      el.className = 'district-label';
      this.labelsLayer.appendChild(el);
      this.labelPool.push(el);
    }

    for (let i = 0; i < labels.length; i++) {
      const lbl = labels[i];
      const el = this.labelPool[i];
      el.style.display = 'block';
      el.style.opacity = lbl.opacity.toFixed(2);
      el.style.transform = `translate3d(${Math.round(lbl.x)}px, ${Math.round(lbl.y)}px, 0) translate(-50%, -50%)`;
      if (el.textContent !== lbl.name) {
        el.textContent = lbl.name;
      }
    }

    for (let i = labels.length; i < this.labelPool.length; i++) {
      this.labelPool[i].style.display = 'none';
    }
  }

  public showToast(message: string): void {
    this.toastEl.textContent = message;
    this.toastEl.classList.add('visible');
    if (this.toastTimer !== null) {
      window.clearTimeout(this.toastTimer);
    }
    this.toastTimer = window.setTimeout(() => {
      this.toastEl.classList.remove('visible');
      this.toastTimer = null;
    }, 2000);
  }

  public openSearch(): void {
    this.searchOpen = true;
    this.searchBackdrop.classList.add('open');
    this.searchInput.value = '';
    this.searchSelectedIdx = 0;
    this.updateSearchResults();
    this.searchInput.focus();
  }

  public closeSearch(): void {
    this.searchOpen = false;
    this.searchBackdrop.classList.remove('open');
    this.searchInput.blur();
  }

  public dispose(): void {
    window.removeEventListener('keydown', this.handleKeyDownBound);
    if (this.toastTimer !== null) {
      window.clearTimeout(this.toastTimer);
    }
    this.labelsLayer.remove();
    this.hudRoot.remove();
  }

  private renderTooltipTelemetry(node: SymbolNode): void {
    const tel = this.callbacks.getTelemetry(node.id);
    const calls = tel ? `${tel.callsPerSec.toFixed(1)}/s` : '0.0/s';
    const heat = tel ? `${Math.round(tel.cpuHeat * 100)}%` : '0%';

    const cell1 = document.createElement('div');
    cell1.textContent = 'LOC ';
    const b1 = document.createElement('b');
    b1.textContent = String(node.metrics.loc);
    cell1.appendChild(b1);

    const cell2 = document.createElement('div');
    cell2.textContent = 'CPLX ';
    const b2 = document.createElement('b');
    b2.textContent = String(node.metrics.complexity);
    cell2.appendChild(b2);

    const cell3 = document.createElement('div');
    cell3.textContent = 'CALLS ';
    const b3 = document.createElement('b');
    b3.textContent = calls;
    cell3.appendChild(b3);

    const cell4 = document.createElement('div');
    cell4.textContent = 'HEAT ';
    const b4 = document.createElement('b');
    b4.className = 'tooltip-heat-val';
    b4.textContent = heat;
    cell4.appendChild(b4);

    this.tooltipMetricsEl.replaceChildren(cell1, cell2, cell3, cell4);
  }

  private renderDrawerTelemetry(node: SymbolNode): void {
    const tel = this.callbacks.getTelemetry(node.id);
    const calls = tel ? `${tel.callsPerSec.toFixed(1)} /s` : '0.0 /s';
    const heat = tel ? `${Math.round(tel.cpuHeat * 100)}%` : '0%';
    const alloc = tel ? formatBytes(tel.allocBytes) : '0 B';
    const errs = tel ? String(tel.errorCount) : '0';

    const row1 = this.makeTelemetrySpan('CALLS/S ', calls, 't-val-cyan');
    const row2 = this.makeTelemetrySpan('CPU HEAT ', heat, 't-val-amber');
    const row3 = this.makeTelemetrySpan('ALLOC ', alloc, 't-val-amber');
    const row4 = this.makeTelemetrySpan('ERRORS ', errs, tel && tel.errorCount > 0 ? 't-val-crimson' : '');
    this.drawerTelemetryEl.replaceChildren(row1, row2, row3, row4);
  }

  private renderNodePills(container: HTMLDivElement, nodes: SymbolNode[], variant: 'caller' | 'callee'): void {
    if (nodes.length === 0) {
      const empty = document.createElement('span');
      empty.className = 'pill-empty';
      empty.textContent = variant === 'caller' ? 'No direct callers' : 'No direct callees';
      container.replaceChildren(empty);
      return;
    }

    const fragment = document.createDocumentFragment();
    const limit = Math.min(nodes.length, 32);
    for (let i = 0; i < limit; i++) {
      const target = nodes[i];
      const pill = document.createElement('button');
      pill.type = 'button';
      pill.className = `node-pill ${variant}`;
      pill.textContent = target.name;
      pill.title = `${target.file}:${target.startLine}`;
      pill.addEventListener('click', () => {
        this.callbacks.onSelectSymbol(target, true);
      });
      fragment.appendChild(pill);
    }
    if (nodes.length > limit) {
      const more = document.createElement('span');
      more.className = 'pill-empty';
      more.textContent = `+${nodes.length - limit} more`;
      fragment.appendChild(more);
    }
    container.replaceChildren(fragment);
  }

  private updateTimelineReadout(): void {
    if (!this.paused) {
      this.timeReadoutEl.textContent = '● LIVE';
      this.timeReadoutEl.classList.remove('paused');
      return;
    }
    const refMs = this.historyToMs > 0 ? this.historyToMs : Date.now();
    const curMs = this.currentScrubMs > 0 ? this.currentScrubMs : refMs;
    const deltaSec = Math.max(0, (refMs - curMs) / 1000);
    this.timeReadoutEl.textContent = `-${deltaSec.toFixed(1)}s PAUSED`;
    this.timeReadoutEl.classList.add('paused');
  }

  private updateSearchResults(): void {
    const q = this.searchInput.value.trim();
    const scored: Array<{ node: SymbolNode; score: number }> = [];

    for (let i = 0; i < this.allNodes.length; i++) {
      const n = this.allNodes[i];
      if (!q) {
        const tel = this.callbacks.getTelemetry(n.id);
        const heatScore = tel ? tel.cpuHeat * 500 + tel.callsPerSec * 2 : 0;
        scored.push({ node: n, score: heatScore + n.metrics.complexity * 2 + n.metrics.fanIn });
      } else {
        const sName = fuzzyScore(q, n.name);
        const sFile = fuzzyScore(q, n.file) * 0.65;
        const sId = fuzzyScore(q, n.id) * 0.55;
        const best = Math.max(sName, sFile, sId);
        if (best >= 0) {
          scored.push({ node: n, score: best });
        }
      }
    }

    scored.sort((a, b) => b.score - a.score);
    this.searchMatches = scored.slice(0, 40).map((item) => item.node);
    this.searchSelectedIdx = Math.min(this.searchSelectedIdx, Math.max(this.searchMatches.length - 1, 0));
    this.searchCountEl.textContent = `${this.searchMatches.length} / ${this.allNodes.length}`;
    this.renderSearchList();
  }

  private renderSearchList(): void {
    const fragment = document.createDocumentFragment();
    for (let i = 0; i < this.searchMatches.length; i++) {
      const n = this.searchMatches[i];
      const item = document.createElement('div');
      item.className = `search-item${i === this.searchSelectedIdx ? ' selected' : ''}`;

      const main = document.createElement('div');
      main.className = 'search-item-main';
      const nameEl = document.createElement('div');
      nameEl.className = 'search-item-name';
      nameEl.textContent = n.name;
      const metaEl = document.createElement('div');
      metaEl.className = 'search-item-meta';
      metaEl.textContent = `${n.file}:${n.startLine} · LOC ${n.metrics.loc} · CPLX ${n.metrics.complexity}`;
      main.append(nameEl, metaEl);

      const right = document.createElement('div');
      right.className = 'search-item-right';
      const kindTag = document.createElement('span');
      kindTag.className = `kind-tag ${n.kind}`;
      kindTag.textContent = n.kind;

      const dot = document.createElement('span');
      dot.className = 'heat-dot';
      const tel = this.callbacks.getTelemetry(n.id);
      if (tel) {
        if (tel.errorCount > 0) dot.classList.add('err');
        else if (tel.cpuHeat > 0.65) dot.classList.add('hot');
        else if (tel.cpuHeat > 0.2 || tel.callsPerSec > 0) dot.classList.add('warm');
      }
      right.append(kindTag, dot);

      item.append(main, right);
      item.addEventListener('mouseenter', () => {
        this.searchSelectedIdx = i;
        this.updateSearchSelectionClass();
      });
      item.addEventListener('click', () => {
        this.callbacks.onSelectSymbol(n, true);
        this.closeSearch();
      });
      fragment.appendChild(item);
    }

    if (this.searchMatches.length === 0) {
      const empty = document.createElement('div');
      empty.className = 'search-item';
      empty.style.color = 'var(--text-muted)';
      empty.textContent = 'No matching symbols';
      fragment.appendChild(empty);
    }

    this.searchResultsEl.replaceChildren(fragment);
  }

  private updateSearchSelectionClass(): void {
    const children = this.searchResultsEl.children;
    for (let i = 0; i < children.length; i++) {
      const el = children[i];
      const active = i === this.searchSelectedIdx;
      el.classList.toggle('selected', active);
      if (active) {
        el.scrollIntoView({ block: 'nearest' });
      }
    }
  }

  private onSearchKeyDown(e: KeyboardEvent): void {
    if (e.key === 'Escape') {
      e.preventDefault();
      this.closeSearch();
      return;
    }
    if (e.key === 'ArrowDown') {
      e.preventDefault();
      if (this.searchMatches.length > 0) {
        this.searchSelectedIdx = (this.searchSelectedIdx + 1) % this.searchMatches.length;
        this.updateSearchSelectionClass();
      }
      return;
    }
    if (e.key === 'ArrowUp') {
      e.preventDefault();
      if (this.searchMatches.length > 0) {
        this.searchSelectedIdx =
          (this.searchSelectedIdx - 1 + this.searchMatches.length) % this.searchMatches.length;
        this.updateSearchSelectionClass();
      }
      return;
    }
    if (e.key === 'Enter') {
      e.preventDefault();
      const target = this.searchMatches[this.searchSelectedIdx];
      if (target) {
        this.callbacks.onSelectSymbol(target, true);
        this.closeSearch();
      }
    }
  }

  private onGlobalKeyDown(e: KeyboardEvent): void {
    if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 'k') {
      e.preventDefault();
      if (this.searchOpen) {
        this.closeSearch();
      } else {
        this.openSearch();
      }
      return;
    }

    if (e.key === 'Escape') {
      if (this.searchOpen) {
        e.preventDefault();
        this.closeSearch();
      } else if (this.selectedNode) {
        e.preventDefault();
        this.callbacks.onClearSelection();
      }
      return;
    }

    if (this.searchOpen || isEditableElement(e.target) || e.ctrlKey || e.metaKey || e.altKey) {
      return;
    }

    if (e.code === 'Space') {
      e.preventDefault();
      this.callbacks.onTogglePaused(!this.paused);
      return;
    }

    if (e.code === 'KeyP') {
      e.preventDefault();
      this.callbacks.onExportScreenshot();
    }
  }

  private syncToggleButtons(): void {
    this.btnCalls.classList.toggle('active', this.callsOn);
    this.btnImports.classList.toggle('active', this.importsOn);
    this.btnLabels.classList.toggle('active', this.labelsOn);
    this.btnBloom.classList.toggle('active', this.bloomOn);
    this.btnHotPath.classList.toggle('active-amber', this.hotPathOn);
  }

  private makeToggleBtn(label: string, initialActive: boolean, onClick: () => void): HTMLButtonElement {
    const btn = document.createElement('button');
    btn.type = 'button';
    btn.className = `hud-btn${initialActive ? ' active' : ''}`;
    const led = document.createElement('span');
    led.className = 'led';
    const text = document.createElement('span');
    text.textContent = label;
    btn.append(led, text);
    btn.addEventListener('click', onClick);
    return btn;
  }

  private makeDivider(): HTMLSpanElement {
    const div = document.createElement('span');
    div.className = 'hud-divider';
    return div;
  }

  private makeSectionLabel(text: string): HTMLDivElement {
    const el = document.createElement('div');
    el.className = 'drawer-section-label';
    el.textContent = text;
    return el;
  }

  private makeMetricCell(label: string, value: string): HTMLDivElement {
    const cell = document.createElement('div');
    cell.className = 'metric-cell';
    const l = document.createElement('div');
    l.className = 'm-label';
    l.textContent = label;
    const v = document.createElement('div');
    v.className = 'm-val';
    v.textContent = value;
    cell.append(l, v);
    return cell;
  }

  private makeTelemetrySpan(label: string, value: string, valClass: string): HTMLDivElement {
    const el = document.createElement('div');
    el.textContent = label;
    const b = document.createElement('b');
    if (valClass) b.className = valClass;
    b.textContent = value;
    el.appendChild(b);
    return el;
  }
}
