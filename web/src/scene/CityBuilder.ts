import * as THREE from 'three';
import type { CallEdge, District, EdgeKind, SymbolKind, SymbolNode, TopologySnapshot } from '../types/graph';
import {
  PALETTE,
  createConduitMaterial,
  createGroundMaterial,
  createMonolithMaterial,
} from './shaders';

export interface EdgeCurve {
  edgeId: string;
  sourceId: string;
  targetId: string;
  kind: EdgeKind;
  p0x: number;
  p0y: number;
  p0z: number;
  p1x: number;
  p1y: number;
  p1z: number;
  p2x: number;
  p2y: number;
  p2z: number;
}

export interface CityBounds {
  box: THREE.Box3;
  center: THREE.Vector3;
  size: THREE.Vector3;
  radius: number;
}

export interface MonolithAttributes {
  heat: THREE.InstancedBufferAttribute;
  activity: THREE.InstancedBufferAttribute;
  error: THREE.InstancedBufferAttribute;
  selected: THREE.InstancedBufferAttribute;
  highlight: THREE.InstancedBufferAttribute;
  kind: THREE.InstancedBufferAttribute;
}

export interface BuiltCity {
  snapshot: TopologySnapshot;
  buildingMesh: THREE.InstancedMesh | null;
  buildingMaterial: THREE.ShaderMaterial | null;
  attributes: MonolithAttributes | null;
  callConduits: THREE.LineSegments | null;
  callConduitMaterial: THREE.ShaderMaterial | null;
  importConduits: THREE.LineSegments | null;
  importConduitMaterial: THREE.ShaderMaterial | null;
  nodeIndexById: Map<string, number>;
  nodeByIndex: SymbolNode[];
  districtById: Map<string, District>;
  edgeCurveById: Map<string, EdgeCurve>;
  callersById: Map<string, string[]>;
  calleesById: Map<string, string[]>;
  bounds: CityBounds;
}

function symbolKindToFloat(kind: SymbolKind): number {
  switch (kind) {
    case 'func':
      return 0;
    case 'method':
      return 1;
    case 'struct':
      return 2;
    case 'interface':
      return 3;
    case 'file':
      return 4;
    default:
      return 0;
  }
}

export class CityBuilder {
  public readonly root: THREE.Group;
  private readonly groundMesh: THREE.Mesh;
  private readonly groundMaterial: THREE.ShaderMaterial;
  private readonly dynamicGroup: THREE.Group;

  private currentCity: BuiltCity | null = null;
  private callsVisible = true;
  private importsVisible = true;
  private conduitsDimmed = false;

  private disposables: Array<{ dispose: () => void }> = [];

  constructor() {
    this.root = new THREE.Group();
    this.root.name = 'CartographCityRoot';

    this.groundMaterial = createGroundMaterial();
    const groundGeo = new THREE.PlaneGeometry(2400, 2400, 1, 1);
    groundGeo.rotateX(-Math.PI / 2);
    this.groundMesh = new THREE.Mesh(groundGeo, this.groundMaterial);
    this.groundMesh.position.y = -0.05;
    this.groundMesh.frustumCulled = false;
    this.groundMesh.name = 'PcbGroundPlane';
    this.root.add(this.groundMesh);

    this.dynamicGroup = new THREE.Group();
    this.dynamicGroup.name = 'CityDynamicLayer';
    this.root.add(this.dynamicGroup);
  }

  public getCity(): BuiltCity | null {
    return this.currentCity;
  }

