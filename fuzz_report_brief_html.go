package main

import (
	"fmt"
	"html"
	"strings"
)

// briefCSS styles the explained-findings section. Scoped to .fx- so it cannot
// disturb the rest of the report, and every box carries min-width:0 because grid
// children default to min-width:auto, which lets one long line give the whole
// page sideways scroll on a phone.
const briefCSS = `
.fx-item{border:1px solid rgba(0,209,255,.22);border-radius:12px;background:rgba(0,0,0,.35);
  padding:1.1rem 1.2rem;margin:.9rem 0;min-width:0;max-width:100%}
.fx-item *{min-width:0}
.fx-head{font-size:1.02rem;color:#fff;margin:0 0 .15rem;line-height:1.45}
.fx-sev{display:inline-block;padding:.12rem .5rem;border-radius:999px;border:1px solid;
  font-size:.62rem;font-weight:700;letter-spacing:.08em;text-transform:uppercase;vertical-align:.12em;margin-right:.45rem}
.fx-sev.s-critical,.fx-sev.s-high{color:#ff6b6b;border-color:rgba(255,107,107,.5)}
.fx-sev.s-medium{color:#ffb020;border-color:rgba(255,176,32,.5)}
.fx-sev.s-low,.fx-sev.s-info{color:#6b7c93;border-color:rgba(107,124,147,.5)}
.fx-sev.s-noise,.fx-sev.s-hygiene{color:#6b7c93;border-color:rgba(107,124,147,.5)}
.fx-rows{margin:.75rem 0 0;display:grid;gap:.5rem}
.fx-row{display:grid;grid-template-columns:minmax(0,7.5rem) minmax(0,1fr);gap:.1rem .9rem;min-width:0}
.fx-row>dt{color:#00d1ff;font-size:.64rem;text-transform:uppercase;letter-spacing:.1em;padding-top:.2rem}
.fx-row>dd{margin:0;font-size:.88rem;color:#e8f1ff;line-height:1.55;overflow-wrap:anywhere}
.fx-code{display:block;margin:.25rem 0 0;padding:.5rem .7rem;background:rgba(0,0,0,.5);
  border-radius:7px;border:1px solid rgba(0,209,255,.18);overflow-x:auto;max-width:100%;
  font:500 .76rem/1.6 ui-monospace,SFMono-Regular,Menlo,Consolas,monospace;color:#a8e6cf;white-space:pre}
.fx-fields{display:flex;flex-wrap:wrap;gap:.35rem;margin:.3rem 0 0;padding:0;list-style:none}
.fx-fields li{font:500 .72rem/1 ui-monospace,monospace;color:#9fd8ff;
  border:1px solid rgba(0,209,255,.22);border-radius:6px;padding:.25rem .45rem}
.fx-caveats{margin:.8rem 0 0;padding:.6rem .75rem;border-radius:8px;
  border:1px solid rgba(255,176,32,.3);background:rgba(255,176,32,.05)}
.fx-caveats p{margin:0 0 .25rem;color:#00d1ff;font-size:.62rem;text-transform:uppercase;letter-spacing:.1em}
.fx-caveats ul{margin:0;padding-left:1.05rem;font-size:.8rem;color:#e0cfa8;line-height:1.5}
.fx-caveats li+li{margin-top:.2rem}
@media (max-width:620px){.fx-row{grid-template-columns:minmax(0,1fr)}.fx-row>dt{padding-top:.4rem}}
`

func fxRow(label, body string) string {
	if strings.TrimSpace(body) == "" {
		return ""
	}
	return fmt.Sprintf(`<dl class="fx-row"><dt>%s</dt><dd>%s</dd></dl>`, html.EscapeString(label), body)
}

