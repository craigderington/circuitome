import * as THREE from 'three';

export const PALETTE = {
  voidObsidian: 0x07090f,
  slatePcb: 0x101624,
  pcbTrace: 0x1d2942,
  coldFill: 0x2a3b5c,
  coldInk: 0x4b6a9b,
  acidCyan: 0x00f0ff,
  oxidizedAmber: 0xf5a623,
  incandescentOrange: 0xff5e1a,
  signalCrimson: 0xff2e63,
} as const;

export const FOG_COLOR = new THREE.Color(PALETTE.voidObsidian);

const MONOLITH_VERTEX_SHADER = /* glsl */ `
  attribute float aHeat;
  attribute float aActivity;
  attribute float aError;
  attribute float aSelected;
  attribute float aHighlight;
  attribute float aKind;

  varying vec2 vUv;
  varying vec3 vNormalW;
  varying vec3 vLocalNormal;
  varying vec3 vWorldPos;
  varying vec3 vScale;
  varying float vHeat;
  varying float vActivity;
  varying float vError;
  varying float vSelected;
  varying float vHighlight;
  varying float vKind;
  varying float vViewDist;

  void main() {
    vUv = uv;
    vLocalNormal = normal;
    vHeat = aHeat;
    vActivity = aActivity;
    vError = aError;
    vSelected = aSelected;
    vHighlight = aHighlight;
    vKind = aKind;

    // Extract per-instance box dimensions from instanceMatrix basis vectors
    vec3 col0 = vec3(instanceMatrix[0][0], instanceMatrix[0][1], instanceMatrix[0][2]);
    vec3 col1 = vec3(instanceMatrix[1][0], instanceMatrix[1][1], instanceMatrix[1][2]);
    vec3 col2 = vec3(instanceMatrix[2][0], instanceMatrix[2][1], instanceMatrix[2][2]);
    vec3 instScale = vec3(length(col0), length(col1), length(col2));
    vScale = instScale;

    vec4 worldPosition = modelMatrix * instanceMatrix * vec4(position, 1.0);
    vWorldPos = worldPosition.xyz;

    // Correct normal transformation under non-uniform instance scaling
    vec3 safeScale = max(instScale, vec3(0.0001));
    mat3 rotMat = mat3(col0 / safeScale.x, col1 / safeScale.y, col2 / safeScale.z);
    vNormalW = normalize(mat3(modelMatrix) * (rotMat * normal));

    vec4 mvPosition = viewMatrix * worldPosition;
    vViewDist = -mvPosition.z;
    gl_Position = projectionMatrix * mvPosition;
  }
`;