  public build(snapshot: TopologySnapshot): BuiltCity {
    this.clearDynamic();

    const districts = snapshot.districts ?? [];
    const nodes = snapshot.nodes ?? [];
    const edges = snapshot.edges ?? [];

    const districtById = new Map<string, District>();
    for (const d of districts) {
      districtById.set(d.id, d);
    }

    const nodeIndexById = new Map<string, number>();
    const nodeByIndex: SymbolNode[] = new Array(nodes.length);

    const box = new THREE.Box3();
    for (let i = 0; i < nodes.length; i++) {
      const node = nodes[i];
      nodeIndexById.set(node.id, i);
      nodeByIndex[i] = node;

      const w = Math.max(node.size.w, 0.45);
      const h = Math.max(node.size.h, 0.45);
      const d = Math.max(node.size.d, 0.45);
      const halfW = w * 0.5;
      const halfD = d * 0.5;
      box.expandByPoint(new THREE.Vector3(node.pos.x - halfW, node.pos.y, node.pos.z - halfD));
      box.expandByPoint(new THREE.Vector3(node.pos.x + halfW, node.pos.y + h, node.pos.z + halfD));
    }

    for (const dist of districts) {
      const { x, z, w, d } = dist.bounds;
      box.expandByPoint(new THREE.Vector3(x, 0, z));
      box.expandByPoint(new THREE.Vector3(x + w, 0.2, z + d));
    }

    if (box.isEmpty()) {
      box.min.set(-20, 0, -20);
      box.max.set(20, 12, 20);
    }

    const center = new THREE.Vector3();
    const size = new THREE.Vector3();
    box.getCenter(center);
    box.getSize(size);
    const radius = Math.max(size.length() * 0.5, 16);
    const bounds: CityBounds = { box, center, size, radius };

    // Position and tune ground plane & fog range relative to city scale
    const groundSpan = Math.max(radius * 12, 1600);
    this.groundMesh.position.set(center.x, -0.05, center.z);
    this.groundMesh.scale.set(groundSpan / 2400, 1, groundSpan / 2400);
    this.groundMaterial.uniforms.uCenter.value.copy(center);
    this.groundMaterial.uniforms.uFadeRadius.value = Math.max(radius * 3.4, 220);

    const fogNear = Math.max(radius * 2.1, 120);
    const fogFar = Math.max(radius * 6.5, 420);

    // 1. District Platform Pads & Perimeter Hairlines
    if (districts.length > 0) {
      this.buildDistrictPlatforms(districts);
    }

    // 2. Single InstancedMesh for ALL Symbol Monoliths
    let buildingMesh: THREE.InstancedMesh | null = null;
    let buildingMaterial: THREE.ShaderMaterial | null = null;
    let attributes: MonolithAttributes | null = null;

    if (nodes.length > 0) {
      const boxGeo = new THREE.BoxGeometry(1, 1, 1);
      const count = nodes.length;

      const heatArr = new Float32Array(count);
      const activityArr = new Float32Array(count);
      const errorArr = new Float32Array(count);
      const selectedArr = new Float32Array(count);
      const highlightArr = new Float32Array(count);
      const kindArr = new Float32Array(count);

      for (let i = 0; i < count; i++) {
        kindArr[i] = symbolKindToFloat(nodes[i].kind);
      }

      const heat = new THREE.InstancedBufferAttribute(heatArr, 1);
      const activity = new THREE.InstancedBufferAttribute(activityArr, 1);
      const error = new THREE.InstancedBufferAttribute(errorArr, 1);
      const selected = new THREE.InstancedBufferAttribute(selectedArr, 1);
      const highlight = new THREE.InstancedBufferAttribute(highlightArr, 1);
      const kind = new THREE.InstancedBufferAttribute(kindArr, 1);

      heat.setUsage(THREE.DynamicDrawUsage);
      activity.setUsage(THREE.DynamicDrawUsage);
      error.setUsage(THREE.DynamicDrawUsage);
      selected.setUsage(THREE.DynamicDrawUsage);
      highlight.setUsage(THREE.DynamicDrawUsage);

      boxGeo.setAttribute('aHeat', heat);
      boxGeo.setAttribute('aActivity', activity);
      boxGeo.setAttribute('aError', error);
      boxGeo.setAttribute('aSelected', selected);
      boxGeo.setAttribute('aHighlight', highlight);
      boxGeo.setAttribute('aKind', kind);

      buildingMaterial = createMonolithMaterial();
      buildingMaterial.uniforms.uFogNear.value = fogNear;
      buildingMaterial.uniforms.uFogFar.value = fogFar;

      buildingMesh = new THREE.InstancedMesh(boxGeo, buildingMaterial, count);
      buildingMesh.name = 'MonolithInstancedMesh';
      buildingMesh.frustumCulled = false;

      const matrix = new THREE.Matrix4();
      const pos = new THREE.Vector3();
      const quat = new THREE.Quaternion();
      const scale = new THREE.Vector3();

      for (let i = 0; i < count; i++) {
        const node = nodes[i];
        const w = Math.max(node.size.w, 0.45);
        const h = Math.max(node.size.h, 0.45);
        const d = Math.max(node.size.d, 0.45);
        pos.set(node.pos.x, node.pos.y + h * 0.5, node.pos.z);
        scale.set(w, h, d);
        matrix.compose(pos, quat, scale);
        buildingMesh.setMatrixAt(i, matrix);
      }

      buildingMesh.instanceMatrix.needsUpdate = true;
      buildingMesh.computeBoundingBox();
      buildingMesh.computeBoundingSphere();

      this.dynamicGroup.add(buildingMesh);
      this.disposables.push(boxGeo, buildingMaterial);

      attributes = { heat, activity, error, selected, highlight, kind };
    }

    // 3. Conduits & Graph Adjacency Maps
    const {
      callConduits,
      callConduitMaterial,
      importConduits,
      importConduitMaterial,
      edgeCurveById,
      callersById,
      calleesById,
    } = this.buildConduits(edges, nodeIndexById, nodeByIndex, fogNear, fogFar);

    const built: BuiltCity = {
      snapshot,
      buildingMesh,
      buildingMaterial,
      attributes,
      callConduits,
      callConduitMaterial,
      importConduits,
      importConduitMaterial,
      nodeIndexById,
      nodeByIndex,
      districtById,
      edgeCurveById,
      callersById,
      calleesById,
      bounds,
    };

    this.currentCity = built;
    this.applyLayerState();
    return built;
  }

