import * as THREE from 'three';
import { EffectComposer } from 'three/examples/jsm/postprocessing/EffectComposer.js';
import { OutputPass } from 'three/examples/jsm/postprocessing/OutputPass.js';
import { RenderPass } from 'three/examples/jsm/postprocessing/RenderPass.js';
import { UnrealBloomPass } from 'three/examples/jsm/postprocessing/UnrealBloomPass.js';
import type {
  NodeTelemetry,
  RuntimePulseBatch,
  SymbolNode,
  TopologySnapshot,
} from '../types/graph';
import { CameraRig } from './CameraRig';
import { CityBuilder, type BuiltCity } from './CityBuilder';
import { PulseEngine } from './PulseEngine';
import { RaycastPicker, type HoverHit } from './RaycastPicker';
import { PALETTE } from './shaders';

export interface ProjectedLabel {
  id: string;
  name: string;
  x: number;
  y: number;
  opacity: number;
}

export interface SceneMetrics {
  fps: number;
  nodeCount: number;
  edgeCount: number;
  districtCount: number;
  revision: number;
  pulseCount: number;
}

export interface SceneManagerCallbacks {
  onHover?: (hit: HoverHit | null) => void;
  onSelect?: (node: SymbolNode | null, callers: SymbolNode[], callees: SymbolNode[]) => void;
  onLabelsUpdate?: (labels: ProjectedLabel[], visible: boolean) => void;
  onMetrics?: (metrics: SceneMetrics) => void;
  onNotice?: (message: string) => void;
}

export interface CartographDebugHandle {
  readonly fps: number;
  readonly nodeCount: number;
  readonly edgeCount: number;
  readonly districtCount: number;
  readonly revision: number;
  readonly pulseCount: number;
  readonly wsConnected: boolean;
  readonly canvasWidth: number;
  readonly canvasHeight: number;
  readonly selectedNodeId: string | null;
  readonly paused: boolean;
  readonly bloomEnabled: boolean;
  readonly hotPathOnly: boolean;
}

declare global {
  interface Window {
    __CARTOGRAPH_DEBUG__?: CartographDebugHandle;
  }
}

export class SceneManager {
  private readonly container: HTMLElement;
  private readonly callbacks: SceneManagerCallbacks;

  private readonly renderer: THREE.WebGLRenderer;
  private readonly scene: THREE.Scene;
  private readonly composer: EffectComposer;
  private readonly bloomPass: UnrealBloomPass;

  private readonly cityBuilder: CityBuilder;
  private readonly pulseEngine: PulseEngine;
  private readonly cameraRig: CameraRig;
  private readonly picker: RaycastPicker;

  private readonly resizeObserver: ResizeObserver;
  private readonly projectVec = new THREE.Vector3();

  private rafId: number | null = null;
  private lastFrameMs = 0;
  private elapsedSeconds = 0;
  private fpsFrames = 0;
  private fpsWindowStart = 0;
  private currentFps = 60;
  private lastHudEmitMs = 0;
  private lastLabelEmitMs = 0;

  private hasFramedOnce = false;
  private selectedNodeId: string | null = null;
  private bloomEnabled = true;
  private labelsVisible = true;
  private paused = false;
  private wsConnected = false;

