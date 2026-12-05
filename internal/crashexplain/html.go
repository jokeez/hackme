package crashexplain

import (
	"fmt"
	"html/template"
	"strings"
)

// HTMLOptions controls the markup form. The report is emitted as a self-contained
// fragment plus a scoped stylesheet, so it can be dropped into a site page or
// served on its own with Page.
type HTMLOptions struct {
	ReportOptions

	// Heading, when set, is used instead of the generated headline as the <h2>.
	Heading string

	// Status is an optional badge: "fixed", "reported", "hold", "closed".
	Status string

	// IssueURL links the upstream tracker entry.
	IssueURL string

	// Commit is the upstream revision the finding reproduces on.
	Commit string

	// RawOutput, when set, is offered under a collapsed disclosure so a reader
	// can check the derived text against the sanitizer's own words.
	RawOutput string
}

// CSS is the scoped stylesheet for the fragment Report HTML produces. It is
// emitted once per page, not once per report.
//
// Everything is prefixed .cx- and every box carries min-width:0. Grid and flex
// children default to min-width:auto, which lets one wide child — here a long
// source line or a hexdump row — set the min-content width of the whole page and
// give it sideways scroll on a phone. That is not hypothetical: it is the defect
// this site shipped twice.
const CSS = `
.cx-report{--cx-fg:#e8f4ff;--cx-muted:#8aa4bd;--cx-dim:#6b8099;--cx-accent:#4de4ff;
  --cx-warn:#ffc857;--cx-bad:#ff6b6b;--cx-good:#4ade80;--cx-line:rgba(77,228,255,.22);
  --cx-bg:rgba(0,0,0,.35);
  color:var(--cx-fg);min-width:0;max-width:100%;
  font-family:'IBM Plex Sans',system-ui,-apple-system,sans-serif;line-height:1.55}
.cx-report *{min-width:0;box-sizing:border-box}
.cx-head{display:flex;flex-wrap:wrap;gap:.6rem;align-items:baseline;margin:0 0 .35rem}
.cx-badge{display:inline-block;padding:.2rem .6rem;border-radius:999px;border:1px solid;
  font-size:.68rem;font-weight:700;letter-spacing:.06em;text-transform:uppercase;white-space:nowrap}
.cx-badge.is-fixed{color:var(--cx-good);border-color:rgba(74,222,128,.5);background:rgba(74,222,128,.08)}
.cx-badge.is-reported,.cx-badge.is-closed{color:var(--cx-accent);border-color:var(--cx-line);background:rgba(77,228,255,.07)}
.cx-badge.is-hold{color:var(--cx-warn);border-color:rgba(255,200,87,.45);background:rgba(255,200,87,.07)}
.cx-lede{font-size:1.02rem;margin:.1rem 0 1rem;color:var(--cx-fg)}
.cx-lede code{color:var(--cx-accent)}
.cx-facts{display:grid;gap:.5rem .9rem;grid-template-columns:repeat(auto-fit,minmax(min(100%,10.5rem),1fr));
  margin:0 0 1.1rem;padding:0;list-style:none}
.cx-facts div{border:1px solid var(--cx-line);border-radius:.7rem;padding:.55rem .7rem;background:var(--cx-bg)}
.cx-facts dt{font-size:.66rem;letter-spacing:.07em;text-transform:uppercase;color:var(--cx-dim)}
.cx-facts dd{margin:.15rem 0 0;font-size:.9rem;font-weight:600;overflow-wrap:anywhere}
.cx-sec{margin:1.3rem 0 0}
.cx-sec>h3{font-family:'Space Grotesk',system-ui,sans-serif;font-size:.74rem;letter-spacing:.11em;
  text-transform:uppercase;color:var(--cx-dim);margin:0 0 .45rem;font-weight:700}
.cx-where{font-size:.9rem;margin:0 0 .5rem;overflow-wrap:anywhere}
.cx-where b{color:var(--cx-accent);font-weight:600}
.cx-code{margin:0;border:1px solid var(--cx-line);border-radius:.7rem;background:rgba(0,0,0,.5);
  overflow-x:auto;max-width:100%;-webkit-overflow-scrolling:touch}
.cx-code table{border-collapse:collapse;width:100%;font:500 .82rem/1.65 'JetBrains Mono',ui-monospace,
  SFMono-Regular,Menlo,Consolas,monospace}
.cx-code td{padding:.05rem .7rem;border:0;white-space:pre;vertical-align:top}
.cx-code td.cx-ln{width:1%;text-align:right;color:var(--cx-dim);user-select:none;
  border-right:1px solid var(--cx-line);background:rgba(0,0,0,.25);position:sticky;left:0}
.cx-code tr.cx-hit{background:rgba(255,107,107,.1)}
.cx-code tr.cx-hit td.cx-ln{color:var(--cx-bad);background:rgba(255,107,107,.14);font-weight:700}
.cx-code tr.cx-hit td.cx-src{color:#fff}
.cx-why{margin:0;font-size:.92rem;color:var(--cx-fg)}
.cx-why p{margin:0 0 .45rem}
.cx-why p:last-child{margin-bottom:0}
.cx-why .cx-sub{color:var(--cx-muted);font-size:.87rem}
.cx-dump{margin:0;padding:.65rem .8rem;border:1px solid var(--cx-line);border-radius:.7rem;
  background:rgba(0,0,0,.5);overflow-x:auto;max-width:100%;
  font:500 .8rem/1.6 'JetBrains Mono',ui-monospace,SFMono-Regular,Menlo,Consolas,monospace;
  color:#cfe6f5;white-space:pre}
.cx-dump .cx-np{color:var(--cx-warn)}
.cx-meta{font-size:.78rem;color:var(--cx-dim);margin:.4rem 0 0;overflow-wrap:anywhere}
.cx-gaps{margin:1.3rem 0 0;padding:.7rem .85rem;border:1px solid rgba(255,200,87,.3);
  border-radius:.7rem;background:rgba(255,200,87,.05)}
.cx-gaps h3{color:var(--cx-warn)}
.cx-gaps ul{margin:0;padding-left:1.1rem;font-size:.86rem;color:#d8c9a8}
.cx-gaps li+li{margin-top:.25rem}
.cx-raw{margin:1.1rem 0 0;font-size:.82rem}
.cx-raw summary{cursor:pointer;color:var(--cx-muted);font-weight:600}
.cx-raw summary:hover{color:var(--cx-accent)}
.cx-raw pre{margin:.5rem 0 0;padding:.65rem .8rem;border:1px solid var(--cx-line);border-radius:.7rem;
  background:rgba(0,0,0,.5);overflow-x:auto;max-width:100%;color:var(--cx-muted);
  font:500 .76rem/1.55 ui-monospace,SFMono-Regular,Menlo,Consolas,monospace;white-space:pre}
@media (max-width:560px){
  .cx-code table{font-size:.76rem}
  .cx-dump{font-size:.72rem}
}
@media (prefers-reduced-motion:no-preference){
  .cx-raw[open] pre{animation:cx-in .18s ease-out}
  @keyframes cx-in{from{opacity:0}to{opacity:1}}
}
`

