#!/bin/sh
# Build the static demo of the KubeZilla dashboard into _site/.
# The UI is copied unchanged from internal/dashboard/ui; demo.js answers its
# API calls from recorded fixtures (see hack/demo/capture.py).
set -eu
cd "$(dirname "$0")/../.."
out=_site
rm -rf "$out"
mkdir -p "$out/demo"
cp -R internal/dashboard/ui/. "$out/"
cp site/demo/demo.js site/demo/demo.css "$out/"
cp site/demo/fixtures.json "$out/demo/"
python3 - "$out/index.html" <<'PY'
import sys
p = sys.argv[1]
s = open(p).read()
s = s.replace("<title>KubeZilla Dashboard</title>", """<title>KubeZilla — live demo</title>
  <meta name="description" content="Try the KubeZilla dashboard: an AI SRE for Kubernetes that finds what's broken, fixes it with least-privilege credentials and rolls back if the fix doesn't hold.">
  <meta property="og:title" content="KubeZilla — live demo">
  <meta property="og:description" content="Fix a crash-looping pod with one reviewed click, talk to your pods, and see your cluster's topology.">
  <meta property="og:image" content="https://raw.githubusercontent.com/ajeetraina/kubezilla/main/assets/dashboard/fix-it.jpg">
  <link rel="icon" href="data:image/svg+xml,<svg xmlns=%22http://www.w3.org/2000/svg%22 viewBox=%220 0 100 100%22><text y=%22.9em%22 font-size=%2290%22>🦖</text></svg>">""")
s = s.replace('<link rel="stylesheet" href="style.css">', '<link rel="stylesheet" href="style.css">\n  <link rel="stylesheet" href="demo.css">')
s = s.replace('<script src="app.js"></script>', '<script src="demo.js"></script>\n  <script src="app.js"></script>')
assert "demo.js" in s and "demo.css" in s
open(p, "w").write(s)
PY
echo "dash.kubezilla.io" > "$out/CNAME"
touch "$out/.nojekyll"
echo "built $out"