  public setTime(elapsedSeconds: number): void {
    if (this.currentCity?.buildingMaterial) {
      this.currentCity.buildingMaterial.uniforms.uTime.value = elapsedSeconds;
    }
  }

  public setCallsVisible(visible: boolean): void {
    this.callsVisible = visible;
    this.applyLayerState();
  }

  public setImportsVisible(visible: boolean): void {
    this.importsVisible = visible;
    this.applyLayerState();
  }

  public setConduitsDimmed(dimmed: boolean): void {
    this.conduitsDimmed = dimmed;
    this.applyLayerState();
  }

  public dispose(): void {
    this.clearDynamic();
    this.groundMesh.geometry.dispose();
    this.groundMaterial.dispose();
  }

  private applyLayerState(): void {
    if (!this.currentCity) {
      return;
    }
    if (this.currentCity.callConduits) {
      this.currentCity.callConduits.visible = this.callsVisible;
    }
    if (this.currentCity.importConduits) {
      this.currentCity.importConduits.visible = this.importsVisible;
    }
    const dimVal = this.conduitsDimmed ? 0.16 : 1.0;
    if (this.currentCity.callConduitMaterial) {
      this.currentCity.callConduitMaterial.uniforms.uDimFactor.value = dimVal;
    }
    if (this.currentCity.importConduitMaterial) {
      this.currentCity.importConduitMaterial.uniforms.uDimFactor.value = dimVal;
    }
  }

