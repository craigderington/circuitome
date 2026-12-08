import * as THREE from 'three';
import { OrbitControls } from 'three/examples/jsm/controls/OrbitControls.js';
import type { SymbolNode } from '../types/graph';
import type { CityBounds } from './CityBuilder';

export interface CameraBookmark {
  position: THREE.Vector3;
  target: THREE.Vector3;
}

interface CameraTransition {
  active: boolean;
  elapsed: number;
  duration: number;
  startPos: THREE.Vector3;
  ctrlPos1: THREE.Vector3;
  ctrlPos2: THREE.Vector3;
  endPos: THREE.Vector3;
  startTarget: THREE.Vector3;
  endTarget: THREE.Vector3;
}

function isEditableTarget(el: EventTarget | null): boolean {
  if (!(el instanceof HTMLElement)) {
    return false;
  }
  const tag = el.tagName;
  return tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT' || el.isContentEditable;
}

function easeInOutCubic(t: number): number {
  return t < 0.5 ? 4 * t * t * t : 1 - Math.pow(-2 * t + 2, 3) / 2;
}

export class CameraRig {
  public readonly camera: THREE.PerspectiveCamera;
  public readonly controls: OrbitControls;

  private readonly keys = new Set<string>();
  private readonly bookmarks = new Map<number, CameraBookmark>();
  private readonly onBookmarkNotice?: (message: string) => void;

  // Scratch vectors to ensure zero per-frame allocations
  private readonly forwardVec = new THREE.Vector3();
  private readonly rightVec = new THREE.Vector3();
  private readonly moveVec = new THREE.Vector3();
  private readonly upAxis = new THREE.Vector3(0, 1, 0);

  private readonly transition: CameraTransition = {
    active: false,
    elapsed: 0,
    duration: 0.85,
    startPos: new THREE.Vector3(),
    ctrlPos1: new THREE.Vector3(),
    ctrlPos2: new THREE.Vector3(),
    endPos: new THREE.Vector3(),
    startTarget: new THREE.Vector3(),
    endTarget: new THREE.Vector3(),
  };

  private readonly handleKeyDownBound: (e: KeyboardEvent) => void;
  private readonly handleKeyUpBound: (e: KeyboardEvent) => void;
  private readonly handleBlurBound: () => void;
  private readonly handleControlStartBound: () => void;

  constructor(
    domElement: HTMLElement,
    aspect: number,
    onBookmarkNotice?: (message: string) => void,
  ) {
    this.onBookmarkNotice = onBookmarkNotice;

    this.camera = new THREE.PerspectiveCamera(46, aspect, 0.2, 2400);
    this.camera.position.set(42, 34, 48);

    this.controls = new OrbitControls(this.camera, domElement);
    this.controls.enableDamping = true;
    this.controls.dampingFactor = 0.08;
    this.controls.rotateSpeed = 0.72;
    this.controls.panSpeed = 0.85;
    this.controls.zoomSpeed = 1.05;
    this.controls.maxPolarAngle = Math.PI * 0.482;
    this.controls.minDistance = 2.5;
    this.controls.maxDistance = 800;
    this.controls.target.set(0, 2, 0);
    this.controls.update();

    this.handleControlStartBound = () => {
      this.transition.active = false;
    };
    this.controls.addEventListener('start', this.handleControlStartBound);

    this.handleKeyDownBound = (e: KeyboardEvent) => this.onKeyDown(e);
    this.handleKeyUpBound = (e: KeyboardEvent) => this.onKeyUp(e);
    this.handleBlurBound = () => this.keys.clear();

    window.addEventListener('keydown', this.handleKeyDownBound);
    window.addEventListener('keyup', this.handleKeyUpBound);
    window.addEventListener('blur', this.handleBlurBound);
  }

  public setAspect(aspect: number): void {
    this.camera.aspect = aspect;
    this.camera.updateProjectionMatrix();
  }