// hexRows renders the input as hexdump rows with non-printable bytes marked, so
// a reader can see at a glance which part of the input is structure and which is
// payload. Returns template.HTML because the byte values are escaped here.
func hexRows(b []byte) template.HTML {
	var sb strings.Builder
	for off := 0; off < len(b); off += 16 {
		end := off + 16
		if end > len(b) {
			end = len(b)
		}
		row := b[off:end]
		fmt.Fprintf(&sb, "%08x  ", off)
		for i := 0; i < 16; i++ {
			if i == 8 {
				sb.WriteString(" ")
			}
			if i >= len(row) {
				sb.WriteString("   ")
				continue
			}
			c := row[i]
			if c >= 0x20 && c < 0x7f {
				fmt.Fprintf(&sb, "%02x ", c)
			} else {
				fmt.Fprintf(&sb, `<span class="cx-np">%02x</span> `, c)
			}
		}
		sb.WriteString(" |")
		for _, c := range row {
			if c >= 0x20 && c < 0x7f {
				sb.WriteString(template.HTMLEscapeString(string(rune(c))))
			} else {
				sb.WriteString(`<span class="cx-np">.</span>`)
			}
		}
		sb.WriteString("|\n")
	}
	return template.HTML(strings.TrimRight(sb.String(), "\n"))
}