// renderFuzzBriefSection explains each finding in the terms the customer cares
// about. It covers the coverage-noise appendix as well as the crash-first top
// issues, because on most campaigns the noise rows are all a customer gets, and
// "detector hit (bytes): 0x0100000100" is not an answer.
func renderFuzzBriefSection(report map[string]any) string {
	var items []fuzzProductTopIssue
	items = append(items, productTopIssues(report)...)
	if arr, ok := report["coverage_noise"].([]fuzzProductTopIssue); ok {
		items = append(items, arr...)
	}
	if arr, ok := report["sanitizer_hygiene"].([]fuzzProductTopIssue); ok {
		items = append(items, arr...)
	}

	var b strings.Builder
	shown := 0
	for _, i := range items {
		if i.Brief == nil {
			continue
		}
		e := i.Brief
		sev := badgeSeverity(i)

		b.WriteString(`<div class="fx-item">`)
		b.WriteString(fmt.Sprintf(
			`<p class="fx-head"><span class="fx-sev s-%s">%s</span>%s</p>`,
			html.EscapeString(sev), html.EscapeString(sev), html.EscapeString(e.Headline)))

		b.WriteString(`<div class="fx-rows">`)
		b.WriteString(fxRow("What ran", html.EscapeString(e.Ran)))
		if e.Invariant != "" {
			b.WriteString(fxRow("Your rule", `<code class="fx-code">`+html.EscapeString(e.Invariant)+`</code>`))
		}

		// The input, in whichever form the reader will recognise.
		var inp strings.Builder
		switch {
		case e.Input.Text != "":
			fmt.Fprintf(&inp, `%d bytes, as text:<code class="fx-code">%s</code>`,
				e.Input.Len, html.EscapeString(e.Input.Text))
		case e.Input.HasU64:
			fmt.Fprintf(&inp, `%s`, html.EscapeString(fmtU64(e.Input.AsU64)))
			if e.Input.Hex != "" {
				fmt.Fprintf(&inp, ` <span class="muted">(%d bytes, 0x%s)</span>`,
					e.Input.Len, html.EscapeString(e.Input.Hex))
			}
		case e.Input.Hex != "":
			fmt.Fprintf(&inp, `%d bytes, 0x%s`, e.Input.Len, html.EscapeString(e.Input.Hex))
		}
		if len(e.Input.Fields) > 0 {
			inp.WriteString(`<ul class="fx-fields">`)
			for _, f := range e.Input.Fields {
				fmt.Fprintf(&inp, `<li>%s = %s</li>`, html.EscapeString(f.Name), html.EscapeString(f.Value))
			}
			inp.WriteString(`</ul>`)
		}
		b.WriteString(fxRow("Input", inp.String()))

		b.WriteString(fxRow("Result", html.EscapeString(e.Outcome)))
		b.WriteString(fxRow("What it means", html.EscapeString(e.Meaning)))
		b.WriteString(fxRow("Do next", html.EscapeString(e.NextStep)))

		cmd := strings.TrimSpace(i.Repro.Command)
		if cmd == "" {
			cmd = strings.TrimSpace(i.ReproCmd)
		}
		if cmd != "" {
			b.WriteString(fxRow("Reproduce", `<code class="fx-code">`+html.EscapeString(localiseRepro(cmd))+`</code>`))
		}
		b.WriteString(`</div>`)

		if len(e.Caveats) > 0 {
			b.WriteString(`<div class="fx-caveats"><p>Read this before acting</p><ul>`)
			for _, c := range e.Caveats {
				b.WriteString(`<li>` + html.EscapeString(c) + `</li>`)
			}
			b.WriteString(`</ul></div>`)
		}
		b.WriteString(`</div>`)
		shown++
	}

	if shown == 0 {
		return ""
	}
	return `<div class="card"><p class="lbl">Findings, explained</p>` +
		`<p class="muted">What we ran, what we fed it, and what the result means. ` +
		`Derived from each finding — where something could not be established it is listed, not filled in.</p>` +
		b.String() + `</div>`
}

