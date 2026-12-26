#!/bin/sh
# Print a lock file for the converter: every package that FreeCAD 26.3 needs, with its SHA-256.
# "make lock-converter" writes it to lock.txt.
exec podman run --rm -i docker.io/mambaorg/micromamba:2 sh -c '
	micromamba create -y -q -p /tmp/fc -c conda-forge --override-channels freecad=26.3 python=3.12 >&2 &&
	/tmp/fc/bin/python -I -' <<'EOF'
import glob, json
print('# FreeCAD 26.3 from conda-forge for linux-64. "make lock-converter" rewrites it.\n@EXPLICIT')
for m in sorted((json.load(open(f)) for f in glob.glob('/tmp/fc/conda-meta/*.json')), key=lambda m: m['name']):
    print(m['url'] + '#sha256:' + m['sha256'])
EOF