type htmlLine struct {
	N   int
	Src string
	Hit bool
}

// snippetLines returns the numbered source lines around the fault.
func snippetLines(path string, line, ctx int, read func(string) ([]byte, error)) []htmlLine {
	raw := SourceSnippet(path, line, ctx, read)
	if raw == "" {
		return nil
	}
	var out []htmlLine
	for _, ln := range strings.Split(raw, "\n") {
		hit := strings.Contains(ln, "> ")
		// SourceSnippet formats as "  > %5d | src" or "    %5d | src".
		i := strings.Index(ln, " | ")
		if i < 0 {
			continue
		}
		var n int
		fmt.Sscanf(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(ln[:i]), ">")), "%d", &n)
		out = append(out, htmlLine{N: n, Src: ln[i+3:], Hit: hit})
	}
	return out
}

var htmlTmpl = template.Must(template.New("cx").Parse(`<article class="cx-report">
  <div class="cx-head">
    <h2 style="margin:0;font-size:1.15rem">{{.Title}}</h2>
    {{with .Status}}<span class="cx-badge is-{{.}}">{{.}}</span>{{end}}
  </div>
  {{with .Lede}}<p class="cx-lede">{{.}}</p>{{end}}

  <dl class="cx-facts">
    {{range .Facts}}<div><dt>{{.K}}</dt><dd>{{.V}}</dd></div>{{end}}
  </dl>

  {{if or .Where .Lines}}
  <section class="cx-sec">
    <h3>Where</h3>
    {{with .Where}}<p class="cx-where">{{.}}</p>{{end}}
    {{if .Lines}}
    <div class="cx-code"><table>
      {{range .Lines}}<tr{{if .Hit}} class="cx-hit"{{end}}><td class="cx-ln">{{.N}}</td><td class="cx-src">{{.Src}}</td></tr>
      {{end}}
    </table></div>
    {{end}}
  </section>
  {{end}}

  {{if .Why}}
  <section class="cx-sec">
    <h3>Why</h3>
    <div class="cx-why">
      {{range .Why}}<p{{if .Sub}} class="cx-sub"{{end}}>{{.Text}}</p>{{end}}
    </div>
  </section>
  {{end}}

  {{if .HasInput}}
  <section class="cx-sec">
    <h3>Input &mdash; {{.InputLabel}}</h3>
    <pre class="cx-dump">{{.Dump}}</pre>
    {{with .Repro}}<p class="cx-meta">Reproduce: <code>{{.}}</code></p>{{end}}
  </section>
  {{end}}

  {{if .Gaps}}
  <section class="cx-sec cx-gaps">
    <h3>Not established</h3>
    <ul>{{range .Gaps}}<li>{{.}}</li>{{end}}</ul>
  </section>
  {{end}}

  {{with .Raw}}
  <details class="cx-raw"><summary>Sanitizer output, verbatim</summary><pre>{{.}}</pre></details>
  {{end}}
</article>`))

type kv struct{ K, V string }
type para struct {
	Text string
	Sub  bool
}