const MONOLITH_FRAGMENT_SHADER = /* glsl */ `
  uniform float uTime;
  uniform vec3 uFogColor;
  uniform float uFogNear;
  uniform float uFogFar;

  varying vec2 vUv;
  varying vec3 vNormalW;
  varying vec3 vLocalNormal;
  varying vec3 vWorldPos;
  varying vec3 vScale;
  varying float vHeat;
  varying float vActivity;
  varying float vError;
  varying float vSelected;
  varying float vHighlight;
  varying float vKind;
  varying float vViewDist;

  // Exact linear-space RGB equivalents of the Nocturnal Rotoscope palette (matches Three.js SRGBColorSpace + OutputPass)
  const vec3 COL_VOID     = vec3(0.00212, 0.00273, 0.00478); // #07090F
  const vec3 COL_SLATE    = vec3(0.00518, 0.00802, 0.01764); // #101624
  const vec3 COL_TRACE    = vec3(0.01229, 0.02217, 0.05448); // #1D2942
  const vec3 COL_COLD     = vec3(0.02315, 0.04374, 0.10702); // #2A3B5C
  const vec3 COL_INK      = vec3(0.07036, 0.14413, 0.32778); // #4B6A9B
  const vec3 COL_CYAN     = vec3(0.00000, 0.87137, 1.00000); // #00F0FF
  const vec3 COL_AMBER    = vec3(0.91309, 0.38133, 0.01681); // #F5A623
  const vec3 COL_ORANGE   = vec3(1.00000, 0.11193, 0.01033); // #FF5E1A
  const vec3 COL_CRIMSON  = vec3(1.00000, 0.02732, 0.12477); // #FF2E63

  void main() {
    vec3 N = normalize(vNormalW);
    vec3 V = normalize(cameraPosition - vWorldPos);
    float ndotv = max(dot(N, V), 0.0);
    float fresnel = pow(1.0 - ndotv, 2.35);

    // Determine physical width & height of the current box face for crisp world-consistent ink edges
    vec3 absLN = abs(vLocalNormal);
    vec2 faceDim;
    if (absLN.y > 0.5) {
      faceDim = vec2(vScale.x, vScale.z);
    } else if (absLN.x > 0.5) {
      faceDim = vec2(vScale.z, vScale.y);
    } else {
      faceDim = vec2(vScale.x, vScale.y);
    }

    vec2 distToEdge = min(vUv, 1.0 - vUv) * faceDim;
    float minEdgeDist = min(distToEdge.x, distToEdge.y);

    // Distance-compensated crisp rotoscope ink contour
    float pxWidth = max(fwidth(minEdgeDist), 0.015);
    float contourWidth = clamp(0.055 + vViewDist * 0.0008, 0.05, 0.16);
    float edgeMask = 1.0 - smoothstep(contourWidth - pxWidth, contourWidth + pxWidth, minEdgeDist);

    // Subtle inset secondary drafting hairline on top cap & wide facades
    float innerDist = abs(minEdgeDist - (contourWidth * 2.8));
    float innerLine = (1.0 - smoothstep(0.0, pxWidth * 1.4, innerDist)) * step(0.9, min(faceDim.x, faceDim.y));

    // Directional nocturnal key + cool fill shading
    vec3 keyDir = normalize(vec3(0.45, 0.82, 0.35));
    float diff = max(dot(N, keyDir), 0.0);
    float isTop = step(0.5, vLocalNormal.y);

    // Architectural height gradient (darker near PCB base, crisper toward crown)
    float heightFrac = clamp(vUv.y, 0.0, 1.0);
    float baseShade = mix(0.62, 1.05, isTop > 0.5 ? 1.0 : heightFrac);

    // Subtle symbol-kind tint modulation (struct/interface slightly cooler blueprint steel)
    vec3 coldBase = COL_COLD;
    if (vKind > 1.5 && vKind < 2.5) {
      // struct: slightly deeper steel blue
      coldBase = mix(COL_COLD, vec3(0.018, 0.052, 0.145), 0.45);
    } else if (vKind > 2.5 && vKind < 3.5) {
      // interface: crisp slate-cyan blueprint tint
      coldBase = mix(COL_COLD, vec3(0.020, 0.075, 0.165), 0.55);
    } else if (vKind > 3.5) {
      // file: grounded slate
      coldBase = mix(COL_SLATE, COL_COLD, 0.55);
    }

    vec3 bodyColor = coldBase * (0.42 + 0.52 * diff) * baseShade;

    // Horizontal PCB / floor scanline strata on vertical walls
    float strata = 0.0;
    if (isTop < 0.5) {
      float floorPhase = fract(vWorldPos.y * 0.85);
      float floorFw = max(fwidth(vWorldPos.y * 0.85), 0.02);
      float floorLine = 1.0 - smoothstep(0.04, 0.04 + floorFw * 1.6, abs(floorPhase - 0.5));
      // Vertical circuit rib on wider walls
      float ribPhase = fract((absLN.x > 0.5 ? vWorldPos.z : vWorldPos.x) * 0.65);
      float ribLine = 1.0 - smoothstep(0.02, 0.05, abs(ribPhase - 0.5));
      strata = floorLine * 0.22 + ribLine * 0.06;
      bodyColor += COL_TRACE * strata;
    } else {
      // Top cap microchip pad inner ring
      bodyColor = mix(bodyColor, COL_SLATE * 1.45, 0.35);
      bodyColor += COL_INK * innerLine * 0.28;
    }

    // Smooth thermal & activity color ramp
    float heat = clamp(vHeat, 0.0, 1.0);
    float activity = clamp(vActivity, 0.0, 1.0);
    float err = clamp(vError, 0.0, 1.0);

    vec3 thermalColor = COL_COLD;
    if (heat < 0.35) {
      thermalColor = mix(COL_COLD, COL_CYAN, smoothstep(0.0, 0.35, heat));
    } else if (heat < 0.72) {
      thermalColor = mix(COL_CYAN, COL_AMBER, smoothstep(0.35, 0.72, heat));
    } else {
      thermalColor = mix(COL_AMBER, COL_ORANGE, smoothstep(0.72, 1.0, heat));
    }

    // Infuse body with activity (acid cyan pulse) and CPU heat (amber -> incandescent orange)
    bodyColor = mix(bodyColor, COL_CYAN * 0.65, activity * 0.42);
    bodyColor = mix(bodyColor, thermalColor * (0.78 + 0.55 * heat), heat * 0.78);

    // Illuminated strata veins when active or hot
    if (isTop < 0.5) {
      float pulseWave = 0.5 + 0.5 * sin(vWorldPos.y * 2.4 - uTime * 5.0);
      vec3 veinCol = mix(COL_CYAN, thermalColor, smoothstep(0.25, 0.85, heat));
      bodyColor += veinCol * strata * (activity * 1.35 + heat * 1.6) * (0.65 + 0.35 * pulseWave);
    }

    // Inked rotoscope contour & Fresnel rim color
    vec3 inkColor = COL_INK;
    inkColor = mix(inkColor, COL_CYAN, clamp(activity * 0.95 + smoothstep(0.05, 0.4, heat) * 0.5, 0.0, 1.0));
    inkColor = mix(inkColor, thermalColor * 1.35, smoothstep(0.35, 0.95, heat));

    // Error / Panic chromatic fracture pulse
    if (err > 0.01) {
      float fractureBand = step(0.68, fract(vWorldPos.y * 1.6 + sin(vWorldPos.x * 3.1 + uTime * 9.0) * 0.25 + uTime * 2.2));
      float strobe = 0.7 + 0.3 * sin(uTime * 14.0 + vWorldPos.x);
      bodyColor = mix(bodyColor, COL_CRIMSON * (0.85 + 0.45 * fractureBand), err * 0.75 * strobe);
      inkColor = mix(inkColor, COL_CRIMSON * 1.6, clamp(err * 1.15, 0.0, 1.0));
    }

    // Highlight states: 1 = caller (Acid Cyan), 2 = callee (Oxidized Amber), -1 = dimmed
    bool isDimmed = vHighlight < -0.5;
    bool isCaller = vHighlight > 0.5 && vHighlight < 1.5;
    bool isCallee = vHighlight >= 1.5;

    if (isCaller) {
      bodyColor = mix(bodyColor, COL_CYAN * 0.65, 0.45);
      inkColor = COL_CYAN * 1.5;
    } else if (isCallee) {
      bodyColor = mix(bodyColor, COL_AMBER * 0.70, 0.48);
      inkColor = COL_AMBER * 1.45;
    }

    // Selected monolith beacon
    if (vSelected > 0.5) {
      float selPulse = 0.82 + 0.18 * sin(uTime * 5.2);
      bodyColor = mix(bodyColor, COL_CYAN * 0.75, 0.38);
      inkColor = COL_CYAN * (1.75 * selPulse);
    }

    // Top-cap glow when hot, active, highlighted, or selected
    float capPower = max(max(heat * 1.15, activity * 0.7), max(vSelected * 1.15, err * 1.2));
    if (isTop > 0.5 && capPower > 0.05) {
      vec3 capCol = vSelected > 0.5
        ? COL_CYAN
        : (err > 0.2 ? COL_CRIMSON : (heat > 0.35 ? thermalColor : COL_CYAN));
      float capInset = smoothstep(0.08, 0.28, minEdgeDist);
      bodyColor += capCol * capPower * (0.45 + 0.45 * innerLine + 0.22 * capInset);
    }

    // Compose rotoscope fill + inked edge + Fresnel rim
    vec3 finalColor = mix(bodyColor, inkColor, edgeMask);
    finalColor += inkColor * fresnel * (0.38 + 0.45 * max(heat, max(activity, vSelected)));

    // Apply dimming cleanly (hot-path isolation or non-neighbor dimming)
    if (isDimmed && vSelected < 0.5) {
      finalColor = mix(COL_SLATE * 0.65, finalColor * 0.24, 0.45);
    }

    // Exponential-feeling smooth horizon fog into Void Obsidian
    float fogFactor = smoothstep(uFogNear, uFogFar, vViewDist);
    finalColor = mix(finalColor, uFogColor, fogFactor);

    gl_FragColor = vec4(finalColor, 1.0);
  }
`;

