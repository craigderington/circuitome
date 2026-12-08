import * as THREE from 'three';
import type { NodeTelemetry, PulseKind, RuntimePulseBatch } from '../types/graph';
import type { BuiltCity, EdgeCurve } from './CityBuilder';
import { createPulseMaterial } from './shaders';

const MAX_PULSE_SLOTS = 2048;
const TRAIL_PER_PULSE = 3;
const TOTAL_VERTICES = MAX_PULSE_SLOTS * TRAIL_PER_PULSE;

const TRAIL_LAGS = [0.0, 0.045, 0.095] as const;
const TRAIL_SCALES = [1.0, 0.72, 0.48] as const;

const HEAT_DECAY_RATE = 1.1;
const ACTIVITY_DECAY_RATE = 2.35;
const ERROR_DECAY_RATE = 0.85;

function pulseKindToCode(kind: PulseKind): number {
  switch (kind) {
    case 'error':
      return 2;
    case 'alloc':
      return 1;
    default:
      return 0;
  }
}

export class PulseEngine {
  public readonly points: THREE.Points;
  private readonly material: THREE.ShaderMaterial;
  private readonly geometry: THREE.BufferGeometry;

  private readonly p0Array: Float32Array;
  private readonly p1Array: Float32Array;
  private readonly p2Array: Float32Array;
  private readonly paramsArray: Float32Array;
  private readonly slotEndTime: Float32Array;

  private readonly p0Attr: THREE.BufferAttribute;
  private readonly p1Attr: THREE.BufferAttribute;
  private readonly p2Attr: THREE.BufferAttribute;
  private readonly paramsAttr: THREE.BufferAttribute;

  private nextSlot = 0;
  private pulseBuffersDirty = false;
  private elapsedTime = 0;
  private activePulseCount = 0;

  private city: BuiltCity | null = null;
  private telemetryByNodeId = new Map<string, NodeTelemetry>();

  private selectedNodeId: string | null = null;
  private callerIds = new Set<string>();
  private calleeIds = new Set<string>();
  private filterMatchIds: Set<string> | null = null;
  private hotPathOnly = false;
  private paused = false;
  private highlightDirty = false;

  constructor(pixelRatio: number) {
    this.geometry = new THREE.BufferGeometry();

    // Dummy position attribute required by Three.js Points pipeline (actual position computed in VS)
    const dummyPositions = new Float32Array(TOTAL_VERTICES * 3);
    this.p0Array = new Float32Array(TOTAL_VERTICES * 3);
    this.p1Array = new Float32Array(TOTAL_VERTICES * 3);
    this.p2Array = new Float32Array(TOTAL_VERTICES * 3);
    this.paramsArray = new Float32Array(TOTAL_VERTICES * 4);
    const trailArray = new Float32Array(TOTAL_VERTICES * 2);
    this.slotEndTime = new Float32Array(MAX_PULSE_SLOTS);

    for (let slot = 0; slot < MAX_PULSE_SLOTS; slot++) {
      this.slotEndTime[slot] = -1;
      for (let t = 0; t < TRAIL_PER_PULSE; t++) {
        const vIdx = slot * TRAIL_PER_PULSE + t;
        trailArray[vIdx * 2] = TRAIL_LAGS[t];
        trailArray[vIdx * 2 + 1] = TRAIL_SCALES[t];
        // Initialize inactive params (startTime = -100, duration = 0)
        this.paramsArray[vIdx * 4] = -100;
        this.paramsArray[vIdx * 4 + 1] = 0;
        this.paramsArray[vIdx * 4 + 2] = 0;
        this.paramsArray[vIdx * 4 + 3] = 0;
      }
    }

    this.p0Attr = new THREE.BufferAttribute(this.p0Array, 3);
    this.p1Attr = new THREE.BufferAttribute(this.p1Array, 3);
    this.p2Attr = new THREE.BufferAttribute(this.p2Array, 3);
    this.paramsAttr = new THREE.BufferAttribute(this.paramsArray, 4);

    this.p0Attr.setUsage(THREE.DynamicDrawUsage);
    this.p1Attr.setUsage(THREE.DynamicDrawUsage);
    this.p2Attr.setUsage(THREE.DynamicDrawUsage);
    this.paramsAttr.setUsage(THREE.DynamicDrawUsage);

    this.geometry.setAttribute('position', new THREE.BufferAttribute(dummyPositions, 3));
    this.geometry.setAttribute('aP0', this.p0Attr);
    this.geometry.setAttribute('aP1', this.p1Attr);
    this.geometry.setAttribute('aP2', this.p2Attr);
    this.geometry.setAttribute('aParams', this.paramsAttr);
    this.geometry.setAttribute('aTrail', new THREE.BufferAttribute(trailArray, 2));

    this.material = createPulseMaterial(pixelRatio);
    this.points = new THREE.Points(this.geometry, this.material);
    this.points.name = 'GpuConduitPulses';
    this.points.frustumCulled = false;
  }