// fmtU64 groups digits so a value can be compared against a bound in the
// customer's own source at a glance.
func fmtU64(n uint64) string {
	s := fmt.Sprintf("%d", n)
	if len(s) <= 4 {
		return s
	}
	var out []byte
	for i := 0; i < len(s); i++ {
		if i > 0 && (len(s)-i)%3 == 0 {
			out = append(out, ',')
		}
		out = append(out, s[i])
	}
	return string(out)
}

// escapeFormatPercent doubles % so CSS can be concatenated into a Sprintf format
// string. Values like max-width:100% would otherwise be read as format verbs —
// go vet reports it as "unknown verb" rather than letting it reach a customer.
func escapeFormatPercent(s string) string {
	return strings.ReplaceAll(s, "%", "%%")
}

// localiseRepro makes a repro command runnable by the customer instead of by us.
// The stored command names the coordinator's own artifact directory, which the
// customer cannot reach and should not be shown — it is our server layout. The
// file name is the part that matters, so paths collapse to it.
// localiseArtifactPath collapses a stored artifact path to its file name.
// WriteInput returns an absolute path under data/fuzz-artifacts. The repro
// command was already collapsed; this line was still printing the server layout.
func localiseArtifactPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if base, ok := customerArtifactPath(p); ok {
		return base
	}
	return p
}

func localiseRepro(cmd string) string {
	var out []string
	for _, tok := range strings.Fields(cmd) {
		out = append(out, localiseReproToken(tok))
	}
	return strings.Join(out, " ")
}

// localiseReproToken collapses a server artifact path to its file name.
// Absolute paths and data/fuzz-artifacts paths are our layout. A quoted
// relative path is the same leak: the quote used to hide it from the check.
// A tool invocation such as ./tools/check_repro is left as written.
func localiseReproToken(tok string) string {
	quote := ""
	body := tok
	if len(body) >= 2 {
		a, b := body[0], body[len(body)-1]
		if (a == '"' || a == '\'') && a == b {
			quote = body[:1]
			body = body[1 : len(body)-1]
		}
	}
	if k := strings.IndexByte(body, '='); k > 0 && !strings.Contains(body[:k], "/") {
		key, val := body[:k], body[k+1:]
		if path, ok := customerArtifactPath(val); ok {
			body = key + "=" + path
		}
	} else if path, ok := customerArtifactPath(body); ok {
		body = path
	}
	if quote != "" {
		return quote + body + quote
	}
	return body
}

func customerArtifactPath(val string) (string, bool) {
	v := strings.Trim(val, `"'`)
	if v == "" || strings.Contains(v, "://") {
		return "", false
	}
	server := strings.HasPrefix(v, "/") ||
		strings.Contains(v, "fuzz-artifacts") ||
		strings.Contains(v, "data/") ||
		strings.Contains(v, `data\`)
	if !server {
		return "", false
	}
	base := v
	if i := strings.LastIndexAny(v, `/\`); i >= 0 {
		base = v[i+1:]
	}
	if base == "" || base == "." || base == ".." {
		return "", false
	}
	return "./" + base, true
}

// badgeSeverity decides what the badge next to an explanation says.
//
// The severity label follows the campaign's semantics, while triage_class is our
// own assessment, and they disagree: a detector match on a smoke pack arrives
// labelled "high security_violation" and triaged as coverage noise. The gate has
// always ignored the label for non-crash findings (it counts crash-class only),
// so the label was scaring customers about something we do not act on either.
// The badge follows the triage class where there is one, which is what the
// explanation already tells the reader to trust.
func badgeSeverity(i fuzzProductTopIssue) string {
	switch strings.ToLower(strings.TrimSpace(i.TriageClass)) {
	case "coverage_noise":
		return "noise"
	case "sanitizer_hygiene":
		return "hygiene"
	}
	if sev := strings.ToLower(strings.TrimSpace(i.Severity)); sev != "" {
		return sev
	}
	return "info"
}