  private buildDistrictPlatforms(districts: District[]): void {
    // Merge all district slab pads into 1 BufferGeometry (2 triangles per district top + 4 thin side bevels)
    const padPositions: number[] = [];
    const framePositions: number[] = [];
    const accentPositions: number[] = [];

    const padY = 0.08;
    const frameY = 0.11;

    for (const dist of districts) {
      const x0 = dist.bounds.x;
      const z0 = dist.bounds.z;
      const w = Math.max(dist.bounds.w, 1.0);
      const d = Math.max(dist.bounds.d, 1.0);
      const x1 = x0 + w;
      const z1 = z0 + d;

      // Top quad (CCW facing +Y)
      padPositions.push(
        x0, padY, z0,
        x0, padY, z1,
        x1, padY, z1,
        x0, padY, z0,
        x1, padY, z1,
        x1, padY, z0,
      );

      // Perimeter rectangle frame
      framePositions.push(
        x0, frameY, z0, x1, frameY, z0,
        x1, frameY, z0, x1, frameY, z1,
        x1, frameY, z1, x0, frameY, z1,
        x0, frameY, z1, x0, frameY, z0,
      );

      // Subtle inset hairline trace (0.35 units inside if pad is large enough)
      const inset = Math.min(0.45, Math.min(w, d) * 0.12);
      if (w > 2.2 && d > 2.2) {
        const ix0 = x0 + inset;
        const iz0 = z0 + inset;
        const ix1 = x1 - inset;
        const iz1 = z1 - inset;
        framePositions.push(
          ix0, frameY, iz0, ix1, frameY, iz0,
          ix1, frameY, iz0, ix1, frameY, iz1,
          ix1, frameY, iz1, ix0, frameY, iz1,
          ix0, frameY, iz1, ix0, frameY, iz0,
        );
      }

      // Crisp L-shaped rotoscope corner registration markers
      const tick = Math.min(1.6, Math.min(w, d) * 0.2);
      const cy = frameY + 0.03;
      accentPositions.push(
        // Top-left
        x0, cy, z0, x0 + tick, cy, z0,
        x0, cy, z0, x0, cy, z0 + tick,
        // Top-right
        x1, cy, z0, x1 - tick, cy, z0,
        x1, cy, z0, x1, cy, z0 + tick,
        // Bottom-right
        x1, cy, z1, x1 - tick, cy, z1,
        x1, cy, z1, x1, cy, z1 - tick,
        // Bottom-left
        x0, cy, z1, x0 + tick, cy, z1,
        x0, cy, z1, x0, cy, z1 - tick,
      );
    }

    const padGeo = new THREE.BufferGeometry();
    padGeo.setAttribute('position', new THREE.Float32BufferAttribute(padPositions, 3));
    padGeo.computeVertexNormals();
    const padMat = new THREE.MeshBasicMaterial({
      color: PALETTE.slatePcb,
      transparent: true,
      opacity: 0.92,
      polygonOffset: true,
      polygonOffsetFactor: 1,
      polygonOffsetUnits: 1,
    });
    const padMesh = new THREE.Mesh(padGeo, padMat);
    padMesh.name = 'DistrictPads';
    this.dynamicGroup.add(padMesh);
    this.disposables.push(padGeo, padMat);

    const frameGeo = new THREE.BufferGeometry();
    frameGeo.setAttribute('position', new THREE.Float32BufferAttribute(framePositions, 3));
    const frameMat = new THREE.LineBasicMaterial({
      color: PALETTE.pcbTrace,
      transparent: true,
      opacity: 0.88,
    });
    const frameLines = new THREE.LineSegments(frameGeo, frameMat);
    frameLines.name = 'DistrictFrames';
    this.dynamicGroup.add(frameLines);
    this.disposables.push(frameGeo, frameMat);

    const accentGeo = new THREE.BufferGeometry();
    accentGeo.setAttribute('position', new THREE.Float32BufferAttribute(accentPositions, 3));
    const accentMat = new THREE.LineBasicMaterial({
      color: PALETTE.coldInk,
      transparent: true,
      opacity: 0.92,
    });
    const accentLines = new THREE.LineSegments(accentGeo, accentMat);
    accentLines.name = 'DistrictCornerMarkers';
    this.dynamicGroup.add(accentLines);
    this.disposables.push(accentGeo, accentMat);
  }

