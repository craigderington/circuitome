import * as THREE from 'three';
import { SCHEMA_VERSION } from './types/graph';

const container = document.getElementById('app');
const statusEl = document.getElementById('hud-status');

if (statusEl) {
  statusEl.textContent = `CARTOGRAPH // SCHEMA ${SCHEMA_VERSION} // WEBGL2 READY`;
}

if (container) {
  const scene = new THREE.Scene();
  scene.background = new THREE.Color(0x07090f);

  const camera = new THREE.PerspectiveCamera(
    50,
    window.innerWidth / window.innerHeight,
    0.1,
    1000,
  );
  camera.position.set(16, 14, 18);
  camera.lookAt(0, 2, 0);

  const renderer = new THREE.WebGLRenderer({ antialias: true });
  renderer.setPixelRatio(Math.min(window.devicePixelRatio, 2));
  renderer.setSize(window.innerWidth, window.innerHeight);
  container.appendChild(renderer.domElement);

  const grid = new THREE.GridHelper(48, 24, 0x1d2942, 0x101624);
  scene.add(grid);

  const boxGeo = new THREE.BoxGeometry(2.4, 6, 2.4);
  const boxMat = new THREE.MeshBasicMaterial({ color: 0x2a3b5c });
  const monolith = new THREE.Mesh(boxGeo, boxMat);
  monolith.position.y = 3;
  scene.add(monolith);

  const edgesGeo = new THREE.EdgesGeometry(boxGeo);
  const edgesMat = new THREE.LineBasicMaterial({ color: 0x00f0ff });
  const contour = new THREE.LineSegments(edgesGeo, edgesMat);
  monolith.add(contour);

  window.addEventListener('resize', () => {
    camera.aspect = window.innerWidth / window.innerHeight;
    camera.updateProjectionMatrix();
    renderer.setSize(window.innerWidth, window.innerHeight);
  });

  const animate = (t: number) => {
    monolith.rotation.y = t * 0.00035;
    renderer.render(scene, camera);
    requestAnimationFrame(animate);
  };
  requestAnimationFrame(animate);
}
