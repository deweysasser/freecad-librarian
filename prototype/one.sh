#!/bin/bash
W=~/snap/freecad/common/gallery-test; h=$(printf '%s|%s' "$1" "$(stat -c %Y "$1")" | sha1sum | cut -c1-16)
[ -s "$W/mesh/$h.js" ] && exit
r=$(G_SRC="$1" G_DST="$W/mesh/$h.js" timeout 120 nice -n 15 /snap/bin/freecad.cmd "$W/mesh.py" 2>&1 </dev/null); l=$(grep -ao 'RESULT.*' <<<"$r")
echo "${l:-RESULT NONE $(basename "$1") :: $(tail -c 200 <<<"$r" | tr '\n' ' ')}"