export function createMonolithMaterial(): THREE.ShaderMaterial {
  return new THREE.ShaderMaterial({
    uniforms: {
      uTime: { value: 0 },
      uFogColor: { value: FOG_COLOR.clone() },
      uFogNear: { value: 120 },
      uFogFar: { value: 420 },
    },
    vertexShader: MONOLITH_VERTEX_SHADER,
    fragmentShader: MONOLITH_FRAGMENT_SHADER,
    toneMapped: true,
  });
}

const PULSE_VERTEX_SHADER = /* glsl */ `
  uniform float uTime;
  uniform float uPixelRatio;

  attribute vec3 aP0;
  attribute vec3 aP1;
  attribute vec3 aP2;
  // x: startTime, y: duration, z: intensity, w: kind (0=normal, 1=alloc, 2=error)
  attribute vec4 aParams;
  // x: trailLag (0.0 for head, >0 for trailing sparks), y: sizeScale
  attribute vec2 aTrail;

  varying float vAlpha;
  varying float vKind;
  varying float vTrailFactor;

  void main() {
    float duration = aParams.y;
    float elapsed = uTime - aParams.x;
    float t = (duration > 0.0001) ? ((elapsed / duration) - aTrail.x) : -1.0;

    if (t < 0.0 || t > 1.0 || aParams.z <= 0.001) {
      gl_Position = vec4(2.0, 2.0, 2.0, 1.0);
      gl_PointSize = 0.0;
      vAlpha = 0.0;
      vKind = 0.0;
      vTrailFactor = 0.0;
      return;
    }

    // Quadratic Bezier interpolation on GPU
    float inv = 1.0 - t;
    vec3 worldPos = (inv * inv) * aP0 + (2.0 * inv * t) * aP1 + (t * t) * aP2;

    vec4 mvPosition = viewMatrix * modelMatrix * vec4(worldPos, 1.0);
    gl_Position = projectionMatrix * mvPosition;

    // Fade gently at endpoints so sparks emerge from and land cleanly on monolith roofs
    float envelope = smoothstep(0.0, 0.08, t) * (1.0 - smoothstep(0.88, 1.0, t));
    float trailDim = 1.0 - clamp(aTrail.x * 6.5, 0.0, 0.72);
    vAlpha = envelope * clamp(aParams.z, 0.35, 1.4) * trailDim;
    vKind = aParams.w;
    vTrailFactor = trailDim;

    float dist = max(-mvPosition.z, 2.0);
    float baseSize = mix(11.0, 22.0, clamp(aParams.z, 0.0, 1.0)) * aTrail.y;
    gl_PointSize = clamp((baseSize * uPixelRatio * 24.0) / dist, 2.0, 38.0);
  }
`;