  constructor(container: HTMLElement, callbacks: SceneManagerCallbacks) {
    this.container = container;
    this.callbacks = callbacks;

    const width = Math.max(container.clientWidth, 1);
    const height = Math.max(container.clientHeight, 1);
    const pixelRatio = Math.min(window.devicePixelRatio || 1, 2);

    this.renderer = new THREE.WebGLRenderer({
      antialias: true,
      powerPreference: 'high-performance',
      preserveDrawingBuffer: true,
    });
    this.renderer.setPixelRatio(pixelRatio);
    this.renderer.setSize(width, height, false);
    this.renderer.toneMapping = THREE.ACESFilmicToneMapping;
    this.renderer.toneMappingExposure = 1.06;
    this.renderer.outputColorSpace = THREE.SRGBColorSpace;
    this.renderer.domElement.style.display = 'block';
    this.renderer.domElement.style.width = '100%';
    this.renderer.domElement.style.height = '100%';
    this.renderer.domElement.style.cursor = 'grab';
    container.appendChild(this.renderer.domElement);

    this.scene = new THREE.Scene();
    this.scene.background = new THREE.Color(PALETTE.voidObsidian);

    this.cameraRig = new CameraRig(this.renderer.domElement, width / height, (msg) => {
      this.callbacks.onNotice?.(msg);
    });

    this.cityBuilder = new CityBuilder();
    this.scene.add(this.cityBuilder.root);

    this.pulseEngine = new PulseEngine(pixelRatio);
    this.scene.add(this.pulseEngine.points);

    // Post-processing pipeline tuned for crisp nocturnal rotoscope glow
    this.composer = new EffectComposer(this.renderer);
    this.composer.setPixelRatio(pixelRatio);
    this.composer.setSize(width, height);

    const renderPass = new RenderPass(this.scene, this.cameraRig.camera);
    this.bloomPass = new UnrealBloomPass(
      new THREE.Vector2(width, height),
      0.42, // subtle glow strength
      0.34, // tight radius for crisp architectural lines
      0.72, // high threshold so cold monoliths remain razor-sharp
    );
    const outputPass = new OutputPass();

    this.composer.addPass(renderPass);
    this.composer.addPass(this.bloomPass);
    this.composer.addPass(outputPass);

    this.picker = new RaycastPicker(this.renderer.domElement, this.cameraRig.camera, {
      onHover: (hit) => this.callbacks.onHover?.(hit),
      onSelect: (node) => this.selectNode(node ? node.id : null, false),
    });

    this.resizeObserver = new ResizeObserver(() => this.handleResize());
    this.resizeObserver.observe(container);

    this.installDebugHook();
  }

  public start(): void {
    if (this.rafId !== null) {
      return;
    }
    const now = performance.now();
    this.lastFrameMs = now;
    this.fpsWindowStart = now;
    this.fpsFrames = 0;

    const tick = (nowMs: number) => {
      this.rafId = requestAnimationFrame(tick);
      this.step(nowMs);
    };
    this.rafId = requestAnimationFrame(tick);
  }

  public loadTopology(snapshot: TopologySnapshot): BuiltCity {
    const city = this.cityBuilder.build(snapshot);
    this.pulseEngine.attachCity(city);
    this.picker.setCity(city);

    if (!this.hasFramedOnce && (snapshot.nodes.length > 0 || snapshot.districts.length > 0)) {
      this.hasFramedOnce = true;
      this.cameraRig.frameCity(city.bounds, true);
    }

    // Preserve selection across hot reloads if the symbol still exists
    if (this.selectedNodeId !== null) {
      if (city.nodeIndexById.has(this.selectedNodeId)) {
        this.selectNode(this.selectedNodeId, false);
      } else {
        this.selectNode(null, false);
      }
    }

    this.emitMetrics();
    this.emitProjectedLabels();
    return city;
  }

  public ingestPulse(batch: RuntimePulseBatch): void {
    if (this.paused) {
      return;
    }
    this.pulseEngine.ingestBatch(batch);
  }

  public applyHistoricalBatch(batch: RuntimePulseBatch | null): void {
    this.pulseEngine.applyHistoricalBatch(batch);
  }

  public getCity(): BuiltCity | null {
    return this.cityBuilder.getCity();
  }

  public getSelectedNode(): SymbolNode | null {
    const city = this.cityBuilder.getCity();
    if (!city || !this.selectedNodeId) {
      return null;
    }
    const idx = city.nodeIndexById.get(this.selectedNodeId);
    return idx !== undefined ? city.nodeByIndex[idx] : null;
  }

  public getNodeTelemetry(nodeId: string): NodeTelemetry | undefined {
    return this.pulseEngine.getNodeTelemetry(nodeId);
  }

  public selectNode(nodeId: string | null, flyTo: boolean): void {
    const city = this.cityBuilder.getCity();
    if (!city || !nodeId) {
      this.selectedNodeId = null;
      this.pulseEngine.setSelection(null, [], []);
      this.callbacks.onSelect?.(null, [], []);
      return;
    }

    const idx = city.nodeIndexById.get(nodeId);
    if (idx === undefined) {
      return;
    }

    const node = city.nodeByIndex[idx];
    const callerIds = city.callersById.get(nodeId) ?? [];
    const calleeIds = city.calleesById.get(nodeId) ?? [];

    this.selectedNodeId = nodeId;
    this.pulseEngine.setSelection(nodeId, callerIds, calleeIds);

    const callers: SymbolNode[] = [];
    for (const id of callerIds) {
      const cIdx = city.nodeIndexById.get(id);
      if (cIdx !== undefined) callers.push(city.nodeByIndex[cIdx]);
    }
    const callees: SymbolNode[] = [];
    for (const id of calleeIds) {
      const cIdx = city.nodeIndexById.get(id);
      if (cIdx !== undefined) callees.push(city.nodeByIndex[cIdx]);
    }

    if (flyTo) {
      this.cameraRig.flyToNode(node);
    }

    this.callbacks.onSelect?.(node, callers, callees);
  }

