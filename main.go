// Command md renders a Markdown file in the browser with support for
// Mermaid diagrams and syntax highlighting.
//
// Usage:
//
//	md /path/to/file.md
package main

import (
	"bytes"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/renderer"
	gmhtml "github.com/yuin/goldmark/renderer/html"
	"github.com/yuin/goldmark/util"
)

func main() {
	if len(os.Args) != 2 || os.Args[1] == "-h" || os.Args[1] == "--help" {
		fmt.Fprintln(os.Stderr, "usage: md /path/to/file.md")
		os.Exit(2)
	}

	path, err := filepath.Abs(os.Args[1])
	if err != nil {
		fatal(err)
	}
	if info, err := os.Stat(path); err != nil || info.IsDir() {
		fatal(fmt.Errorf("not a readable file: %s", os.Args[1]))
	}

	baseDir := filepath.Dir(path)
	title := filepath.Base(path)

	md := newMarkdown()
	files := http.FileServer(http.Dir(baseDir))

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			files.ServeHTTP(w, r)
			return
		}
		src, err := os.ReadFile(path)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		front, md0 := splitFrontmatter(src)
		var body bytes.Buffer
		if err := md.Convert(md0, &body); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		page := strings.NewReplacer(
			"{{TITLE}}", html.EscapeString(title),
			"{{BODY}}", renderFrontmatter(front)+body.String(),
		).Replace(pageTemplate)
		io.WriteString(w, page)
	})

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		fatal(err)
	}
	url := fmt.Sprintf("http://%s/", ln.Addr().String())
	fmt.Printf("md: serving %s at %s (Ctrl-C to stop)\n", title, url)

	go openBrowser(url)
	if err := http.Serve(ln, mux); err != nil {
		fatal(err)
	}
}

// newMarkdown builds a GitHub-Flavored-Markdown converter that emits
// <pre class="mermaid"> blocks for ```mermaid fences so Mermaid.js can pick
// them up, and standard highlight.js-friendly code blocks otherwise.
func newMarkdown() goldmark.Markdown {
	return goldmark.New(
		goldmark.WithExtensions(extension.GFM),
		goldmark.WithParserOptions(parser.WithAutoHeadingID()),
		goldmark.WithRendererOptions(
			gmhtml.WithUnsafe(),
			renderer.WithNodeRenderers(util.Prioritized(&codeRenderer{}, 10)),
		),
	)
}

type codeRenderer struct{}

func (c *codeRenderer) RegisterFuncs(reg renderer.NodeRendererFuncRegisterer) {
	reg.Register(ast.KindFencedCodeBlock, c.renderFenced)
}

func (c *codeRenderer) renderFenced(w util.BufWriter, source []byte, node ast.Node, entering bool) (ast.WalkStatus, error) {
	if !entering {
		return ast.WalkContinue, nil
	}
	n := node.(*ast.FencedCodeBlock)

	var code bytes.Buffer
	for i := 0; i < n.Lines().Len(); i++ {
		line := n.Lines().At(i)
		code.Write(line.Value(source))
	}

	lang := n.Language(source)
	if string(lang) == "mermaid" {
		w.WriteString(`<pre class="mermaid">`)
		w.Write(util.EscapeHTML(code.Bytes()))
		w.WriteString("</pre>\n")
		return ast.WalkSkipChildren, nil
	}

	w.WriteString("<pre><code")
	if len(lang) > 0 {
		w.WriteString(` class="language-`)
		w.Write(util.EscapeHTML(lang))
		w.WriteByte('"')
	}
	w.WriteByte('>')
	w.Write(util.EscapeHTML(code.Bytes()))
	w.WriteString("</code></pre>\n")
	return ast.WalkSkipChildren, nil
}

// splitFrontmatter separates a leading YAML frontmatter block (delimited by
// --- lines, closed by --- or ...) from the Markdown body. If no valid block
// is present, front is nil and body is the original source unchanged.
func splitFrontmatter(src []byte) (front, body []byte) {
	lines := bytes.SplitAfter(src, []byte("\n"))
	if len(lines) == 0 || strings.TrimRight(string(lines[0]), "\r\n") != "---" {
		return nil, src
	}
	for i := 1; i < len(lines); i++ {
		switch strings.TrimRight(string(lines[i]), "\r\n") {
		case "---", "...":
			return bytes.Join(lines[1:i], nil), bytes.Join(lines[i+1:], nil)
		}
	}
	return nil, src // no closing delimiter: treat as ordinary content
}