  public attachCity(city: BuiltCity): void {
    this.city = city;
    this.telemetryByNodeId.clear();
    this.clearPulses();
    this.highlightDirty = true;
    this.syncHighlights();
  }

  public setPixelRatio(pixelRatio: number): void {
    this.material.uniforms.uPixelRatio.value = pixelRatio;
  }

  public setPaused(paused: boolean): void {
    this.paused = paused;
  }

  public setHotPathOnly(enabled: boolean): void {
    if (this.hotPathOnly !== enabled) {
      this.hotPathOnly = enabled;
      this.highlightDirty = true;
    }
  }

  public isHotPathOnly(): boolean {
    return this.hotPathOnly;
  }

  public setSelection(nodeId: string | null, callers: string[], callees: string[]): void {
    this.selectedNodeId = nodeId;
    this.callerIds.clear();
    for (let i = 0; i < callers.length; i++) {
      this.callerIds.add(callers[i]);
    }
    this.calleeIds.clear();
    for (let i = 0; i < callees.length; i++) {
      this.calleeIds.add(callees[i]);
    }
    this.highlightDirty = true;
    this.syncHighlights();
  }

  public setFilterMatches(matchedIds: Set<string> | null): void {
    this.filterMatchIds = matchedIds;
    this.highlightDirty = true;
    this.syncHighlights();
  }

  public getNodeTelemetry(nodeId: string): NodeTelemetry | undefined {
    return this.telemetryByNodeId.get(nodeId);
  }

  public getActivePulseCount(): number {
    return this.activePulseCount;
  }

  public ingestBatch(batch: RuntimePulseBatch): void {
    if (!this.city || !this.city.attributes) {
      return;
    }

    const attrs = this.city.attributes;
    const heatArr = attrs.heat.array as Float32Array;
    const actArr = attrs.activity.array as Float32Array;
    const errArr = attrs.error.array as Float32Array;

    let attrsChanged = false;
    const nodeHeat = batch.nodeHeat;
    if (nodeHeat) {
      for (const nodeId in nodeHeat) {
        const tel = nodeHeat[nodeId];
        if (!tel) {
          continue;
        }
        this.telemetryByNodeId.set(nodeId, tel);

        const idx = this.city.nodeIndexById.get(nodeId);
        if (idx === undefined) {
          continue;
        }

        const targetHeat = Math.min(Math.max(tel.cpuHeat, 0), 1);
        const callAct = tel.callsPerSec > 0 ? Math.min(0.25 + Math.log10(tel.callsPerSec + 1) * 0.32, 1.0) : 0;
        const allocBoost = tel.allocBytes > 0 ? Math.min(Math.log10(tel.allocBytes + 1) * 0.12, 0.7) : 0;
        const targetAct = Math.max(callAct, allocBoost);
        const targetErr = tel.errorCount > 0 ? Math.min(0.55 + Math.log2(tel.errorCount + 1) * 0.18, 1.0) : 0;

        if (targetHeat > heatArr[idx]) {
          heatArr[idx] = targetHeat;
          attrsChanged = true;
        }
        if (targetAct > actArr[idx]) {
          actArr[idx] = targetAct;
          attrsChanged = true;
        }
        if (targetErr > errArr[idx]) {
          errArr[idx] = targetErr;
          attrsChanged = true;
        }
      }
    }

    const edgePulses = batch.edgePulses;
    if (edgePulses && edgePulses.length > 0) {
      for (let i = 0; i < edgePulses.length; i++) {
        const ep = edgePulses[i];
        const curve = this.city.edgeCurveById.get(ep.edgeId);
        if (!curve) {
          continue;
        }
        this.spawnPulse(curve, ep.intensity, ep.kind);

        // Give source & target monoliths a crisp electrical activity spark
        const srcIdx = this.city.nodeIndexById.get(curve.sourceId);
        const dstIdx = this.city.nodeIndexById.get(curve.targetId);
        const boost = Math.min(Math.max(ep.intensity, 0.25), 1.0);
        if (srcIdx !== undefined && boost * 0.75 > actArr[srcIdx]) {
          actArr[srcIdx] = boost * 0.75;
          attrsChanged = true;
        }
        if (dstIdx !== undefined && boost > actArr[dstIdx]) {
          actArr[dstIdx] = boost;
          attrsChanged = true;
        }
        if (ep.kind === 'error' && dstIdx !== undefined && 0.9 > errArr[dstIdx]) {
          errArr[dstIdx] = 0.9;
          attrsChanged = true;
        }
      }
    }

    if (attrsChanged) {
      attrs.heat.needsUpdate = true;
      attrs.activity.needsUpdate = true;
      attrs.error.needsUpdate = true;
      if (this.hotPathOnly) {
        this.highlightDirty = true;
      }
    }
  }