  public focusNodeById(nodeId: string): void {
    this.selectNode(nodeId, true);
  }

  public resetView(): void {
    const city = this.cityBuilder.getCity();
    if (city) {
      this.cameraRig.frameCity(city.bounds, false);
    }
  }

  public setCallsVisible(visible: boolean): void {
    this.cityBuilder.setCallsVisible(visible);
  }

  public setImportsVisible(visible: boolean): void {
    this.cityBuilder.setImportsVisible(visible);
  }

  public setLabelsVisible(visible: boolean): void {
    this.labelsVisible = visible;
    this.emitProjectedLabels();
  }

  public setBloomEnabled(enabled: boolean): void {
    this.bloomEnabled = enabled;
    this.bloomPass.enabled = enabled;
  }

  public setHotPathOnly(enabled: boolean): void {
    this.pulseEngine.setHotPathOnly(enabled);
    this.cityBuilder.setConduitsDimmed(enabled);
  }

  public setPaused(paused: boolean): void {
    this.paused = paused;
    this.pulseEngine.setPaused(paused);
  }

  public setWsConnected(connected: boolean): void {
    this.wsConnected = connected;
  }

  public setFilterQuery(query: string): void {
    const city = this.cityBuilder.getCity();
    const trimmed = query.trim().toLowerCase();
    if (!city || trimmed.length === 0) {
      this.pulseEngine.setFilterMatches(null);
      return;
    }
    const matches = new Set<string>();
    for (let i = 0; i < city.nodeByIndex.length; i++) {
      const n = city.nodeByIndex[i];
      if (
        n.name.toLowerCase().includes(trimmed) ||
        n.file.toLowerCase().includes(trimmed) ||
        n.id.toLowerCase().includes(trimmed)
      ) {
        matches.add(n.id);
      }
    }
    this.pulseEngine.setFilterMatches(matches);
  }

  public exportScreenshot(): void {
    // Render a fresh frame synchronously before capture
    this.renderFrame();
    try {
      const dataUrl = this.renderer.domElement.toDataURL('image/png');
      const link = document.createElement('a');
      const stamp = new Date().toISOString().replace(/[:.]/g, '-').slice(0, 19);
      link.download = `cartograph-${stamp}.png`;
      link.href = dataUrl;
      document.body.appendChild(link);
      link.click();
      document.body.removeChild(link);
      this.callbacks.onNotice?.('SCREENSHOT EXPORTED');
    } catch {
      this.callbacks.onNotice?.('SCREENSHOT FAILED');
    }
  }

  public dispose(): void {
    if (this.rafId !== null) {
      cancelAnimationFrame(this.rafId);
      this.rafId = null;
    }
    this.resizeObserver.disconnect();
    this.picker.dispose();
    this.cameraRig.dispose();
    this.pulseEngine.dispose();
    this.cityBuilder.dispose();
    this.composer.dispose();
    this.renderer.dispose();
    if (this.renderer.domElement.parentNode === this.container) {
      this.container.removeChild(this.renderer.domElement);
    }
  }

  private step(nowMs: number): void {
    const dt = Math.min(Math.max((nowMs - this.lastFrameMs) * 0.001, 0), 0.1);
    this.lastFrameMs = nowMs;
    this.elapsedSeconds += dt;

    // 1. Update camera & GPU animation state (zero DOM touches!)
    this.cameraRig.update(dt);
    this.cityBuilder.setTime(this.elapsedSeconds);
    this.pulseEngine.update(dt, this.elapsedSeconds);

    // 2. Render frame
    this.renderFrame();

    // 3. FPS rolling counter
    this.fpsFrames += 1;
    const fpsElapsed = nowMs - this.fpsWindowStart;
    if (fpsElapsed >= 500) {
      this.currentFps = Math.round((this.fpsFrames * 1000) / fpsElapsed);
      this.fpsFrames = 0;
      this.fpsWindowStart = nowMs;
    }

    // 4. Throttled HUD metrics (~8 Hz)
    if (nowMs - this.lastHudEmitMs >= 125) {
      this.lastHudEmitMs = nowMs;
      this.emitMetrics();
    }

    // 5. Throttled district label projection (~15 Hz)
    if (this.labelsVisible && nowMs - this.lastLabelEmitMs >= 66) {
      this.lastLabelEmitMs = nowMs;
      this.emitProjectedLabels();
    }
  }