// HTML renders the explanation as a fragment. Pair it once per page with CSS.
func (e Explanation) HTML(opt HTMLOptions) string {
	title := opt.Heading
	if title == "" {
		title = e.Headline
	}
	if title == "" {
		title = "Crash reproduced; sanitizer output unreadable"
	}

	// The headline doubles as the lede only when it is not already the title.
	lede := ""
	if opt.Heading != "" && e.Headline != "" {
		lede = e.Headline
	}

	var facts []kv
	if opt.Target != "" {
		facts = append(facts, kv{"Target", opt.Target})
	}
	if e.Kind != "" {
		facts = append(facts, kv{"Fault", strings.ReplaceAll(e.Kind, "-", " ")})
	}
	if e.Sanitizer != "" {
		facts = append(facts, kv{"Sanitizer", strings.ToUpper(e.Sanitizer)})
	}
	if e.Access.Op != "" && e.Access.Size > 0 {
		facts = append(facts, kv{"Access", fmt.Sprintf("%s, %d byte%s", e.Access.Op, e.Access.Size, plural(e.Access.Size))})
	}
	if e.Region.Size > 0 {
		v := fmt.Sprintf("%d bytes", e.Region.Size)
		switch e.Region.Relation {
		case "after":
			v = fmt.Sprintf("%d bytes, overrun by %d", e.Region.Size, e.Region.Offset)
		case "before":
			v = fmt.Sprintf("%d bytes, underrun by %d", e.Region.Size, e.Region.Offset)
		case "freed":
			v = fmt.Sprintf("%d bytes, already freed", e.Region.Size)
		}
		facts = append(facts, kv{"Buffer", v})
	}
	if len(opt.Input) > 0 {
		facts = append(facts, kv{"Input", fmt.Sprintf("%d byte%s", len(opt.Input), plural(len(opt.Input)))})
	}
	if opt.Commit != "" {
		facts = append(facts, kv{"Revision", opt.Commit})
	}

	where := ""
	if e.Crash != nil {
		switch {
		case e.Crash.Symbolized() && e.Crash.Function != "":
			where = fmt.Sprintf("%s — %s:%d", e.Crash.Function, e.Crash.File, e.Crash.Line)
		case e.Crash.Symbolized():
			where = fmt.Sprintf("%s:%d", e.Crash.File, e.Crash.Line)
		case e.Crash.Function != "":
			where = e.Crash.Function + " (no source line: target built without -g)"
		}
	}

	var why []para
	if w := e.why(); w != "" {
		why = append(why, para{Text: w})
	}
	if e.Allocated != nil && e.Allocated.Symbolized() {
		why = append(why, para{Sub: true, Text: fmt.Sprintf("Allocated in %s at %s:%d.",
			nonEmpty(e.Allocated.Function, "an unnamed function"), e.Allocated.File, e.Allocated.Line)})
	}
	if e.Freed != nil && e.Freed.Symbolized() {
		why = append(why, para{Sub: true, Text: fmt.Sprintf("Freed in %s at %s:%d.",
			nonEmpty(e.Freed.Function, "an unnamed function"), e.Freed.File, e.Freed.Line)})
	}

	label := fmt.Sprintf("%d byte%s", len(opt.Input), plural(len(opt.Input)))
	if opt.Trimmed && opt.FullLen > len(opt.Input) {
		label = fmt.Sprintf("%d bytes, minimised from %d", len(opt.Input), opt.FullLen)
	}

	var sb strings.Builder
	err := htmlTmpl.Execute(&sb, struct {
		Title, Lede, Where, Repro, Raw, Status, InputLabel string
		Facts                                              []kv
		Lines                                              []htmlLine
		Why                                                []para
		Gaps                                               []string
		HasInput                                           bool
		Dump                                               template.HTML
	}{
		Title: title, Lede: lede, Where: where, Repro: opt.Repro,
		Raw: strings.TrimSpace(opt.RawOutput), Status: strings.ToLower(opt.Status),
		InputLabel: label, Facts: facts,
		Lines: func() []htmlLine {
			if e.Crash == nil {
				return nil
			}
			return snippetLines(resolve(e.Crash.File, opt.SourceRoot), e.Crash.Line, opt.Context, opt.ReadFile)
		}(),
		Why: why, Gaps: e.Unknowns,
		HasInput: len(opt.Input) > 0, Dump: hexRows(opt.Input),
	})
	if err != nil {
		// The template is a compile-time constant; an error here is a programming
		// bug, not input-dependent, so surface it rather than emit silent markup.
		return "<!-- crashexplain: " + template.HTMLEscapeString(err.Error()) + " -->"
	}
	return sb.String()
}