  public frameCity(bounds: CityBounds, instant = false): void {
    const r = Math.max(bounds.radius, 18);
    const fovRad = THREE.MathUtils.degToRad(this.camera.fov);
    const dist = Math.max((r / Math.sin(fovRad * 0.5)) * 0.92, 28);

    // Hero 3/4 nocturnal vantage point
    const azimuth = THREE.MathUtils.degToRad(38);
    const elevation = THREE.MathUtils.degToRad(33);

    const horiz = dist * Math.cos(elevation);
    const targetPos = new THREE.Vector3(
      bounds.center.x + horiz * Math.sin(azimuth),
      Math.max(bounds.center.y + dist * Math.sin(elevation), 12),
      bounds.center.z + horiz * Math.cos(azimuth),
    );
    const targetLook = new THREE.Vector3(
      bounds.center.x,
      Math.max(bounds.box.min.y + bounds.size.y * 0.18, 1.0),
      bounds.center.z,
    );

    this.controls.maxDistance = Math.max(dist * 3.8, 500);

    // Seed bookmark 1 as default city overview
    this.bookmarks.set(1, {
      position: targetPos.clone(),
      target: targetLook.clone(),
    });

    if (instant) {
      this.transition.active = false;
      this.camera.position.copy(targetPos);
      this.controls.target.copy(targetLook);
      this.controls.update();
    } else {
      this.startTransition(targetPos, targetLook, 0.95);
    }
  }

  public flyToNode(node: SymbolNode): void {
    const w = Math.max(node.size.w, 1.0);
    const h = Math.max(node.size.h, 1.0);
    const d = Math.max(node.size.d, 1.0);

    const targetLook = new THREE.Vector3(node.pos.x, node.pos.y + h * 0.58, node.pos.z);

    // Approach from current camera horizontal direction so orbit feels natural and disorientation-free
    const dirX = this.camera.position.x - targetLook.x;
    const dirZ = this.camera.position.z - targetLook.z;
    const horizLen = Math.hypot(dirX, dirZ);
    const ux = horizLen > 0.1 ? dirX / horizLen : 0.65;
    const uz = horizLen > 0.1 ? dirZ / horizLen : 0.76;

    const standOff = Math.max(Math.max(w, d) * 3.8 + h * 1.45, 11.5);
    const endPos = new THREE.Vector3(
      targetLook.x + ux * standOff,
      Math.max(targetLook.y + h * 0.65 + standOff * 0.52, 6.5),
      targetLook.z + uz * standOff,
    );

    this.startTransition(endPos, targetLook, 0.85);
  }

  public saveBookmark(slot: number): void {
    if (slot < 1 || slot > 5) {
      return;
    }
    this.bookmarks.set(slot, {
      position: this.camera.position.clone(),
      target: this.controls.target.clone(),
    });
    this.onBookmarkNotice?.(`CAM BOOKMARK ${slot} SAVED`);
  }

  public recallBookmark(slot: number): boolean {
    const bm = this.bookmarks.get(slot);
    if (!bm) {
      this.onBookmarkNotice?.(`BOOKMARK ${slot} EMPTY (SHIFT+${slot} TO SAVE)`);
      return false;
    }
    this.startTransition(bm.position, bm.target, 0.8);
    this.onBookmarkNotice?.(`CAM BOOKMARK ${slot}`);
    return true;
  }

  public update(dt: number): void {
    const clampedDt = Math.min(Math.max(dt, 0), 0.1);

    if (this.transition.active) {
      this.transition.elapsed += clampedDt;
      const rawT = Math.min(this.transition.elapsed / this.transition.duration, 1.0);
      const t = easeInOutCubic(rawT);
      const inv = 1 - t;

      // Cubic Bezier camera trajectory for smooth elevated glide over monoliths
      const b0 = inv * inv * inv;
      const b1 = 3 * inv * inv * t;
      const b2 = 3 * inv * t * t;
      const b3 = t * t * t;

      this.camera.position.set(
        b0 * this.transition.startPos.x +
          b1 * this.transition.ctrlPos1.x +
          b2 * this.transition.ctrlPos2.x +
          b3 * this.transition.endPos.x,
        b0 * this.transition.startPos.y +
          b1 * this.transition.ctrlPos1.y +
          b2 * this.transition.ctrlPos2.y +
          b3 * this.transition.endPos.y,
        b0 * this.transition.startPos.z +
          b1 * this.transition.ctrlPos1.z +
          b2 * this.transition.ctrlPos2.z +
          b3 * this.transition.endPos.z,
      );

      this.controls.target.lerpVectors(this.transition.startTarget, this.transition.endTarget, t);

      if (rawT >= 1.0) {
        this.transition.active = false;
      }
    } else if (this.keys.size > 0) {
      this.applyFlyMovement(clampedDt);
    }

    this.controls.update();
  }

