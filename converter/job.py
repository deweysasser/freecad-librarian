# Run by freecadcmd for one request: mesh what was visible in a design, or export bodies. Never saves the design.
import array, json, os, struct
import FreeCAD as App, Mesh, Part

JOB = os.environ['JOB']
SKIP = ('Sketcher::', 'App::Origin', 'App::Line', 'App::Plane', 'PartDesign::Plane', 'PartDesign::Line', 'PartDesign::Coord',
        'PartDesign::ShapeBinder', 'PartDesign::SubShapeBinder', 'Part::Datum')
MAX_FACES = 250000


def shape(o):
    try:
        s = Part.getShape(o)
        return s if s and not s.isNull() and s.Faces else None
    except Exception:
        return None


def shapes(objects):
    return [s for s in map(shape, objects) if s]


def visible(o):
    """Whether o was on screen when the design was saved: hiding a part hides what is in it."""
    while o:
        if not o.Visibility:
            return False
        o = o.getParentGeoFeatureGroup()
    return True


def kind(o):
    """What the 3MF list calls o, or None if it doesn't belong there."""
    if o.isDerivedFrom('PartDesign::Body'):
        return 'body'
    parent = o.getParentGeoFeatureGroup()
    if parent and parent.isDerivedFrom('PartDesign::Body'):
        return None
    if o.isDerivedFrom('App::Link'):
        return 'link'
    if o.isDerivedFrom('Part::Feature') and not any(
            u.isDerivedFrom('Part::Feature') and not u.TypeId.startswith(SKIP) for u in o.InList):
        return 'solid'
    return None


def printable(doc):
    out = []
    for o in doc.Objects:
        if o.TypeId.startswith(SKIP):
            continue
        k = kind(o)
        s = k and shape(o)
        if s and (k == 'body' or s.Solids):
            out.append(dict(name=o.Name, label=o.Label, kind=k, visible=visible(o)))
    return out


def tessellate(got, parts):
    V, F = [], []
    for s in got:
        v, f = s.tessellate(max(0.03, s.BoundBox.DiagonalLength / parts))
        o = len(V)
        V += [tuple(p) for p in v]
        F += [(x + o, y + o, z + o) for x, y, z in f]
    return V, F


def preview(doc):
    """The visible geometry as one mesh, or None. The rules and numbers are the prototype's (prototype/mesh.py)."""
    c = [o for o in doc.Objects if not o.TypeId.startswith(SKIP)]
    got = (shapes(o for o in c if o.Visibility and o.getParentGeoFeatureGroup() is None)
           or shapes(o for o in c if o.isDerivedFrom('PartDesign::Body'))
           or shapes(o for o in c if o in doc.RootObjects))
    V, F = tessellate(got, 600)
    if len(F) > MAX_FACES:  # threads and spikes: coarser is plenty for a preview
        V = F = None  # the finer mesh can take gigabytes
        for s in got:
            if hasattr(s, 'cleanTessellation'):
                s.cleanTessellation()
        V, F = tessellate(got, 150)
    if not F:
        return None
    lo = [min(p[i] for p in V) for i in range(3)]
    size = [max(p[i] for p in V) - lo[i] for i in range(3)]
    m = max(size) or 1
    return (struct.pack('<2I4f', len(V), len(F), *size, m)
            + array.array('I', [i for f in F for i in f]).tobytes()
            + array.array('H', [round((p[i] - lo[i]) / m * 65535) for p in V for i in range(3)]).tobytes())


def export(doc, bodies):
    """A 3MF with one named object for each body, where it stands in the design. A body is a name, or a dict of
    a name and the label to give it: then its own must not show anywhere, as whoever asks may not know it."""
    out = App.newDocument('export', hidden=True)
    copies = []
    for b in bodies:
        n, label = (b, None) if isinstance(b, str) else (b['name'], b['label'])
        o = doc.getObject(n)
        s = o and shape(o)
        if not s:
            raise ValueError(f'there is no body named {n!r}')
        s = s.copy()
        parent = o.getParentGeoFeatureGroup()
        if parent:
            s.Placement = parent.getGlobalPlacement() * s.Placement
        copy = out.addObject('Part::Feature', 'Body')
        copy.Shape, copy.Label = s, label or o.Label
        copies.append(copy)
    path = JOB + '/export.3mf'
    Mesh.export(copies, path, 0.05)
    with open(path, 'rb') as f:
        return f.read()


def main():
    with open(JOB + '/request.json') as f:
        req = json.load(f)
    data, header = None, {}
    try:
        doc = App.openDocument(os.path.join(JOB, 'in', req['main']), True)
        if req['op'] == '3mf':
            data = export(doc, req['bodies'])
        else:
            header['bodies'] = printable(doc)
            data = preview(doc)
            if data is None:
                header['reason'] = 'empty'
    except Exception as ex:
        header = dict(reason='failed', detail=f'{type(ex).__name__}: {ex}'[:200])
    with open(JOB + '/reply.bin', 'wb') as f:
        f.write(data or b'')
    with open(JOB + '/reply.json', 'w') as f:
        json.dump(header, f)


try:
    main()
finally:
    os._exit(0)  # closing FreeCAD properly is slow, and can crash
