#!/bin/sh
# Use a private, version-checked copy. Never edit the shared Go module cache.
set -eu
dest=${1:?expected an empty absolute build directory}
case "$dest" in /*) ;; *) exit 2 ;; esac
mkdir "$dest"
module=github.com/go-gl/glfw/v3.4/glfw
src=$(go mod download -json "$module" | python3 -c 'import json,sys; print(json.load(sys.stdin)["Dir"])')
cp -R "$src" "$dest/glfw"
file="$dest/glfw/glfw/src/nsgl_context.m"
chmod u+w "$file"
python3 - "$file" <<'PY'
from pathlib import Path
import sys
p=Path(sys.argv[1])
s=p.read_text()
needle="        [[NSOpenGLPixelFormat alloc] initWithAttributes:attribs];"
if s.count(needle)!=1 or s.split("int index = 0;",1)[1].strip().splitlines()[0] != "ADD_ATTRIB(NSOpenGLPFAAccelerated);":
    raise SystemExit("GLFW pixel format selection changed; review macOS fallback")
p.write_text(s.replace(needle,needle+"""
    // Sovrel: let macOS choose a software renderer only when the hardware
    // request failed. Preserve the format, profile and double buffering.
    if (!window->context.nsgl.pixelFormat && attribs[0] == NSOpenGLPFAAccelerated)
        window->context.nsgl.pixelFormat =
            [[NSOpenGLPixelFormat alloc] initWithAttributes:attribs + 1];"""))
PY
cp go.mod "$dest/sovrel.mod"
cp go.sum "$dest/sovrel.sum"
go mod edit -modfile="$dest/sovrel.mod" -replace="$module=$dest/glfw"