  public dispose(): void {
    this.controls.removeEventListener('start', this.handleControlStartBound);
    window.removeEventListener('keydown', this.handleKeyDownBound);
    window.removeEventListener('keyup', this.handleKeyUpBound);
    window.removeEventListener('blur', this.handleBlurBound);
    this.controls.dispose();
  }

  private startTransition(endPos: THREE.Vector3, endTarget: THREE.Vector3, duration: number): void {
    this.transition.active = true;
    this.transition.elapsed = 0;
    this.transition.duration = duration;
    this.transition.startPos.copy(this.camera.position);
    this.transition.endPos.copy(endPos);
    this.transition.startTarget.copy(this.controls.target);
    this.transition.endTarget.copy(endTarget);

    const travelDist = this.transition.startPos.distanceTo(endPos);
    const arcLift = Math.min(travelDist * 0.16, 22);

    this.transition.ctrlPos1
      .lerpVectors(this.transition.startPos, endPos, 0.33)
      .setY(Math.max(this.transition.startPos.y, endPos.y) + arcLift);
    this.transition.ctrlPos2
      .lerpVectors(this.transition.startPos, endPos, 0.66)
      .setY(Math.max(this.transition.startPos.y, endPos.y) + arcLift * 0.55);
  }

  private applyFlyMovement(dt: number): void {
    this.moveVec.set(0, 0, 0);

    // Camera horizontal forward & right basis vectors
    this.camera.getWorldDirection(this.forwardVec);
    this.forwardVec.y = 0;
    if (this.forwardVec.lengthSq() < 0.0001) {
      this.forwardVec.set(0, 0, -1);
    } else {
      this.forwardVec.normalize();
    }
    this.rightVec.crossVectors(this.forwardVec, this.upAxis).normalize();

    if (this.keys.has('KeyW')) this.moveVec.add(this.forwardVec);
    if (this.keys.has('KeyS')) this.moveVec.sub(this.forwardVec);
    if (this.keys.has('KeyD')) this.moveVec.add(this.rightVec);
    if (this.keys.has('KeyA')) this.moveVec.sub(this.rightVec);
    if (this.keys.has('KeyE')) this.moveVec.y += 0.85;
    if (this.keys.has('KeyQ')) this.moveVec.y -= 0.85;

    if (this.moveVec.lengthSq() === 0) {
      return;
    }

    this.moveVec.normalize();
    const altScale = Math.max(this.camera.position.y * 0.95, 14);
    const speed = Math.min(altScale, 160) * dt;
    this.moveVec.multiplyScalar(speed);

    // Prevent dipping below the PCB floor
    if (this.camera.position.y + this.moveVec.y < 1.2) {
      this.moveVec.y = Math.max(0, 1.2 - this.camera.position.y);
    }

    this.camera.position.add(this.moveVec);
    this.controls.target.add(this.moveVec);
  }

  private onKeyDown(e: KeyboardEvent): void {
    if (isEditableTarget(e.target) || e.ctrlKey || e.metaKey || e.altKey) {
      return;
    }

    // Camera bookmarks 1..5 (Shift+1..5 saves, 1..5 recalls)
    if (
      e.code === 'Digit1' ||
      e.code === 'Digit2' ||
      e.code === 'Digit3' ||
      e.code === 'Digit4' ||
      e.code === 'Digit5'
    ) {
      const slot = Number(e.code.charAt(5));
      if (e.shiftKey) {
        e.preventDefault();
        this.saveBookmark(slot);
      } else {
        e.preventDefault();
        this.recallBookmark(slot);
      }
      return;
    }

    if (
      e.code === 'KeyW' ||
      e.code === 'KeyA' ||
      e.code === 'KeyS' ||
      e.code === 'KeyD' ||
      e.code === 'KeyQ' ||
      e.code === 'KeyE'
    ) {
      this.transition.active = false;
      this.keys.add(e.code);
    }
  }

  private onKeyUp(e: KeyboardEvent): void {
    this.keys.delete(e.code);
  }
}
