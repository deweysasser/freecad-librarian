#!/usr/bin/env python3
"""Build a static gallery page of FreeCAD designs. Reads the source; writes only to --out.

gallery.py DESIGN_DIR --exports DIR [DIR ...] --out DIR
"""
import argparse, base64, collections, concurrent.futures, difflib, hashlib, json, os, re, shutil, subprocess, sys, tempfile, time, zipfile
from pathlib import Path

SKIP = {'.git', '.claude'}
VER = re.compile(r'[ _-]*v(\d+(?:[_.]\d+)*)([a-z]?)(?=$|[ _-])', re.I)
BLANK = 1500  # bytes; FreeCAD's thumbnail of an empty view compresses to less

def split(stem):
    """'Salt Jar v5' -> ('Salt Jar', (5, 0), 'v5'); no version sorts first."""
    m = VER.search(stem)
    if not m:
        return stem.strip(), (0,), ''
    ver = tuple(int(x) for x in re.split('[_.]', m[1])) + ((ord(m[2].lower()),) if m[2] else ())
    return (stem[:m.start()] + stem[m.end():]).strip(), ver, 'v' + m[1].replace('_', '.') + m[2]

def walk(root, exts):
    for d, ds, fs in os.walk(root):
        ds[:] = sorted(x for x in ds if x not in SKIP)
        for f in sorted(fs):
            if f.lower().endswith(exts):
                yield Path(d, f)

def git_log(root):
    """path relative to root -> [[date, subject], ...], newest first."""
    r = subprocess.run(['git', '-C', str(root), '-c', 'core.quotepath=off', 'log', '--relative',
                        '--name-only', '-z', '--format=%x01%ad%x02%s%x03', '--date=short'],
                       capture_output=True, text=True, env={**os.environ, 'GIT_OPTIONAL_LOCKS': '0'})
    out = collections.defaultdict(list)
    for c in r.stdout.split('\x01')[1:]:
        head, _, files = c.partition('\x03')
        for f in files.replace('\n', '').split('\0'):
            if f:
                out[f].append(head.split('\x02'))
    return out

def thumb(p, out):
    try:
        data = zipfile.ZipFile(p).read('thumbnails/Thumbnail.png')
    except (KeyError, zipfile.BadZipFile, OSError):
        return None
    if len(data) < BLANK:
        return None
    name = hashlib.sha1(str(p).encode()).hexdigest()[:16] + '.png'
    (out / 'thumbs' / name).write_bytes(data)
    return 'thumbs/' + name

def mesh_id(v):
    return hashlib.sha1(f"{v['path']}|{int(v['mtime'])}".encode()).hexdigest()[:16]

def render(ids, out):
    """Draw each mesh from the same angle with the page's own viewer, in headless Chrome."""
    page = out / f'render-{ids[0]}.html'
    page.write_text('<script src="viewer.js"></script><canvas width=400 height=400></canvas><script>(async()=>{'
        "const v=new Viewer(document.querySelector('canvas'),false),o=document.createElement('pre');o.id='o';"
        f'for(const i of {json.dumps(ids)}){{try{{v.set(await loadMesh(i));o.append(i+" "+v.el.toDataURL("image/png").split(",")[1]+"\\n")}}'
        'catch(e){o.append(i+" ! "+e.message+"\\n")}}document.body.append(o);document.title="done"})()</script>')
    with tempfile.TemporaryDirectory() as prof:
        r = subprocess.run(['google-chrome', '--headless=new', '--use-angle=swiftshader', '--enable-unsafe-swiftshader', f'--user-data-dir={prof}',
                            '--force-device-scale-factor=1', '--virtual-time-budget=600000', '--dump-dom', page.as_uri()],
                           capture_output=True, text=True, timeout=240)
    page.unlink()
    done = {}
    for i, png in re.findall(r'^(?:.*>)?([0-9a-f]{16}) ([A-Za-z0-9+/=]{100,})$', r.stdout, re.M):
        (out / 'renders' / f'{i}.png').write_bytes(base64.b64decode(png)); done[i] = 1
    return done

