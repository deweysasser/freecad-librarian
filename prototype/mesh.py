# Run by freecad.cmd: tessellate the visible solids of one design to a compressed mesh the page can load. Never saves the document.
import array, base64, gzip, os, struct, time
import FreeCAD as App, Part
src, dst = os.environ['G_SRC'], os.environ['G_DST']
t = time.time()
try:
    doc = App.openDocument(src, True)
    def shape(o):
        try:
            s = Part.getShape(o)
            return s if s and not s.isNull() and s.Faces else None
        except Exception:
            return None
    skip = ('Sketcher::', 'App::Origin', 'App::Line', 'App::Plane', 'PartDesign::Plane', 'PartDesign::Line', 'PartDesign::Coord', 'PartDesign::ShapeBinder', 'PartDesign::SubShapeBinder', 'Part::Datum')
    c = [o for o in doc.Objects if not o.TypeId.startswith(skip)]
    pick = [o for o in c if o.Visibility and o.getParentGeoFeatureGroup() is None]
    how = 'visible'; got = [x for x in map(shape, pick) if x]
    if not got:
        how = 'bodies'; got = [x for x in (shape(o) for o in c if o.isDerivedFrom('PartDesign::Body')) if x]
    if not got:
        how = 'any'; got = [x for x in (shape(o) for o in c if o in doc.RootObjects) if x]
    def tess(k):
        V, F = [], []
        for s in got:
            v, f = s.tessellate(max(0.03, s.BoundBox.DiagonalLength / k)); o = len(V)
            V += [tuple(p) for p in v]; F += [(x + o, y + o, z + o) for x, y, z in f]
        return V, F
    V, F = tess(600)
    if len(F) > 250000:  # threads and spikes: coarser is plenty for a preview
        for s in got: s.cleanTessellation() if hasattr(s, 'cleanTessellation') else None
        V, F = tess(150)
    n = len(F)
    if n:
        lo = [min(p[i] for p in V) for i in range(3)]; size = [max(p[i] for p in V) - lo[i] for i in range(3)]
        m = max(size) or 1
        raw = struct.pack('<2I4f', len(V), n, *size, m)
        raw += array.array('I', [i for f in F for i in f]).tobytes()
        raw += array.array('H', [round((p[i] - lo[i]) / m * 65535) for p in V for i in range(3)]).tobytes()
        open(dst + '.tmp', 'w').write('MESH("%s","%s")' % (os.path.basename(dst)[:-3], base64.b64encode(gzip.compress(raw, 6)).decode()))
        os.replace(dst + '.tmp', dst)
    print('RESULT', 'ok' if n else 'EMPTY', how, len(got), n, round(time.time() - t, 1), os.path.basename(src), flush=True)
except Exception as ex:
    print('RESULT ERROR', type(ex).__name__, str(ex)[:120], os.path.basename(src), flush=True)
os._exit(0)
