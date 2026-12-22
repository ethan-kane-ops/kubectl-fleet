# Source for architecture.svg and architecture-dark.svg: python3 architecture.py <outdir>, then export_svg.py --system-fonts (diagram-design skill, profile ethankane).
import sys

SKINS = {
    "light": dict(paper="#e9ecec", panel="#f4f7f7", ink="#15181a", muted="#484d4e", soft="#646a6a",
                  accent="#4a6b44", tint="rgba(74,107,68,0.10)", link="#3b5a78", rgb="21,24,26"),
    "dark": dict(paper="#131316", panel="#1a1b1f", ink="#e8e9e6", muted="#9d9f9a", soft="#878a84",
                 accent="#a9c4a0", tint="rgba(169,196,160,0.12)", link="#8fb2cf", rgb="232,233,230"),
}
SANS = "'Archivo', 'Helvetica Neue', Arial, system-ui, sans-serif"
MONO = "'IBM Plex Mono', ui-monospace, Menlo, monospace"
W, H = 960, 528


def render(skin, slug):
    c = SKINS[skin]
    a = lambda o: f"rgba({c['rgb']},{o})"
    out = []
    e = out.append

    def zone(x, y, w, h, label):
        e(f'<rect x="{x}" y="{y}" width="{w}" height="{h}" rx="8" fill="{a(0.02)}" stroke="{a(0.14)}" stroke-width="0.8"/>')
        lw = int(len(label) * 7 * 0.62 + len(label) * 1.0 + 16)
        e(f'<rect x="{x+12}" y="{y+4}" width="{lw}" height="12" rx="2" fill="{c["paper"]}"/>')
        e(f'<text x="{x+12+lw/2}" y="{y+13}" fill="{c["soft"]}" font-size="7" font-family="{MONO}" '
          f'text-anchor="middle" letter-spacing="0.14em">{label}</text>')

    def node(x, y, w, h, tag, name, sub, kind):
        fill, stroke, dash = {
            "focal": (c["tint"], c["accent"], ""),
            "backend": (c["panel"], c["ink"], ""),
            "store": (a(0.05), c["muted"], ""),
            "external": (a(0.03), a(0.30), ""),
            "input": (a(0.06), c["soft"], ""),
        }[kind]
        tagc = c["accent"] if kind == "focal" else c["muted"]
        e(f'<rect x="{x}" y="{y}" width="{w}" height="{h}" rx="6" fill="{c["paper"]}"/>')
        e(f'<rect x="{x}" y="{y}" width="{w}" height="{h}" rx="6" fill="{fill}" stroke="{stroke}" stroke-width="1"{dash}/>')
        tw = max(28, int(len(tag) * 7 * 0.62 + len(tag) * 0.6 + 12))
        e(f'<rect x="{x+8}" y="{y+6}" width="{tw}" height="12" rx="2" fill="none" stroke="{tagc}" stroke-opacity="0.5" stroke-width="0.8"/>')
        e(f'<text x="{x+8+tw/2}" y="{y+15}" fill="{tagc}" font-size="7" font-family="{MONO}" '
          f'text-anchor="middle" letter-spacing="0.08em">{tag}</text>')
        cx, cy = x + w / 2, y + h / 2
        e(f'<text x="{cx}" y="{cy+4}" fill="{c["ink"]}" font-size="12" font-weight="600" font-family="{SANS}" text-anchor="middle">{name}</text>')
        e(f'<text x="{cx}" y="{cy+18}" fill="{c["muted"]}" font-size="9" font-family="{MONO}" text-anchor="middle">{sub}</text>')

    def path(d, kind="muted", dashed=False):
        col, mk = {"muted": (c["muted"], "arrow"), "accent": (c["accent"], "arrow-accent"),
                   "link": (c["link"], "arrow-link")}[kind]
        sw = "1" if dashed else ("1.6" if kind == "accent" else "1.2")
        da = ' stroke-dasharray="4,3"' if dashed else ""
        e(f'<path d="{d}" fill="none" stroke="{col}" stroke-width="{sw}"{da} marker-end="url(#{slug}-{mk})"/>')

    def label(cx, y, text, color=None):
        w = int(len(text) * 8 * 0.62 + len(text) * 0.5 + 12)
        e(f'<rect x="{cx-w/2}" y="{y}" width="{w}" height="12" rx="2" fill="{c["paper"]}"/>')
        e(f'<text x="{cx}" y="{y+9}" fill="{color or c["soft"]}" font-size="8" font-family="{MONO}" '
          f'text-anchor="middle" letter-spacing="0.06em">{text}</text>')

    # background
    e(f'<rect width="{W}" height="{H}" fill="{c["paper"]}"/>')
    # zones
    zone(216, 120, 568, 320, "KUBECTL-FLEET, ONE BINARY")
    zone(816, 120, 112, 320, "CLUSTERS")

    # arrows (before nodes)
    path("M 160,200 H 232", "muted")                          # agent -> mcp
    label(188, 176, "MCP")
    path("M 384,200 H 432", "muted")                          # mcp -> guard
    path("M 584,200 H 592 Q 600,200 600,208 V 272 Q 600,280 608,280 H 632", "muted")   # guard -> fanout
    path("M 384,384 H 608 Q 616,384 616,376 V 312 Q 616,304 624,304 H 632", "muted")   # cli -> fanout
    path("M 700,88 V 260", "muted")                           # kubeconfig -> fanout
    label(737, 168, "CONTEXTS")
    path("M 768,276 H 788 Q 796,276 796,268 V 212 Q 796,204 804,204 H 824", "muted")
    path("M 768,292 H 824", "muted")
    path("M 768,308 H 788 Q 796,308 796,316 V 372 Q 796,380 804,380 H 824", "muted", dashed=True)

    # nodes
    node(32, 168, 128, 64, "CLIENT", "AI agent", "Claude Code", "input")
    node(232, 168, 152, 64, "MCP", "MCP server", "7 tools \u00b7 capped", "backend")
    node(432, 168, 152, 64, "TRANSPORT", "Read-only guard", "GET only \u00b7 no exec", "focal")
    node(232, 352, 152, 64, "CLI", "kubectl fleet", "status \u00b7 get \u00b7 report", "backend")
    node(632, 260, 136, 64, "FAN-OUT", "Parallel fan-out", "per context \u00b7 bounded", "focal")
    node(632, 32, 136, 56, "FILE", "kubeconfig", "~/.kube/config", "store")
    node(824, 176, 96, 56, "CTX", "prod-eu-1", "v1.31.2", "external")
    node(824, 264, 96, 56, "CTX", "prod-us-1", "v1.31.2", "external")
    node(824, 352, 96, 56, "CTX", "prod-ap-1", "timed out", "external")

    # callout
    for i, t in enumerate(["Agents can look.", "They cannot touch."]):
        e(f'<text x="32" y="{300+i*18}" fill="{c["muted"]}" font-size="14" font-style="italic" font-family="{SANS}">{t}</text>')

    # legend
    ly = 492
    e(f'<line x1="32" y1="{ly-16}" x2="{W-32}" y2="{ly-16}" stroke="{a(0.12)}" stroke-width="0.8"/>')
    e(f'<text x="32" y="{ly+4}" fill="{c["muted"]}" font-size="8" font-family="{MONO}" letter-spacing="0.14em">LEGEND</text>')
    items = [("muted", False, "request"), ("muted", True, "unreachable: partial result")]
    x = 104
    for kind, dashed, text in items:
        path(f"M {x},{ly} H {x+28}", kind, dashed)
        e(f'<text x="{x+36}" y="{ly+3}" fill="{c["muted"]}" font-size="9" font-family="{MONO}">{text}</text>')
        x += 120 if text == "request" else 250
    e(f'<rect x="{x}" y="{ly-6}" width="20" height="12" rx="3" fill="{c["tint"]}" stroke="{c["accent"]}"/>')
    e(f'<text x="{x+28}" y="{ly+3}" fill="{c["muted"]}" font-size="9" font-family="{MONO}">what the project is for</text>')

    marker = lambda mid, col: (f'<marker id="{slug}-{mid}" markerWidth="8" markerHeight="6" refX="7" refY="3" orient="auto">'
                               f'<polygon points="0 0, 8 3, 0 6" fill="{col}"/></marker>')
    svg = (f'<svg viewBox="0 0 {W} {H}" xmlns="http://www.w3.org/2000/svg" role="img" '
           f'aria-labelledby="{slug}-title {slug}-desc">\n'
           f'<title id="{slug}-title">kubectl-fleet fan-out and read-only agent path</title>\n'
           f'<desc id="{slug}-desc">The kubectl fleet CLI and the MCP server both query every kubeconfig context in parallel; '
           f'requests from AI agents pass a read-only guard that lets only GET leave the process, '
           f'and an unreachable cluster becomes a partial result.</desc>\n'
           f'<defs>{marker("arrow", c["muted"])}{marker("arrow-accent", c["accent"])}{marker("arrow-link", c["link"])}</defs>\n'
           + "\n".join(out) + "\n</svg>")
    return f"""<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="UTF-8">
<meta name="viewport" content="width=device-width, initial-scale=1.0">
<title>kubectl-fleet architecture</title>
<link href="https://fonts.googleapis.com/css2?family=Archivo:ital,wdth,wght@0,62..125,400..700;1,62..125,400&family=IBM+Plex+Mono:wght@400;500;600&display=swap" rel="stylesheet">
<style>
*, *::before, *::after {{ box-sizing: border-box; margin: 0; padding: 0; }}
body {{ font-family: {SANS}; background: {c["paper"]}; color: {c["ink"]}; min-height: 100vh;
  display: flex; align-items: center; justify-content: center; padding: 3rem 2rem; }}
.frame {{ max-width: 1016px; width: 100%; }}
.diagram-container {{ width: 100%; overflow-x: auto; }}
.eyebrow {{ font-family: {MONO}; font-size: 0.66rem; font-weight: 500; letter-spacing: 0.18em;
  text-transform: uppercase; color: {c["muted"]}; margin-bottom: 0.5rem; }}
h1 {{ font-family: {SANS}; font-stretch: 87.5%; text-transform: uppercase; font-weight: 600;
  font-size: 1.75rem; letter-spacing: 0.01em; margin-bottom: 1.5rem; }}
svg {{ width: 100%; min-width: {W}px; display: block; }}
@media print {{ .diagram-container {{ overflow-x: visible; }} svg {{ min-width: 0; }} }}
</style>
</head>
<body>
<div class="frame">
<p class="eyebrow">Architecture · kubectl-fleet</p>
<h1>One fan-out, read-only for agents</h1>
<div class="diagram-container">
{svg}
</div>
</div>
</body>
</html>
"""


if __name__ == "__main__":
    outdir = sys.argv[1]
    for skin in SKINS:
        slug = "kubectl-fleet-architecture" + ("" if skin == "light" else "-dark")
        open(f"{outdir}/{slug}.html", "w").write(render(skin, slug))