def main():
    a = argparse.ArgumentParser()
    a.add_argument('root', type=Path); a.add_argument('--out', type=Path, required=True)
    a.add_argument('--mesh', type=Path, help='folder of meshes made by mesh.py')
    a.add_argument('--exports', type=Path, nargs='*', default=[])
    a = a.parse_args(); root = a.root.resolve(); out = a.out.resolve()
    if out == root or root in out.parents:
        sys.exit('--out must be outside the design folder')
    shutil.rmtree(out / 'thumbs', ignore_errors=True); (out / 'thumbs').mkdir(parents=True)
    log = git_log(root)
    groups, byname = collections.defaultdict(list), collections.defaultdict(list)
    for p in walk(root, '.fcstd'):
        name, ver, label = split(p.stem)
        folder = p.parent.relative_to(root).as_posix()
        rel = p.relative_to(root).as_posix()
        v = dict(file=p.name, path=str(p), label=label, ver=ver, name=name, mtime=p.stat().st_mtime,
                 size=p.stat().st_size, git=log.get(rel, []), exports=[], notes='', thumb=thumb(p, out))
        groups[folder, name.lower()].append(v)
        byname[p.stem.lower()].append((p.parent, v))
    # An export belongs to the design with the longest name it starts with:
    # 'Salt Jar v5-Lid.3mf' -> 'Salt Jar v5'. Same-name designs: prefer the same folder.
    stems = sorted(byname, key=len, reverse=True)
    lost = total = 0
    loose = collections.defaultdict(list)  # exports of a version whose .FCStd is gone
    names = sorted({n for _, n in groups}, key=len, reverse=True)
    for p in (q for r in [root, *a.exports] for q in walk(r.resolve(), ('.3mf', '.stl', '.step', '.stp', '.md'))):
        b = p.name.lower().removesuffix(p.suffix.lower()).removesuffix('.gcode')
        note = p.suffix.lower() == '.md'
        s = next((s for s in stems if b == s or (not note and re.match(re.escape(s) + r'\s*-', b))), None)
        if not note: total += 1
        if s is None:
            n = split(b)[0]
            n = None if note else next((x for x in names if n == x or re.match(re.escape(x) + r'\s*-', n)), None)
            if n:
                loose[n].append(dict(file=p.name, path=str(p), mtime=p.stat().st_mtime))
            lost += not note and n is None
            continue
        v = next((v for d, v in byname[s] if d == p.parent), byname[s][0][1])
        if note: v['notes'] += p.read_text(errors='replace')[:20000]
        else: v['exports'].append(dict(file=p.name, path=str(p), mtime=p.stat().st_mtime))
    designs = []
    for (folder, key), vs in groups.items():
        vs.sort(key=lambda v: (v['ver'], v['mtime']), reverse=True)
        t = next((v for v in vs if v['thumb']), None)
        designs.append(dict(name=vs[0]['name'], folder='' if folder == '.' else folder, versions=vs,
                            thumb=t and t['thumb'], thumbFrom=t['label'] or 'original' if t and t is not vs[0] else '',
                            mtime=max(v['mtime'] for v in vs), loose=loose.get(key, []),
                            stale=max(vs, key=lambda v: v['mtime']) is not vs[0]))
    designs.sort(key=lambda d: -d['mtime'])
    if a.mesh:
        shutil.copy(Path(__file__).parent / 'viewer.js', out); (out / 'mesh').mkdir(exist_ok=True); (out / 'renders').mkdir(exist_ok=True)
        want = {}
        for d in designs:
            for v in d['versions']:
                i = mesh_id(v)
                if (a.mesh / f'{i}.js').exists():
                    shutil.copy2(a.mesh / f'{i}.js', out / 'mesh'); want[i] = v
        todo = [i for i in want if not (out / 'renders' / f'{i}.png').exists()]
        with concurrent.futures.ThreadPoolExecutor(6) as ex:
            list(ex.map(lambda c: render(c, out), [todo[k::6] for k in range(6) if todo[k::6]]))
        for i, v in want.items():
            if (out / 'renders' / f'{i}.png').exists():
                v['mesh'], v['thumb'] = i, f'renders/{i}.png'
        for d in designs:
            t = next((v for v in d['versions'] if v['thumb']), None)
            if t:
                d['thumb'], d['thumbFrom'] = t['thumb'], '' if t is d['versions'][0] else t['label'] or 'original'
        print(len(want), 'versions with a 3D model;', sum('mesh' in d['versions'][0] for d in designs), 'designs have it for the newest version')
    data = json.dumps(dict(root=str(root), built=time.time(), designs=designs)).replace('<', '\\u003c')
    page = (Path(__file__).parent / 'page.html').read_text().replace('__DATA__', data)
    (out / 'index.html').write_text(page)
    names = sorted({d['name'] for d in designs}, key=str.lower)
    near = [(x, y) for i, x in enumerate(names) for y in names[i + 1:]
            if re.sub(r'\d', '', x) == x and re.sub(r'\d', '', y) == y
            and difflib.SequenceMatcher(None, x.lower(), y.lower()).ratio() > .93]
    print(f"{len(designs)} designs from {sum(len(d['versions']) for d in designs)} files; "
          f"{sum(not d['thumb'] for d in designs)} without a preview, {sum(bool(d['thumbFrom']) for d in designs)} using an older version's; "
          f"{sum(bool(d['loose']) or any(v['exports'] for v in d['versions']) for d in designs)} with exports; {lost} of {total} exports unmatched; "
          f"{sum(any(v['notes'] for v in d['versions']) for d in designs)} with notes; "
          f"{sum(any(v['git'] for v in d['versions']) for d in designs)} in git; {sum(d['stale'] for d in designs)} where an older version was saved last")
    print('possible typos:', near)

main()