  public applyHistoricalBatch(batch: RuntimePulseBatch | null): void {
    if (!this.city || !this.city.attributes) {
      return;
    }

    const attrs = this.city.attributes;
    const heatArr = attrs.heat.array as Float32Array;
    const actArr = attrs.activity.array as Float32Array;
    const errArr = attrs.error.array as Float32Array;

    heatArr.fill(0);
    actArr.fill(0);
    errArr.fill(0);
    this.telemetryByNodeId.clear();
    this.clearPulses();

    if (batch) {
      this.ingestBatch(batch);
    }

    attrs.heat.needsUpdate = true;
    attrs.activity.needsUpdate = true;
    attrs.error.needsUpdate = true;
    this.highlightDirty = true;
    this.syncHighlights();
  }

  public update(dt: number, elapsedTime: number): void {
    this.elapsedTime = elapsedTime;
    this.material.uniforms.uTime.value = elapsedTime;

    // Upload newly spawned pulse slots in one batch
    if (this.pulseBuffersDirty) {
      this.p0Attr.needsUpdate = true;
      this.p1Attr.needsUpdate = true;
      this.p2Attr.needsUpdate = true;
      this.paramsAttr.needsUpdate = true;
      this.pulseBuffersDirty = false;
    }

    // Count currently live pulses (zero allocations)
    let liveCount = 0;
    for (let i = 0; i < MAX_PULSE_SLOTS; i++) {
      if (this.slotEndTime[i] > elapsedTime) {
        liveCount++;
      }
    }
    this.activePulseCount = liveCount;

    if (!this.city || !this.city.attributes) {
      return;
    }

    // Smooth exponential decay of node thermal/activity/error attributes when running live
    if (!this.paused && dt > 0) {
      const attrs = this.city.attributes;
      const heatArr = attrs.heat.array as Float32Array;
      const actArr = attrs.activity.array as Float32Array;
      const errArr = attrs.error.array as Float32Array;

      const heatMul = Math.exp(-dt * HEAT_DECAY_RATE);
      const actMul = Math.exp(-dt * ACTIVITY_DECAY_RATE);
      const errMul = Math.exp(-dt * ERROR_DECAY_RATE);

      let heatChanged = false;
      let actChanged = false;
      let errChanged = false;

      const count = heatArr.length;
      for (let i = 0; i < count; i++) {
        const h = heatArr[i];
        if (h > 0.002) {
          const next = h * heatMul;
          heatArr[i] = next < 0.002 ? 0 : next;
          heatChanged = true;
        }
        const a = actArr[i];
        if (a > 0.002) {
          const next = a * actMul;
          actArr[i] = next < 0.002 ? 0 : next;
          actChanged = true;
        }
        const e = errArr[i];
        if (e > 0.002) {
          const next = e * errMul;
          errArr[i] = next < 0.002 ? 0 : next;
          errChanged = true;
        }
      }

      if (heatChanged) attrs.heat.needsUpdate = true;
      if (actChanged) attrs.activity.needsUpdate = true;
      if (errChanged) attrs.error.needsUpdate = true;

      if (this.hotPathOnly && (heatChanged || actChanged || errChanged)) {
        this.highlightDirty = true;
      }
    }

    if (this.highlightDirty) {
      this.syncHighlights();
    }
  }

