// A small WebGL2 mesh viewer. Z is up, and the default view is the same for every design; internal/mesh/render.go
// draws the thumbnails from the same angle, with the same light.

// parseMesh reads the format that internal/mesh describes.
export function parseMesh(buf) {
  const bad = () => Error('The 3D view of this version can’t be read.');
  if (buf.byteLength < 24) throw bad();
  const [nv, nt] = new Uint32Array(buf, 0, 2), [x, y, z, max] = new Float32Array(buf, 8, 4);
  if (buf.byteLength !== 24 + nt * 12 + nv * 6 || !(max > 0 && max < Infinity)) throw bad();
  const idx = new Uint32Array(buf, 24, nt * 3);
  for (let i = 0; i < idx.length; i++) if (idx[i] >= nv) throw bad();
  return {size: [x, y, z], max, idx, pos: new Uint16Array(buf, 24 + nt * 12, nv * 3)};
}

// slotsFor gives an empty hash table for n entries. Large designs have millions, for which a Map takes seconds.
const slotsFor = n => new Int32Array(1 << Math.ceil(Math.log2(n * 1.4 + 2)));
function hash(a, b) {
  let h = Math.imul(a, 0x9e3779b1) ^ Math.imul(b, 0x85ebca6b);
  h = Math.imul(h ^ h >>> 16, 0x45d9f3b);
  return h ^ h >>> 15;
}

// weld gives for each vertex the first one in the same place, as faces do not share vertices.
function weld(pos) {
  const n = pos.length / 3, same = new Uint32Array(n), slots = slotsFor(n), mask = slots.length - 1;
  for (let i = 0; i < n; i++) {
    const x = pos[3 * i], y = pos[3 * i + 1], z = pos[3 * i + 2];
    for (let h = hash(x << 16 | y, z) & mask; ; h = h + 1 & mask) {
      const j = slots[h] - 1;
      if (j < 0) { slots[h] = i + 1; same[i] = i; break; }
      if (pos[3 * j] === x && pos[3 * j + 1] === y && pos[3 * j + 2] === z) { same[i] = j; break; }
    }
  }
  return same;
}

// edges gives the lines where two faces meet at more than 30 degrees, or a face has no neighbour.
export function edges({idx, pos}) {
  const same = weld(pos), nt = idx.length / 3, normals = new Float32Array(idx.length), out = [];
  // A slot has the number of a triangle's side, from 1, and is negative once the neighbour was found.
  const slots = slotsFor(idx.length), mask = slots.length - 1;
  for (let t = 0; t < nt; t++) {
    const a = 3 * idx[3 * t], b = 3 * idx[3 * t + 1], c = 3 * idx[3 * t + 2];
    const ux = pos[b] - pos[a], uy = pos[b + 1] - pos[a + 1], uz = pos[b + 2] - pos[a + 2];
    const vx = pos[c] - pos[a], vy = pos[c + 1] - pos[a + 1], vz = pos[c + 2] - pos[a + 2];
    const nx = uy * vz - uz * vy, ny = uz * vx - ux * vz, nz = ux * vy - uy * vx, l = Math.sqrt(nx * nx + ny * ny + nz * nz);
    if (!l) continue;
    normals[3 * t] = nx / l; normals[3 * t + 1] = ny / l; normals[3 * t + 2] = nz / l;
    for (let k = 0; k < 3; k++) {
      const p = same[idx[3 * t + k]], q = same[idx[3 * t + (k + 1) % 3]];
      if (p === q) continue;
      for (let h = hash(Math.min(p, q), Math.max(p, q)) & mask; ; h = h + 1 & mask) {
        const s = Math.abs(slots[h]) - 1;
        if (s < 0) { slots[h] = 3 * t + k + 1; break; }
        const o = s / 3 | 0, r = same[idx[s]], e = same[idx[3 * o + (s + 1) % 3]];
        if (!(r === p && e === q || r === q && e === p)) continue;
        if (slots[h] < 0) { slots[h] = 3 * t + k + 1; break; }
        slots[h] = -slots[h];
        if (normals[3 * o] * nx + normals[3 * o + 1] * ny + normals[3 * o + 2] * nz < .866 * l) out.push(p, q);
        break;
      }
    }
  }
  for (const slot of slots) {
    if (slot <= 0) continue;
    const s = slot - 1, o = s / 3 | 0;
    out.push(same[idx[s]], same[idx[3 * o + (s + 1) % 3]]);
  }
  return new Uint32Array(out);
}