  private renderFrame(): void {
    // Always render through composer so OutputPass applies identical ACESFilmic + sRGB color management
    // whether UnrealBloomPass is enabled or disabled.
    this.composer.render();
  }

  private emitMetrics(): void {
    const city = this.cityBuilder.getCity();
    this.callbacks.onMetrics?.({
      fps: this.currentFps,
      nodeCount: city ? city.nodeByIndex.length : 0,
      edgeCount: city ? city.snapshot.edges.length : 0,
      districtCount: city ? city.snapshot.districts.length : 0,
      revision: city ? city.snapshot.revision : 0,
      pulseCount: this.pulseEngine.getActivePulseCount(),
    });
  }

  private emitProjectedLabels(): void {
    const city = this.cityBuilder.getCity();
    if (!this.labelsVisible || !city || city.snapshot.districts.length === 0) {
      this.callbacks.onLabelsUpdate?.([], false);
      return;
    }

    const width = this.container.clientWidth;
    const height = this.container.clientHeight;
    if (width <= 0 || height <= 0) {
      return;
    }

    const camPos = this.cameraRig.camera.position;
    const districts = city.snapshot.districts;
    const out: ProjectedLabel[] = [];

    for (let i = 0; i < districts.length; i++) {
      const dist = districts[i];
      const wx = dist.bounds.x + dist.bounds.w * 0.5;
      const wz = dist.bounds.z + dist.bounds.d * 0.5;
      const wy = 0.25;

      this.projectVec.set(wx, wy, wz);
      const distance = this.projectVec.distanceTo(camPos);
      this.projectVec.project(this.cameraRig.camera);

      // Behind camera or outside clip frustum
      if (
        this.projectVec.z < -1 ||
        this.projectVec.z > 1 ||
        this.projectVec.x < -1.08 ||
        this.projectVec.x > 1.08 ||
        this.projectVec.y < -1.08 ||
        this.projectVec.y > 1.08
      ) {
        continue;
      }

      const sx = (this.projectVec.x * 0.5 + 0.5) * width;
      const sy = (-this.projectVec.y * 0.5 + 0.5) * height;
      const opacity = THREE.MathUtils.clamp(1.2 - distance / Math.max(city.bounds.radius * 4.5, 220), 0.18, 0.92);

      out.push({
        id: dist.id,
        name: dist.name || dist.path || dist.id,
        x: sx,
        y: sy,
        opacity,
      });
    }

    this.callbacks.onLabelsUpdate?.(out, true);
  }

  private handleResize(): void {
    const width = Math.max(this.container.clientWidth, 1);
    const height = Math.max(this.container.clientHeight, 1);
    const pixelRatio = Math.min(window.devicePixelRatio || 1, 2);

    this.cameraRig.setAspect(width / height);
    this.renderer.setPixelRatio(pixelRatio);
    this.renderer.setSize(width, height, false);
    this.composer.setPixelRatio(pixelRatio);
    this.composer.setSize(width, height);
    this.bloomPass.setSize(width, height);
    this.pulseEngine.setPixelRatio(pixelRatio);
    this.emitProjectedLabels();
  }

  private installDebugHook(): void {
    const self = this;
    window.__CARTOGRAPH_DEBUG__ = {
      get fps() {
        return self.currentFps;
      },
      get nodeCount() {
        return self.cityBuilder.getCity()?.nodeByIndex.length ?? 0;
      },
      get edgeCount() {
        return self.cityBuilder.getCity()?.snapshot.edges.length ?? 0;
      },
      get districtCount() {
        return self.cityBuilder.getCity()?.snapshot.districts.length ?? 0;
      },
      get revision() {
        return self.cityBuilder.getCity()?.snapshot.revision ?? 0;
      },
      get pulseCount() {
        return self.pulseEngine.getActivePulseCount();
      },
      get wsConnected() {
        return self.wsConnected;
      },
      get canvasWidth() {
        return self.renderer.domElement.width;
      },
      get canvasHeight() {
        return self.renderer.domElement.height;
      },
      get selectedNodeId() {
        return self.selectedNodeId;
      },
      get paused() {
        return self.paused;
      },
      get bloomEnabled() {
        return self.bloomEnabled;
      },
      get hotPathOnly() {
        return self.pulseEngine.isHotPathOnly();
      },
    };
  }
}