  public dispose(): void {
    this.geometry.dispose();
    this.material.dispose();
  }

  private spawnPulse(curve: EdgeCurve, intensity: number, kind: PulseKind): void {
    const slot = this.nextSlot;
    this.nextSlot = (this.nextSlot + 1) % MAX_PULSE_SLOTS;

    const clampedIntensity = Math.min(Math.max(intensity, 0.25), 1.35);
    const kindCode = pulseKindToCode(kind);
    // Faster travel for high-intensity bursts, slightly longer for error pulses for legibility
    const duration = kind === 'error' ? 0.95 : Math.max(0.42, 0.86 - clampedIntensity * 0.22);
    const startTime = this.elapsedTime;
    this.slotEndTime[slot] = startTime + duration * 1.15;

    for (let t = 0; t < TRAIL_PER_PULSE; t++) {
      const vIdx = slot * TRAIL_PER_PULSE + t;
      const i3 = vIdx * 3;
      const i4 = vIdx * 4;

      this.p0Array[i3] = curve.p0x;
      this.p0Array[i3 + 1] = curve.p0y;
      this.p0Array[i3 + 2] = curve.p0z;

      this.p1Array[i3] = curve.p1x;
      this.p1Array[i3 + 1] = curve.p1y;
      this.p1Array[i3 + 2] = curve.p1z;

      this.p2Array[i3] = curve.p2x;
      this.p2Array[i3 + 1] = curve.p2y;
      this.p2Array[i3 + 2] = curve.p2z;

      this.paramsArray[i4] = startTime;
      this.paramsArray[i4 + 1] = duration;
      this.paramsArray[i4 + 2] = clampedIntensity;
      this.paramsArray[i4 + 3] = kindCode;
    }

    this.pulseBuffersDirty = true;
  }

  private clearPulses(): void {
    this.slotEndTime.fill(-1);
    for (let v = 0; v < TOTAL_VERTICES; v++) {
      this.paramsArray[v * 4] = -100;
      this.paramsArray[v * 4 + 1] = 0;
      this.paramsArray[v * 4 + 2] = 0;
    }
    this.pulseBuffersDirty = true;
    this.activePulseCount = 0;
  }

  private syncHighlights(): void {
    this.highlightDirty = false;
    if (!this.city || !this.city.attributes) {
      return;
    }

    const attrs = this.city.attributes;
    const selArr = attrs.selected.array as Float32Array;
    const hlArr = attrs.highlight.array as Float32Array;
    const heatArr = attrs.heat.array as Float32Array;
    const actArr = attrs.activity.array as Float32Array;
    const errArr = attrs.error.array as Float32Array;

    const nodes = this.city.nodeByIndex;
    const hasSelection = this.selectedNodeId !== null;
    const hasFilter = this.filterMatchIds !== null && this.filterMatchIds.size > 0;

    for (let i = 0; i < nodes.length; i++) {
      const id = nodes[i].id;
      const isSelected = id === this.selectedNodeId;
      selArr[i] = isSelected ? 1 : 0;

      if (isSelected) {
        hlArr[i] = 0;
        continue;
      }

      if (hasSelection) {
        if (this.callerIds.has(id)) {
          hlArr[i] = 1; // Acid Cyan caller
          continue;
        }
        if (this.calleeIds.has(id)) {
          hlArr[i] = 2; // Oxidized Amber callee
          continue;
        }
        // Gently dim unrelated buildings when inspecting a node or in hot-path mode
        hlArr[i] = -1;
        continue;
      }

      if (hasFilter && this.filterMatchIds) {
        hlArr[i] = this.filterMatchIds.has(id) ? 1 : -1;
        continue;
      }

      if (this.hotPathOnly) {
        const isWarm = heatArr[i] >= 0.08 || actArr[i] >= 0.08 || errArr[i] >= 0.05;
        hlArr[i] = isWarm ? 0 : -1;
      } else {
        hlArr[i] = 0;
      }
    }

    attrs.selected.needsUpdate = true;
    attrs.highlight.needsUpdate = true;
  }
}