const vertexShader = `#version 300 es
in vec3 p;uniform vec3 c;uniform mat3 r;uniform vec4 s;uniform float bias;out vec3 e;
void main(){e=r*(p-c);gl_Position=vec4(e.xy*s.xy+s.zw,-e.z*.5-bias,1.);}`;
const fragmentShader = `#version 300 es
precision highp float;in vec3 e;uniform bool line;out vec4 o;
void main(){if(line){o=vec4(.13,.17,.2,1.);return;}
vec3 n=normalize(cross(dFdx(e),dFdy(e)));if(n.z<0.)n=-n;
float l=.42+.5*max(0.,dot(n,normalize(vec3(-.35,.65,.65))))+.16*max(0.,dot(n,normalize(vec3(.8,-.1,.5))));
o=vec4(vec3(.62,.72,.79)*l*1.12,1.);}`;

const homeYaw = -.62, homePitch = .5;

function rotation(yaw, pitch) {
  const a = Math.cos(yaw), b = Math.sin(yaw), c = Math.cos(pitch), s = Math.sin(pitch);
  return [a, s * b, -c * b, -b, s * a, -c * a, 0, c, s];
}

export class Viewer {
  constructor(canvas) {
    this.canvas = canvas;
    this.gl = canvas.getContext('webgl2', {antialias: true, alpha: true});
    if (!this.gl) throw Error('This browser can’t show 3D, as it has no WebGL.');
    this.home();
    this.prepare();
    this.listen();
  }

  prepare() {
    const g = this.gl, program = g.createProgram();
    for (const [type, source] of [[g.VERTEX_SHADER, vertexShader], [g.FRAGMENT_SHADER, fragmentShader]]) {
      const shader = g.createShader(type);
      g.shaderSource(shader, source);
      g.compileShader(shader);
      g.attachShader(program, shader);
    }
    g.bindAttribLocation(program, 0, 'p');
    g.linkProgram(program);
    if (!g.getProgramParameter(program, g.LINK_STATUS) && !g.isContextLost()) throw Error('This browser can’t show 3D.');
    g.useProgram(program);
    g.enable(g.DEPTH_TEST);
    g.enableVertexAttribArray(0);
    this.at = name => g.getUniformLocation(program, name);
    [this.vertices, this.faces, this.lines] = [0, 0, 0].map(() => g.createBuffer());
  }

  // close gives the graphics memory back. Browsers allow only a few viewers at once.
  close() {
    this.mesh = null;
    this.sizes.disconnect();
    this.gl.getExtension('WEBGL_lose_context')?.loseContext();
  }

  // clear takes the model away, as what follows can't be shown.
  clear() {
    this.mesh = null;
    this.gl.clear(this.gl.COLOR_BUFFER_BIT | this.gl.DEPTH_BUFFER_BIT);
  }

  home() { this.yaw = homeYaw; this.pitch = homePitch; this.zoom = 1; this.pan = [0, 0]; }

  // set shows another mesh, and keeps the angle.
  set(mesh) {
    const g = this.gl;
    this.mesh = mesh;
    this.lineCount = 0;
    g.bindBuffer(g.ARRAY_BUFFER, this.vertices);
    g.bufferData(g.ARRAY_BUFFER, mesh.pos, g.STATIC_DRAW);
    g.vertexAttribPointer(0, 3, g.UNSIGNED_SHORT, true, 6, 0);
    g.bindBuffer(g.ELEMENT_ARRAY_BUFFER, this.faces);
    g.bufferData(g.ELEMENT_ARRAY_BUFFER, mesh.idx, g.STATIC_DRAW);
    // The default view fits the outline of the model, so that small and long parts fill the frame alike.
    const [cx, cy, cz] = mesh.size.map(v => v / mesh.max / 2), r = rotation(homeYaw, homePitch), pos = mesh.pos;
    let halfWidth = 0, halfHeight = 0;
    for (let i = 0; i < pos.length; i += 3) {
      const x = pos[i] / 65535 - cx, y = pos[i + 1] / 65535 - cy, z = pos[i + 2] / 65535 - cz;
      halfWidth = Math.max(halfWidth, Math.abs(r[0] * x + r[3] * y + r[6] * z));
      halfHeight = Math.max(halfHeight, Math.abs(r[1] * x + r[4] * y + r[7] * z));
    }
    this.halfWidth = halfWidth || 1;
    this.halfHeight = halfHeight || 1;
    this.zoom = 1;
    this.pan = [0, 0];
    if (mesh.idx.length < 1e6) this.addLines();
    else setTimeout(() => { if (this.mesh === mesh) { this.addLines(); this.draw(); } }, 50); // they take a second or two
    this.draw();
  }

