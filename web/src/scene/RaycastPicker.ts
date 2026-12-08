import * as THREE from 'three';
import type { SymbolNode } from '../types/graph';
import type { BuiltCity } from './CityBuilder';

export interface HoverHit {
  node: SymbolNode;
  clientX: number;
  clientY: number;
}

export interface RaycastPickerHandlers {
  onHover: (hit: HoverHit | null) => void;
  onSelect: (node: SymbolNode | null) => void;
}

const DRAG_THRESHOLD_PX = 5;
const HOVER_THROTTLE_MS = 32;

export class RaycastPicker {
  private readonly domElement: HTMLElement;
  private readonly camera: THREE.Camera;
  private readonly handlers: RaycastPickerHandlers;

  private readonly raycaster = new THREE.Raycaster();
  private readonly pointerNdc = new THREE.Vector2();

  private city: BuiltCity | null = null;
  private isPointerDown = false;
  private downX = 0;
  private downY = 0;
  private lastHoverAt = 0;
  private lastHoveredId: string | null = null;

  private readonly handleDownBound: (e: PointerEvent) => void;
  private readonly handleMoveBound: (e: PointerEvent) => void;
  private readonly handleUpBound: (e: PointerEvent) => void;
  private readonly handleLeaveBound: () => void;

  constructor(domElement: HTMLElement, camera: THREE.Camera, handlers: RaycastPickerHandlers) {
    this.domElement = domElement;
    this.camera = camera;
    this.handlers = handlers;

    this.handleDownBound = (e: PointerEvent) => this.onPointerDown(e);
    this.handleMoveBound = (e: PointerEvent) => this.onPointerMove(e);
    this.handleUpBound = (e: PointerEvent) => this.onPointerUp(e);
    this.handleLeaveBound = () => this.onPointerLeave();

    this.domElement.addEventListener('pointerdown', this.handleDownBound);
    this.domElement.addEventListener('pointermove', this.handleMoveBound);
    this.domElement.addEventListener('pointerup', this.handleUpBound);
    this.domElement.addEventListener('pointerleave', this.handleLeaveBound);
  }

  public setCity(city: BuiltCity | null): void {
    this.city = city;
    if (this.lastHoveredId !== null) {
      this.lastHoveredId = null;
      this.handlers.onHover(null);
    }
  }

  public dispose(): void {
    this.domElement.removeEventListener('pointerdown', this.handleDownBound);
    this.domElement.removeEventListener('pointermove', this.handleMoveBound);
    this.domElement.removeEventListener('pointerup', this.handleUpBound);
    this.domElement.removeEventListener('pointerleave', this.handleLeaveBound);
  }

  private pickNodeAt(clientX: number, clientY: number): SymbolNode | null {
    if (!this.city || !this.city.buildingMesh) {
      return null;
    }

    const rect = this.domElement.getBoundingClientRect();
    if (rect.width <= 0 || rect.height <= 0) {
      return null;
    }

    this.pointerNdc.x = ((clientX - rect.left) / rect.width) * 2 - 1;
    this.pointerNdc.y = -((clientY - rect.top) / rect.height) * 2 + 1;

    this.raycaster.setFromCamera(this.pointerNdc, this.camera);
    const hits = this.raycaster.intersectObject(this.city.buildingMesh, false);
    if (hits.length === 0) {
      return null;
    }

    const instId = hits[0].instanceId;
    if (instId === undefined || instId < 0 || instId >= this.city.nodeByIndex.length) {
      return null;
    }

    return this.city.nodeByIndex[instId];
  }

  private onPointerDown(e: PointerEvent): void {
    if (e.button !== 0) {
      return;
    }
    this.isPointerDown = true;
    this.downX = e.clientX;
    this.downY = e.clientY;
  }

  private onPointerMove(e: PointerEvent): void {
    // Skip raycasting while orbiting/panning to preserve buttery 60 FPS drag
    if (this.isPointerDown) {
      const dist = Math.hypot(e.clientX - this.downX, e.clientY - this.downY);
      if (dist >= DRAG_THRESHOLD_PX && this.lastHoveredId !== null) {
        this.lastHoveredId = null;
        this.domElement.style.cursor = 'grabbing';
        this.handlers.onHover(null);
      }
      return;
    }

    const now = performance.now();
    if (now - this.lastHoverAt < HOVER_THROTTLE_MS) {
      return;
    }
    this.lastHoverAt = now;

    const node = this.pickNodeAt(e.clientX, e.clientY);
    if (node) {
      this.lastHoveredId = node.id;
      this.domElement.style.cursor = 'pointer';
      this.handlers.onHover({
        node,
        clientX: e.clientX,
        clientY: e.clientY,
      });
    } else {
      if (this.lastHoveredId !== null) {
        this.lastHoveredId = null;
        this.handlers.onHover(null);
      }
      this.domElement.style.cursor = 'grab';
    }
  }

  private onPointerUp(e: PointerEvent): void {
    if (e.button !== 0 || !this.isPointerDown) {
      return;
    }
    this.isPointerDown = false;
    this.domElement.style.cursor = 'grab';

    const dist = Math.hypot(e.clientX - this.downX, e.clientY - this.downY);
    if (dist >= DRAG_THRESHOLD_PX) {
      return;
    }

    const node = this.pickNodeAt(e.clientX, e.clientY);
    this.handlers.onSelect(node);
  }

  private onPointerLeave(): void {
    this.isPointerDown = false;
    if (this.lastHoveredId !== null) {
      this.lastHoveredId = null;
      this.handlers.onHover(null);
    }
  }
}