const PULSE_FRAGMENT_SHADER = /* glsl */ `
  varying float vAlpha;
  varying float vKind;
  varying float vTrailFactor;

  const vec3 COL_CYAN    = vec3(0.00000, 0.87137, 1.00000); // #00F0FF
  const vec3 COL_ALLOC   = vec3(0.91309, 0.38133, 0.01681); // #F5A623
  const vec3 COL_ORANGE  = vec3(1.00000, 0.11193, 0.01033); // #FF5E1A
  const vec3 COL_CRIMSON = vec3(1.00000, 0.02732, 0.12477); // #FF2E63

  void main() {
    if (vAlpha <= 0.005) discard;

    vec2 p = gl_PointCoord * 2.0 - 1.0;
    float r2 = dot(p, p);
    if (r2 > 1.0) discard;

    float core = exp(-r2 * 7.5);
    float halo = exp(-r2 * 2.2) * 0.65;

    vec3 col = COL_CYAN;
    if (vKind > 1.5) {
      col = COL_CRIMSON;
    } else if (vKind > 0.5) {
      col = mix(COL_ALLOC, COL_ORANGE, 0.35);
    }

    // White-hot plasma center with colored bloom halo
    vec3 finalCol = col * (halo + core * 1.45) + vec3(0.85, 0.96, 1.0) * core * 0.55 * vTrailFactor;
    float alpha = clamp((core + halo) * vAlpha, 0.0, 1.0);
    gl_FragColor = vec4(finalCol, alpha);
  }
`;

export function createPulseMaterial(pixelRatio: number): THREE.ShaderMaterial {
  return new THREE.ShaderMaterial({
    uniforms: {
      uTime: { value: 0 },
      uPixelRatio: { value: pixelRatio },
    },
    vertexShader: PULSE_VERTEX_SHADER,
    fragmentShader: PULSE_FRAGMENT_SHADER,
    transparent: true,
    depthWrite: false,
    blending: THREE.AdditiveBlending,
  });
}

const GROUND_VERTEX_SHADER = /* glsl */ `
  varying vec3 vWorldPos;
  varying float vViewDist;

  void main() {
    vec4 wp = modelMatrix * vec4(position, 1.0);
    vWorldPos = wp.xyz;
    vec4 mv = viewMatrix * wp;
    vViewDist = -mv.z;
    gl_Position = projectionMatrix * mv;
  }
`;