  private buildConduits(
    edges: CallEdge[],
    nodeIndexById: Map<string, number>,
    nodeByIndex: SymbolNode[],
    fogNear: number,
    fogFar: number,
  ): {
    callConduits: THREE.LineSegments | null;
    callConduitMaterial: THREE.ShaderMaterial | null;
    importConduits: THREE.LineSegments | null;
    importConduitMaterial: THREE.ShaderMaterial | null;
    edgeCurveById: Map<string, EdgeCurve>;
    callersById: Map<string, string[]>;
    calleesById: Map<string, string[]>;
  } {
    const edgeCurveById = new Map<string, EdgeCurve>();
    const callerSetById = new Map<string, Set<string>>();
    const calleeSetById = new Map<string, Set<string>>();

    // Count call edges first to choose optimal Bezier tessellation for 60 FPS even on huge graphs
    let callEdgeCount = 0;
    for (let i = 0; i < edges.length; i++) {
      if (edges[i].kind === 'call') {
        callEdgeCount++;
      }
    }
    const arcSegments = callEdgeCount > 4500 ? 6 : callEdgeCount > 1500 ? 8 : 12;

    const callLineVerts: number[] = [];
    const importLineVerts: number[] = [];

    for (let i = 0; i < edges.length; i++) {
      const edge = edges[i];
      const srcIdx = nodeIndexById.get(edge.sourceId);
      const dstIdx = nodeIndexById.get(edge.targetId);
      if (srcIdx === undefined || dstIdx === undefined) {
        continue;
      }

      // Adjacency maps (for caller/callee highlighting and inspector pills)
      if (edge.sourceId !== edge.targetId) {
        let callees = calleeSetById.get(edge.sourceId);
        if (!callees) {
          callees = new Set<string>();
          calleeSetById.set(edge.sourceId, callees);
        }
        callees.add(edge.targetId);

        let callers = callerSetById.get(edge.targetId);
        if (!callers) {
          callers = new Set<string>();
          callerSetById.set(edge.targetId, callers);
        }
        callers.add(edge.sourceId);
      }

      const src = nodeByIndex[srcIdx];
      const dst = nodeByIndex[dstIdx];
      const srcH = Math.max(src.size.h, 0.45);
      const dstH = Math.max(dst.size.h, 0.45);

      if (edge.kind === 'call') {
        const p0x = src.pos.x;
        const p0y = src.pos.y + srcH + 0.08;
        const p0z = src.pos.z;

        const p2x = dst.pos.x;
        const p2y = dst.pos.y + dstH + 0.08;
        const p2z = dst.pos.z;

        const dx = p2x - p0x;
        const dz = p2z - p0z;
        const horizDist = Math.hypot(dx, dz);

        let p1x = (p0x + p2x) * 0.5;
        let p1z = (p0z + p2z) * 0.5;
        let arcLift = Math.min(Math.max(horizDist * 0.24, 2.2), 18.0);

        if (edge.sourceId === edge.targetId) {
          // Self-recursive loop rises crisply above the monolith crown
          const loopOff = Math.max(src.size.w, 1.2) * 0.9;
          p1x += loopOff;
          p1z += loopOff;
          arcLift = 3.8;
        }

        const p1y = Math.max(p0y, p2y) + arcLift;

        edgeCurveById.set(edge.id, {
          edgeId: edge.id,
          sourceId: edge.sourceId,
          targetId: edge.targetId,
          kind: edge.kind,
          p0x,
          p0y,
          p0z,
          p1x,
          p1y,
          p1z,
          p2x,
          p2y,
          p2z,
        });

        let prevX = p0x;
        let prevY = p0y;
        let prevZ = p0z;
        for (let s = 1; s <= arcSegments; s++) {
          const t = s / arcSegments;
          const inv = 1 - t;
          const nx = inv * inv * p0x + 2 * inv * t * p1x + t * t * p2x;
          const ny = inv * inv * p0y + 2 * inv * t * p1y + t * t * p2y;
          const nz = inv * inv * p0z + 2 * inv * t * p1z + t * t * p2z;
          callLineVerts.push(prevX, prevY, prevZ, nx, ny, nz);
          prevX = nx;
          prevY = ny;
          prevZ = nz;
        }
      } else {
        // Low-elevation Manhattan / PCB bus trace for import & implements edges
        const busY = edge.kind === 'implements' ? 0.34 : 0.22;
        const x0 = src.pos.x;
        const z0 = src.pos.z;
        const x2 = dst.pos.x;
        const z2 = dst.pos.z;

        // Deterministic chamfered Manhattan elbow
        const midX = (x0 + x2) * 0.5;
        importLineVerts.push(
          x0, busY, z0, midX, busY, z0,
          midX, busY, z0, midX, busY, z2,
          midX, busY, z2, x2, busY, z2,
        );

        // Also register low-arc curve so if an import/implements edge ever pulses, PulseEngine can animate it
        edgeCurveById.set(edge.id, {
          edgeId: edge.id,
          sourceId: edge.sourceId,
          targetId: edge.targetId,
          kind: edge.kind,
          p0x: x0,
          p0y: busY + 0.1,
          p0z: z0,
          p1x: midX,
          p1y: busY + 0.8,
          p1z: (z0 + z2) * 0.5,
          p2x: x2,
          p2y: busY + 0.1,
          p2z: z2,
        });
      }
    }

    let callConduits: THREE.LineSegments | null = null;
    let callConduitMaterial: THREE.ShaderMaterial | null = null;
    if (callLineVerts.length > 0) {
      const geo = new THREE.BufferGeometry();
      geo.setAttribute('position', new THREE.Float32BufferAttribute(callLineVerts, 3));
      callConduitMaterial = createConduitMaterial(PALETTE.coldInk, 0.26);
      callConduitMaterial.uniforms.uFogNear.value = fogNear;
      callConduitMaterial.uniforms.uFogFar.value = fogFar;
      callConduits = new THREE.LineSegments(geo, callConduitMaterial);
      callConduits.name = 'CallConduits';
      callConduits.frustumCulled = false;
      this.dynamicGroup.add(callConduits);
      this.disposables.push(geo, callConduitMaterial);
    }

    let importConduits: THREE.LineSegments | null = null;
    let importConduitMaterial: THREE.ShaderMaterial | null = null;
    if (importLineVerts.length > 0) {
      const geo = new THREE.BufferGeometry();
      geo.setAttribute('position', new THREE.Float32BufferAttribute(importLineVerts, 3));
      importConduitMaterial = createConduitMaterial(PALETTE.pcbTrace, 0.45);
      importConduitMaterial.uniforms.uFogNear.value = fogNear;
      importConduitMaterial.uniforms.uFogFar.value = fogFar;
      importConduits = new THREE.LineSegments(geo, importConduitMaterial);
      importConduits.name = 'ImportConduits';
      importConduits.frustumCulled = false;
      this.dynamicGroup.add(importConduits);
      this.disposables.push(geo, importConduitMaterial);
    }

    const callersById = new Map<string, string[]>();
    for (const [id, set] of callerSetById) {
      callersById.set(id, Array.from(set));
    }
    const calleesById = new Map<string, string[]>();
    for (const [id, set] of calleeSetById) {
      calleesById.set(id, Array.from(set));
    }

    return {
      callConduits,
      callConduitMaterial,
      importConduits,
      importConduitMaterial,
      edgeCurveById,
      callersById,
      calleesById,
    };
  }

  private clearDynamic(): void {
    while (this.dynamicGroup.children.length > 0) {
      this.dynamicGroup.remove(this.dynamicGroup.children[0]);
    }
    for (const item of this.disposables) {
      item.dispose();
    }
    this.disposables = [];
    this.currentCity = null;
  }
}