// renderFrontmatter turns a parsed YAML mapping into a styled metadata card.
// Order is preserved and lists render as chips. Invalid or non-mapping
// frontmatter yields an empty string so it is simply omitted.
func renderFrontmatter(front []byte) string {
	if len(bytes.TrimSpace(front)) == 0 {
		return ""
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(front, &doc); err != nil || len(doc.Content) == 0 {
		return ""
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode || len(root.Content) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString(`<div class="frontmatter">`)
	writeFMMap(&b, root)
	b.WriteString("</div>\n")
	return b.String()
}

func writeFMMap(b *strings.Builder, n *yaml.Node) {
	b.WriteString(`<dl>`)
	for i := 0; i+1 < len(n.Content); i += 2 {
		b.WriteString(`<dt>`)
		b.WriteString(html.EscapeString(n.Content[i].Value))
		b.WriteString(`</dt><dd>`)
		writeFMValue(b, n.Content[i+1])
		b.WriteString(`</dd>`)
	}
	b.WriteString(`</dl>`)
}

func writeFMValue(b *strings.Builder, n *yaml.Node) {
	switch n.Kind {
	case yaml.SequenceNode:
		for _, item := range n.Content {
			if item.Kind == yaml.ScalarNode {
				b.WriteString(`<span class="fm-chip">`)
				b.WriteString(html.EscapeString(item.Value))
				b.WriteString(`</span>`)
			} else {
				writeFMValue(b, item)
			}
		}
	case yaml.MappingNode:
		writeFMMap(b, n)
	default:
		b.WriteString(html.EscapeString(n.Value))
	}
}

func openBrowser(url string) {
	var cmd string
	var args []string
	switch runtime.GOOS {
	case "darwin":
		cmd = "open"
	case "windows":
		cmd, args = "rundll32", []string{"url.dll,FileProtocolHandler"}
	default:
		cmd = "xdg-open"
	}
	_ = exec.Command(cmd, append(args, url)...).Start()
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "md:", err)
	os.Exit(1)
}

const pageTemplate = `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{TITLE}}</title>
<link rel="stylesheet" href="https://cdnjs.cloudflare.com/ajax/libs/github-markdown-css/5.8.1/github-markdown.min.css">
<link rel="stylesheet" href="https://cdnjs.cloudflare.com/ajax/libs/highlight.js/11.10.0/styles/github.min.css" media="(prefers-color-scheme: light)">
<link rel="stylesheet" href="https://cdnjs.cloudflare.com/ajax/libs/highlight.js/11.10.0/styles/github-dark.min.css" media="(prefers-color-scheme: dark)">
<style>
  :root {
    color-scheme: light dark;
    --page-bg: #f6f8fa;
    --card-bg: #ffffff;
    --card-border: #d1d9e0;
    --muted: #59636e;
  }
  @media (prefers-color-scheme: dark) {
    :root {
      --page-bg: #010409;
      --card-bg: #0d1117;
      --card-border: #3d444d;
      --muted: #9198a1;
    }
  }
  * { box-sizing: border-box; }
  body {
    margin: 0;
    background: var(--page-bg);
    font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", "Noto Sans", Helvetica, Arial, sans-serif;
    -webkit-font-smoothing: antialiased;
  }
  .page {
    max-width: 1012px;
    margin: 0 auto;
    padding: 2rem 1.25rem 4rem;
  }
  .doc-header {
    display: flex;
    align-items: center;
    gap: 0.5rem;
    padding: 0 0.25rem 0.75rem;
    color: var(--muted);
    font-size: 0.8125rem;
    font-family: ui-monospace, SFMono-Regular, "SF Mono", Menlo, Consolas, monospace;
  }
  .doc-header svg { flex: none; fill: currentColor; }
  .markdown-body {
    min-width: 200px;
    background: var(--card-bg);
    border: 1px solid var(--card-border);
    border-radius: 0.75rem;
    padding: clamp(1.5rem, 5vw, 4rem);
    box-shadow: 0 1px 3px rgba(0, 0, 0, 0.04), 0 8px 24px rgba(0, 0, 0, 0.04);
  }
  /* let the card's own <pre> background win over the hljs theme */
  .markdown-body pre code.hljs { background: transparent; padding: 0; }
  /* frontmatter metadata card */
  .frontmatter {
    margin: 0 0 1rem;
    padding-bottom: 0.75rem;
    border-bottom: 1px solid var(--card-border);
  }
  .frontmatter dl {
    margin: 0;
    padding: 0;
    display: grid;
    grid-template-columns: minmax(4.5rem, max-content) 1fr;
    gap: 0.35rem 1.5rem;
    align-items: baseline;
  }
  .markdown-body .frontmatter dt {
    margin: 0;
    color: var(--muted);
    font-weight: 400;
    font-family: ui-monospace, SFMono-Regular, "SF Mono", Menlo, Consolas, monospace;
    font-size: 0.8125rem;
    word-break: break-word;
  }
  .markdown-body .frontmatter dd { margin: 0; line-height: 1.35; }
  .frontmatter dd > dl { gap: 0.25rem 1rem; }
  .frontmatter .fm-chip {
    display: inline-block;
    padding: 0.05rem 0.6rem;
    margin: 0 0.35rem 0.2rem 0;
    border: 1px solid var(--card-border);
    border-radius: 999px;
    font-size: 0.8125rem;
    color: var(--muted);
    line-height: 1.6;
  }
  .frontmatter dd > .fm-chip:last-child { margin-bottom: 0; }
  .markdown-body pre.mermaid {
    background: transparent;
    display: flex;
    justify-content: center;
    overflow-x: auto;
  }
  /* expandable mermaid diagrams */
  .markdown-body .mermaid-wrap {
    position: relative;
    margin: 0 0 1rem;
  }
  .markdown-body .mermaid-wrap pre.mermaid { margin: 0; }
  .mermaid-fs {
    position: absolute;
    top: 0.375rem;
    right: 0.375rem;
    display: inline-flex;
    align-items: center;
    justify-content: center;
    width: 1.75rem;
    height: 1.75rem;
    padding: 0;
    border: 1px solid var(--card-border);
    border-radius: 0.375rem;
    background: var(--card-bg);
    color: var(--muted);
    cursor: pointer;
    opacity: 0;
    transition: opacity 0.15s ease, color 0.15s ease;
  }
  .mermaid-fs svg { fill: currentColor; pointer-events: none; }
  .mermaid-wrap:hover .mermaid-fs,
  .mermaid-fs:focus-visible { opacity: 1; }
  .mermaid-fs:hover { color: inherit; }
  @media (pointer: coarse) { .mermaid-fs { opacity: 1; } }
  /* fullscreen presentation (native API + fixed-overlay fallback) */
  .mermaid-wrap:fullscreen,
  .mermaid-wrap.fs-fallback {
    margin: 0;
    padding: 1.5rem;
    background: var(--card-bg);
    display: flex;
    align-items: center;
    justify-content: center;
  }
  .mermaid-wrap.fs-fallback {
    position: fixed;
    inset: 0;
    z-index: 9999;
  }
  .mermaid-wrap:fullscreen pre.mermaid,
  .mermaid-wrap.fs-fallback pre.mermaid {
    width: 100%;
    height: 100%;
    align-items: center;
    overflow: auto;
  }
  .mermaid-wrap:fullscreen pre.mermaid svg,
  .mermaid-wrap.fs-fallback pre.mermaid svg {
    max-width: none !important;
    max-height: none !important;
    width: 100%;
    height: 100%;
  }
  .mermaid-wrap:fullscreen .mermaid-fs,
  .mermaid-wrap.fs-fallback .mermaid-fs { opacity: 1; }
  .mermaid-wrap:not(:fullscreen):not(.fs-fallback) .i-collapse { display: none; }
  .mermaid-wrap:fullscreen .i-expand,
  .mermaid-wrap.fs-fallback .i-expand { display: none; }
  @media (max-width: 640px) {
    .page { padding: 0; }
    .doc-header { padding: 0.75rem 1rem; }
    .markdown-body { border-radius: 0; border-left: 0; border-right: 0; }
  }
  @media print {
    body { background: #fff; }
    .page { padding: 0; max-width: none; }
    .doc-header, .mermaid-fs { display: none; }
    .markdown-body { border: 0; box-shadow: none; padding: 0; }
  }
</style>
</head>
<body>
<div class="page">
  <div class="doc-header">
    <svg aria-hidden="true" viewBox="0 0 16 16" width="16" height="16"><path d="M2 1.75C2 .784 2.784 0 3.75 0h6.586c.464 0 .909.184 1.237.513l2.914 2.914c.329.328.513.773.513 1.237v9.586A1.75 1.75 0 0 1 13.25 16h-9.5A1.75 1.75 0 0 1 2 14.25Zm1.75-.25a.25.25 0 0 0-.25.25v12.5c0 .138.112.25.25.25h9.5a.25.25 0 0 0 .25-.25V6h-2.75A1.75 1.75 0 0 1 9 4.25V1.5Zm6.75.062V4.25c0 .138.112.25.25.25h2.688l-.011-.013-2.914-2.914-.013-.011Z"></path></svg>
    <span>{{TITLE}}</span>
  </div>
  <article class="markdown-body">
{{BODY}}
  </article>
</div>
<script src="https://cdnjs.cloudflare.com/ajax/libs/highlight.js/11.10.0/highlight.min.js"></script>
<script type="module">
  import mermaid from "https://cdn.jsdelivr.net/npm/mermaid@11/dist/mermaid.esm.min.mjs";

  document.querySelectorAll("pre code").forEach((el) => window.hljs.highlightElement(el));

  const dark = window.matchMedia("(prefers-color-scheme: dark)").matches;
  mermaid.initialize({ startOnLoad: false, theme: dark ? "dark" : "default" });
  await mermaid.run({ querySelector: "pre.mermaid" });

  // Mermaid's dark theme paints all node labels in a light color, which is
  // unreadable when an author fills a box with a bright color (classDef
  // fill:#ff6b6b, sequence actor colors, etc.). After render, detect each
  // box's fill luminance and force a dark label onto bright boxes so they
  // stay legible. Mermaid 11 flowcharts render labels as HTML inside
  // <foreignObject> (CSS color); sequence/state/class diagrams use <text>
  // (SVG fill), so handle both.
  function parseColor(c) {
    if (!c) return null;
    c = c.trim();
    let m;
    if ((m = c.match(/^#([0-9a-f]{6})$/i)) || (m = c.match(/^#([0-9a-f]{3})$/i))) {
      let hex = m[1];
      if (hex.length === 3) hex = hex.split("").map((x) => x + x).join("");
      return { r: parseInt(hex.slice(0, 2), 16), g: parseInt(hex.slice(2, 4), 16), b: parseInt(hex.slice(4, 6), 16) };
    }
    if ((m = c.match(/rgba?\(([^)]+)\)/i))) {
      const p = m[1].split(",").map((s) => parseFloat(s));
      return { r: p[0], g: p[1], b: p[2] };
    }
    return null;
  }
  function luminance(c) {
    const p = parseColor(c);
    if (!p) return null;
    const f = (v) => { v /= 255; return v <= 0.03928 ? v / 12.92 : Math.pow((v + 0.055) / 1.055, 2.4); };
    return 0.2126 * f(p.r) + 0.7152 * f(p.g) + 0.0722 * f(p.b);
  }
  const INK = "#1f2328"; // GitHub dark-mode foreground
  function fixMermaidContrast(root) {
    root.querySelectorAll("g.node, g.actor, g.cluster").forEach((g) => {
      // Prefer Mermaid's own fill shape (.label-container); fall back to the
      // first geometric primitive so cylinders (<path>), actors (<rect>),
      // states (<rect>/<circle>), etc. are all covered.
      const shape = g.querySelector(".label-container") ||
        g.querySelector("rect, polygon, circle, ellipse, path");
      if (!shape) return;
      const fill = shape.getAttribute("fill") || getComputedStyle(shape).fill;
      if (!fill || fill === "none" || fill === "transparent") return;
      const lum = luminance(fill);
      // Only intervene on bright fills; dark fills keep the theme's light label.
      if (lum == null || lum <= 0.3) return;
      g.querySelectorAll("text").forEach((t) => { t.style.setProperty("fill", INK, "important"); });
      g.querySelectorAll("foreignObject").forEach((fo) => {
        fo.querySelectorAll("*").forEach((el) => { el.style.setProperty("color", INK, "important"); });
      });
    });
  }
  if (dark) document.querySelectorAll("pre.mermaid").forEach(fixMermaidContrast);

  const EXPAND = '<svg class="i-expand" viewBox="0 0 16 16" width="14" height="14" aria-hidden="true"><path d="M1.5 1h4a.5.5 0 0 1 0 1H2.707l3.147 3.146a.5.5 0 0 1-.708.708L2 2.707V5.5a.5.5 0 0 1-1 0v-4A.5.5 0 0 1 1.5 1Zm9 0h4a.5.5 0 0 1 .5.5v4a.5.5 0 0 1-1 0V2.707l-3.146 3.147a.5.5 0 0 1-.708-.708L13.293 2H10.5a.5.5 0 0 1 0-1Zm-9 9a.5.5 0 0 1 .5.5v2.793l3.146-3.147a.5.5 0 0 1 .708.708L2.707 14H5.5a.5.5 0 0 1 0 1h-4a.5.5 0 0 1-.5-.5v-4a.5.5 0 0 1 .5-.5Zm13 0a.5.5 0 0 1 .5.5v4a.5.5 0 0 1-.5.5h-4a.5.5 0 0 1 0-1h2.793l-3.147-3.146a.5.5 0 0 1 .708-.708L14 13.293V10.5a.5.5 0 0 1 .5-.5Z"></path></svg>';
  const COLLAPSE = '<svg class="i-collapse" viewBox="0 0 16 16" width="14" height="14" aria-hidden="true"><path d="M5.5 1a.5.5 0 0 1 .5.5v4a.5.5 0 0 1-.5.5h-4a.5.5 0 0 1 0-1h2.793L1.146 1.854a.5.5 0 0 1 .708-.708L5 4.293V1.5a.5.5 0 0 1 .5-.5Zm5 0a.5.5 0 0 1 .5.5v2.793l3.146-3.147a.5.5 0 0 1 .708.708L11.707 5H14.5a.5.5 0 0 1 0 1h-4a.5.5 0 0 1-.5-.5v-4a.5.5 0 0 1 .5-.5ZM1 10.5a.5.5 0 0 1 .5-.5h4a.5.5 0 0 1 .5.5v4a.5.5 0 0 1-1 0v-2.793l-3.146 3.147a.5.5 0 0 1-.708-.708L4.293 11H1.5a.5.5 0 0 1-.5-.5Zm9.5-.5h4a.5.5 0 0 1 0 1h-2.793l3.147 3.146a.5.5 0 0 1-.708.708L11 11.707V14.5a.5.5 0 0 1-1 0v-4a.5.5 0 0 1 .5-.5Z"></path></svg>';

  function toggle(wrap) {
    if (document.fullscreenElement === wrap) {
      document.exitFullscreen();
      return;
    }
    if (wrap.classList.contains("fs-fallback")) {
      wrap.classList.remove("fs-fallback");
      return;
    }
    // Fall back to a fixed overlay where the Fullscreen API is unavailable
    // or blocked (e.g. some embedded/iframe contexts).
    try {
      const req = wrap.requestFullscreen && wrap.requestFullscreen();
      Promise.resolve(req).catch(() => wrap.classList.add("fs-fallback"));
      if (!req) wrap.classList.add("fs-fallback");
    } catch {
      wrap.classList.add("fs-fallback");
    }
  }

  document.querySelectorAll("pre.mermaid").forEach((pre) => {
    const wrap = document.createElement("figure");
    wrap.className = "mermaid-wrap";
    pre.replaceWith(wrap);
    wrap.append(pre);

    const btn = document.createElement("button");
    btn.type = "button";
    btn.className = "mermaid-fs";
    btn.title = "Expand diagram (Esc to close)";
    btn.setAttribute("aria-label", "Expand diagram");
    btn.innerHTML = EXPAND + COLLAPSE;
    btn.addEventListener("click", () => toggle(wrap));
    wrap.append(btn);
  });

  // Esc already exits native fullscreen; handle the fallback overlay too.
  document.addEventListener("keydown", (e) => {
    if (e.key === "Escape") {
      document.querySelectorAll(".mermaid-wrap.fs-fallback")
        .forEach((w) => w.classList.remove("fs-fallback"));
    }
  });
</script>
</body>
</html>
`