const GROUND_FRAGMENT_SHADER = /* glsl */ `
  uniform vec3 uCenter;
  uniform float uFadeRadius;
  uniform vec3 uFogColor;

  varying vec3 vWorldPos;
  varying float vViewDist;

  const vec3 COL_VOID  = vec3(0.00212, 0.00273, 0.00478); // #07090F
  const vec3 COL_SLATE = vec3(0.00518, 0.00802, 0.01764); // #101624
  const vec3 COL_TRACE = vec3(0.01229, 0.02217, 0.05448); // #1D2942
  const vec3 COL_INK   = vec3(0.07036, 0.14413, 0.32778); // #4B6A9B

  float gridLine(vec2 coord, float stepSize, float thickness) {
    vec2 scaled = coord / stepSize;
    vec2 grid = abs(fract(scaled - 0.5) - 0.5) / max(fwidth(scaled), vec2(0.0005));
    float line = min(grid.x, grid.y);
    return 1.0 - smoothstep(thickness * 0.5, thickness * 0.5 + 1.0, line);
  }

  void main() {
    vec2 xz = vWorldPos.xz;
    float distFromCenter = length(xz - uCenter.xz);
    float radialFade = 1.0 - smoothstep(uFadeRadius * 0.32, uFadeRadius, distFromCenter);
    float distFade = 1.0 - smoothstep(85.0, max(uFadeRadius * 1.15, 260.0), vViewDist);
    float vis = radialFade * distFade;

    float minorGrid = gridLine(xz, 4.0, 0.9);
    float majorGrid = gridLine(xz, 20.0, 1.25);

    // Tiny PCB solder via nodes at major 20-unit intersections
    vec2 cellMod = abs(fract(xz / 20.0 + 0.5) - 0.5) * 20.0;
    float viaDist = length(cellMod);
    float viaDot = 1.0 - smoothstep(0.16, 0.30, viaDist);

    vec3 base = mix(COL_VOID, COL_SLATE * 0.85, radialFade * 0.65);
    vec3 col = base;
    col = mix(col, COL_TRACE, minorGrid * 0.55 * vis);
    col = mix(col, mix(COL_TRACE, COL_INK, 0.42), majorGrid * 0.78 * vis);
    col = mix(col, COL_INK * 0.9, viaDot * 0.6 * vis);

    // Smooth blend into void horizon
    col = mix(uFogColor, col, clamp(vis + 0.08, 0.0, 1.0));
    gl_FragColor = vec4(col, 1.0);
  }
`;

export function createGroundMaterial(): THREE.ShaderMaterial {
  return new THREE.ShaderMaterial({
    uniforms: {
      uCenter: { value: new THREE.Vector3() },
      uFadeRadius: { value: 260 },
      uFogColor: { value: FOG_COLOR.clone() },
    },
    vertexShader: GROUND_VERTEX_SHADER,
    fragmentShader: GROUND_FRAGMENT_SHADER,
    depthWrite: true,
  });
}

const CONDUIT_VERTEX_SHADER = /* glsl */ `
  varying float vViewDist;
  varying float vElevation;

  void main() {
    vec4 wp = modelMatrix * vec4(position, 1.0);
    vElevation = wp.y;
    vec4 mv = viewMatrix * wp;
    vViewDist = -mv.z;
    gl_Position = projectionMatrix * mv;
  }
`;

const CONDUIT_FRAGMENT_SHADER = /* glsl */ `
  uniform vec3 uColor;
  uniform float uOpacity;
  uniform float uDimFactor;
  uniform float uFogNear;
  uniform float uFogFar;

  varying float vViewDist;
  varying float vElevation;

  void main() {
    float fog = 1.0 - smoothstep(uFogNear, uFogFar, vViewDist);
    float elevBoost = 0.85 + 0.25 * clamp(vElevation * 0.08, 0.0, 1.0);
    float alpha = uOpacity * uDimFactor * fog;
    if (alpha <= 0.005) discard;
    gl_FragColor = vec4(uColor * elevBoost, alpha);
  }
`;

export function createConduitMaterial(colorHex: number, opacity: number): THREE.ShaderMaterial {
  return new THREE.ShaderMaterial({
    uniforms: {
      uColor: { value: new THREE.Color(colorHex) },
      uOpacity: { value: opacity },
      uDimFactor: { value: 1.0 },
      uFogNear: { value: 110 },
      uFogFar: { value: 380 },
    },
    vertexShader: CONDUIT_VERTEX_SHADER,
    fragmentShader: CONDUIT_FRAGMENT_SHADER,
    transparent: true,
    depthWrite: false,
    blending: THREE.AdditiveBlending,
  });
}
