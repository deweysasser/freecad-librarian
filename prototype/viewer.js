// Small WebGL2 mesh viewer. Meshes arrive as <script> files, because a page opened
// from disk may not fetch(). Z is up; the default view is the same for every design.
const waiting={};
function MESH(id,b64){waiting[id](b64)}
async function loadMesh(id){
  const b64=await new Promise((ok,no)=>{waiting[id]=ok;const s=document.createElement('script');s.src='mesh/'+id+'.js';s.onerror=()=>no(Error('no mesh'));s.onload=()=>s.remove();document.head.append(s)});
  delete waiting[id];
  const z=Uint8Array.from(atob(b64),c=>c.charCodeAt(0));
  const buf=await new Response(new Blob([z]).stream().pipeThrough(new DecompressionStream('gzip'))).arrayBuffer();
  const [nv,nt]=new Uint32Array(buf,0,2),[x,y,z_,m]=new Float32Array(buf,8,4);
  return {size:[x,y,z_],m,idx:new Uint32Array(buf,24,nt*3),q:new Uint16Array(buf,24+nt*12,nv*3)};
}
// Lines where two faces meet at more than 30 degrees, or a face has no neighbour.
function edges({idx,q}){
  const ids=new Map(),w=new Uint32Array(q.length/3);
  for(let i=0;i<w.length;i++){const k=q[i*3]*4294967296+q[i*3+1]*65536+q[i*3+2];let j=ids.get(k);if(j===undefined)ids.set(k,j=i);w[i]=j}
  const seen=new Map(),out=[],N=w.length;
  for(let t=0;t<idx.length;t+=3){
    const a=w[idx[t]],b=w[idx[t+1]],c=w[idx[t+2]],p=(i,k)=>q[i*3+k];
    const u=[0,1,2].map(k=>p(b,k)-p(a,k)),v=[0,1,2].map(k=>p(c,k)-p(a,k));
    const n=[u[1]*v[2]-u[2]*v[1],u[2]*v[0]-u[0]*v[2],u[0]*v[1]-u[1]*v[0]],l=Math.hypot(...n);if(!l)continue;
    for(const [i,j] of [[a,b],[b,c],[c,a]]){if(i===j)continue;const k=i<j?i*N+j:j*N+i,o=seen.get(k);
      if(!o)seen.set(k,[n[0]/l,n[1]/l,n[2]/l,i,j]);
      else{seen.delete(k);if((o[0]*n[0]+o[1]*n[1]+o[2]*n[2])/l<.866)out.push(i,j)}}}
  for(const o of seen.values())out.push(o[3],o[4]);
  return new Uint32Array(out);
}
const VS=`#version 300 es
in vec3 p;uniform vec3 c;uniform mat3 r;uniform vec4 s;uniform float bias;out vec3 e;
void main(){e=r*(p-c);gl_Position=vec4(e.xy*s.xy+s.zw,-e.z*.5-bias,1.);}`;
const FS=`#version 300 es
precision highp float;in vec3 e;uniform bool line;out vec4 o;
void main(){if(line){o=vec4(.13,.17,.2,1.);return;}
vec3 n=normalize(cross(dFdx(e),dFdy(e)));if(n.z<0.)n=-n;
float l=.42+.5*max(0.,dot(n,normalize(vec3(-.35,.65,.65))))+.16*max(0.,dot(n,normalize(vec3(.8,-.1,.5))));
o=vec4(vec3(.62,.72,.79)*l*1.12,1.);}`;
class Viewer{
  constructor(canvas,interactive=true){
    this.el=canvas;const g=this.g=canvas.getContext('webgl2',{antialias:true,alpha:true,preserveDrawingBuffer:!interactive});if(!g)throw Error('no WebGL');
    const pr=this.pr=g.createProgram();for(const [t,s] of [[g.VERTEX_SHADER,VS],[g.FRAGMENT_SHADER,FS]]){const h=g.createShader(t);g.shaderSource(h,s);g.compileShader(h);if(!g.getShaderParameter(h,g.COMPILE_STATUS))throw Error(g.getShaderInfoLog(h));g.attachShader(pr,h)}
    g.bindAttribLocation(pr,0,'p');g.linkProgram(pr);g.useProgram(pr);g.enable(g.DEPTH_TEST);g.enableVertexAttribArray(0);
    this.u=n=>g.getUniformLocation(pr,n);[this.vb,this.tb,this.lb]=[0,0,0].map(()=>g.createBuffer());this.home();
    if(interactive)this.bind();
  }
  home(){this.yaw=-.62;this.pitch=.5;this.zoom=1;this.pan=[0,0]}
  set(m){const g=this.g;this.m=m;const e=edges(m);this.nt=m.idx.length;this.nl=e.length;
    g.bindBuffer(g.ARRAY_BUFFER,this.vb);g.bufferData(g.ARRAY_BUFFER,m.q,g.STATIC_DRAW);g.vertexAttribPointer(0,3,g.UNSIGNED_SHORT,true,6,0);
    g.bindBuffer(g.ELEMENT_ARRAY_BUFFER,this.tb);g.bufferData(g.ELEMENT_ARRAY_BUFFER,m.idx,g.STATIC_DRAW);
    g.bindBuffer(g.ELEMENT_ARRAY_BUFFER,this.lb);g.bufferData(g.ELEMENT_ARRAY_BUFFER,e,g.STATIC_DRAW);
    // Fit the default view to the model's own outline, so small and long parts fill the frame alike.
    const c=m.size.map(v=>v/m.m/2),r=this.rot(-.62,.5);let hx=0,hy=0;
    for(let i=0;i<m.q.length;i+=3){const p=[0,1,2].map(k=>m.q[i+k]/65535-c[k]);hx=Math.max(hx,Math.abs(r[0]*p[0]+r[3]*p[1]+r[6]*p[2]));hy=Math.max(hy,Math.abs(r[1]*p[0]+r[4]*p[1]+r[7]*p[2]))}
    this.hx=hx||1;this.hy=hy||1;this.home();this.draw()}
  rot(y,t){const a=Math.cos(y),b=Math.sin(y),c=Math.cos(t),s=Math.sin(t);return [a,s*b,-c*b, -b,s*a,-c*a, 0,c,s]}
  draw(){if(!this.m)return;const g=this.g,c=this.el,d=devicePixelRatio||1,w=c.clientWidth*d||c.width,h=c.clientHeight*d||c.height;
    if(c.width!=(w|0)||c.height!=(h|0)){c.width=w;c.height=h}g.viewport(0,0,c.width,c.height);g.clearColor(0,0,0,0);g.clear(g.COLOR_BUFFER_BIT|g.DEPTH_BUFFER_BIT);
    const k=.9*this.zoom*Math.min(c.width/2/this.hx,c.height/2/this.hy),u=this.u;this.scale=k;
    g.uniform3fv(u('c'),this.m.size.map(v=>v/this.m.m/2));g.uniformMatrix3fv(u('r'),false,this.rot(this.yaw,this.pitch));
    g.uniform4f(u('s'),k*2/c.width,k*2/c.height,this.pan[0]*2*d/c.width,-this.pan[1]*2*d/c.height);
    g.uniform1i(u('line'),0);g.uniform1f(u('bias'),0);g.bindBuffer(g.ELEMENT_ARRAY_BUFFER,this.tb);g.drawElements(g.TRIANGLES,this.nt,g.UNSIGNED_INT,0);
    g.uniform1i(u('line'),1);g.uniform1f(u('bias'),.0015);g.bindBuffer(g.ELEMENT_ARRAY_BUFFER,this.lb);g.drawElements(g.LINES,this.nl,g.UNSIGNED_INT,0)}
  ask(){this.raf||=requestAnimationFrame(()=>{this.raf=0;this.draw()})}
  bind(){const c=this.el,pts=new Map();let gap=0;c.style.touchAction='none';c.tabIndex=0;
    c.onpointerdown=e=>{c.setPointerCapture(e.pointerId);pts.set(e.pointerId,[e.clientX,e.clientY]);gap=0};
    c.onpointerup=c.onpointercancel=e=>{pts.delete(e.pointerId);gap=0};
    c.onpointermove=e=>{const o=pts.get(e.pointerId);if(!o)return;const dx=e.clientX-o[0],dy=e.clientY-o[1];pts.set(e.pointerId,[e.clientX,e.clientY]);
      if(pts.size>1){const [a,b]=[...pts.values()],n=Math.hypot(a[0]-b[0],a[1]-b[1]);if(gap)this.zoomBy(n/gap);gap=n}
      else if(e.shiftKey||e.buttons&6){this.pan[0]+=dx;this.pan[1]+=dy}else this.turn(dx*.01,dy*.01);this.ask()};
    c.oncontextmenu=e=>e.preventDefault();c.onwheel=e=>{e.preventDefault();this.zoomBy(Math.exp(-e.deltaY*.0012));this.ask()};
    c.ondblclick=()=>{this.home();this.ask()};
    c.onkeydown=e=>{const k={ArrowLeft:[-.15,0],ArrowRight:[.15,0],ArrowUp:[0,-.15],ArrowDown:[0,.15]}[e.key];if(k)this.turn(...k);else if(e.key=='+'||e.key=='=')this.zoomBy(1.2);else if(e.key=='-')this.zoomBy(1/1.2);else if(e.key=='0')this.home();else return;e.preventDefault();this.ask()};
    new ResizeObserver(()=>this.ask()).observe(c)}
  turn(x,y){this.yaw+=x;this.pitch=Math.max(-1.57,Math.min(1.57,this.pitch+y))}
  zoomBy(f){this.zoom=Math.max(.3,Math.min(30,this.zoom*f))}
}
