#!/usr/bin/env python3
"""Record the outer dimensions of the prototype's meshes, keyed by the design's content, so no name leaves the library.

baseline.py LIBRARY MESHDIR   writes testdata/baseline.json
"""
import base64, gzip, hashlib, json, struct, sys
from pathlib import Path

library, meshes = Path(sys.argv[1]).resolve(), Path(sys.argv[2])
out = Path(__file__).resolve().parent.parent / 'testdata' / 'baseline.json'
sizes, designs, absent = {}, 0, 0
for p in sorted(library.rglob('*')):
    if p.suffix.lower() != '.fcstd' or not p.is_file():
        continue
    designs += 1
    # mesh_id() in gallery.py: a file saved again since has another id, so its old mesh is not found.
    mesh = meshes / (hashlib.sha1(f'{p}|{int(p.stat().st_mtime)}'.encode()).hexdigest()[:16] + '.js')
    if not mesh.exists():
        absent += 1
        continue
    raw = gzip.decompress(base64.b64decode(mesh.read_text().split('"')[3]))
    sizes[hashlib.sha256(p.read_bytes()).hexdigest()] = [round(v, 4) for v in struct.unpack_from('<3f', raw, 8)]
out.write_text(json.dumps(sizes, indent=0, sort_keys=True) + '\n')
print(f'{designs} designs, {absent} without a mesh or changed since, {len(sizes)} distinct recorded')