  addLines() {
    const g = this.gl, lines = edges(this.mesh);
    g.bindBuffer(g.ELEMENT_ARRAY_BUFFER, this.lines);
    g.bufferData(g.ELEMENT_ARRAY_BUFFER, lines, g.STATIC_DRAW);
    this.lineCount = lines.length;
  }

  draw() {
    const g = this.gl, c = this.canvas, at = this.at, mesh = this.mesh;
    if (!mesh || g.isContextLost()) return;
    const ratio = devicePixelRatio || 1, w = c.clientWidth * ratio | 0, h = c.clientHeight * ratio | 0;
    if (c.width !== w || c.height !== h) { c.width = w; c.height = h; }
    g.viewport(0, 0, w, h);
    g.clearColor(0, 0, 0, 0);
    g.clear(g.COLOR_BUFFER_BIT | g.DEPTH_BUFFER_BIT);
    const scale = .9 * this.zoom * Math.min(w / 2 / this.halfWidth, h / 2 / this.halfHeight);
    g.uniform3fv(at('c'), mesh.size.map(v => v / mesh.max / 2));
    g.uniformMatrix3fv(at('r'), false, rotation(this.yaw, this.pitch));
    g.uniform4f(at('s'), scale * 2 / w, scale * 2 / h, this.pan[0] * 2 * ratio / w, -this.pan[1] * 2 * ratio / h);
    g.uniform1i(at('line'), 0);
    g.uniform1f(at('bias'), 0);
    g.bindBuffer(g.ELEMENT_ARRAY_BUFFER, this.faces);
    g.drawElements(g.TRIANGLES, mesh.idx.length, g.UNSIGNED_INT, 0);
    g.uniform1i(at('line'), 1);
    g.uniform1f(at('bias'), .0015);
    g.bindBuffer(g.ELEMENT_ARRAY_BUFFER, this.lines);
    g.drawElements(g.LINES, this.lineCount, g.UNSIGNED_INT, 0);
  }

  drawSoon() { this.frame ||= requestAnimationFrame(() => { this.frame = 0; this.draw(); }); }

  listen() {
    const c = this.canvas, fingers = new Map();
    c.onpointerdown = e => { c.setPointerCapture(e.pointerId); fingers.set(e.pointerId, [e.clientX, e.clientY]); };
    c.onpointerup = c.onpointercancel = e => fingers.delete(e.pointerId);
    c.onpointermove = e => {
      const from = fingers.get(e.pointerId);
      if (!from) return;
      const dx = e.clientX - from[0], dy = e.clientY - from[1];
      const other = [...fingers].find(([id]) => id !== e.pointerId)?.[1];
      fingers.set(e.pointerId, [e.clientX, e.clientY]);
      if (other) { // two fingers zoom and move
        const gap = (x, y) => Math.max(1, Math.hypot(x - other[0], y - other[1]));
        this.zoomBy(gap(e.clientX, e.clientY) / gap(...from));
        this.moveBy(dx / 2, dy / 2);
      } else if (e.shiftKey || e.buttons & 6) this.moveBy(dx, dy);
      else this.turn(dx * .01, dy * .01);
      this.drawSoon();
    };
    c.oncontextmenu = e => e.preventDefault();
    c.onwheel = e => { e.preventDefault(); this.zoomBy(Math.exp(-e.deltaY * .0012)); this.drawSoon(); };
    c.ondblclick = () => { this.home(); this.drawSoon(); };
    c.onkeydown = e => {
      if (e.ctrlKey || e.metaKey || e.altKey) return;
      const turn = {ArrowLeft: [-.15, 0], ArrowRight: [.15, 0], ArrowUp: [0, -.15], ArrowDown: [0, .15]}[e.key];
      if (turn) this.turn(...turn);
      else if (e.key === '+' || e.key === '=') this.zoomBy(1.2);
      else if (e.key === '-') this.zoomBy(1 / 1.2);
      else if (e.key === '0') this.home();
      else return;
      e.preventDefault();
      this.drawSoon();
    };
    // Phones take the graphics memory from a page in the background.
    c.addEventListener('webglcontextlost', e => e.preventDefault());
    c.addEventListener('webglcontextrestored', () => { this.prepare(); if (this.mesh) this.set(this.mesh); });
    this.sizes = new ResizeObserver(() => this.drawSoon());
    this.sizes.observe(c);
  }

  turn(x, y) { this.yaw += x; this.pitch = Math.max(-1.57, Math.min(1.57, this.pitch + y)); }
  moveBy(x, y) { this.pan[0] += x; this.pan[1] += y; }
  zoomBy(f) { this.zoom = Math.max(.3, Math.min(30, this.zoom * f)); }
}
