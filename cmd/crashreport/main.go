// Command crashreport renders a sanitizer report as text or HTML.
//
// It exists so a finding can be explained outside a hunt: replaying a stored
// artifact, preparing an upstream disclosure, or regenerating the example on the
// site. The HTML it emits is a fragment plus a stylesheet; -page wraps it.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"

	"hackme/internal/crashexplain"
)

func main() {
	var (
		sanPath = flag.String("sanitizer", "", "file holding the sanitizer output (default stdin)")
		inPath  = flag.String("input", "", "file holding the reproducing input")
		root    = flag.String("source", "", "checkout the target was built from")
		target  = flag.String("target", "", "target id")
		repo    = flag.String("repo", "", "upstream repository url")
		commit  = flag.String("commit", "", "upstream revision the finding reproduces on")
		status  = flag.String("status", "", "badge: fixed, reported, closed, hold")
		heading = flag.String("heading", "", "override the generated heading")
		repro   = flag.String("repro", "", "command that reproduces it")
		ctxN    = flag.Int("context", 3, "source lines either side of the fault")
		asHTML  = flag.Bool("html", false, "emit an HTML fragment")
		asPage  = flag.Bool("page", false, "emit a standalone HTML page")
		withRaw = flag.Bool("raw", false, "include the verbatim sanitizer output")
		cssOnly = flag.Bool("css", false, "print the stylesheet and exit")
	)
	flag.Parse()

	if *cssOnly {
		fmt.Print(crashexplain.CSS)
		return
	}

	san, err := readAll(*sanPath)
	if err != nil {
		die("sanitizer output: %v", err)
	}
	var input []byte
	if *inPath != "" {
		if input, err = os.ReadFile(*inPath); err != nil {
			die("input: %v", err)
		}
	}

	e := crashexplain.Explain(string(san), crashexplain.Options{SourceRoot: *root})
	ro := crashexplain.ReportOptions{
		Target: *target, Repo: *repo, Input: input,
		Repro: *repro, Context: *ctxN, SourceRoot: *root,
	}

	switch {
	case *asHTML || *asPage:
		ho := crashexplain.HTMLOptions{ReportOptions: ro, Heading: *heading, Status: *status, Commit: *commit}
		if *withRaw {
			ho.RawOutput = string(san)
		}
		frag := e.HTML(ho)
		if *asPage {
			title := *heading
			if title == "" {
				title = *target + " — crash report"
			}
			fmt.Printf(`<!doctype html>
<html lang="en"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>%s</title>
<style>body{margin:0;padding:2rem 1rem;background:#060d16;min-width:0}
main{max-width:52rem;margin:0 auto;min-width:0}%s</style>
</head><body><main>%s</main></body></html>
`, escape(title), crashexplain.CSS, frag)
			return
		}
		fmt.Print(frag)
	default:
		fmt.Print(e.Report(ro))
	}
}

func readAll(p string) ([]byte, error) {
	if p == "" || p == "-" {
		return io.ReadAll(os.Stdin)
	}
	return os.ReadFile(p)
}

func escape(s string) string {
	r := ""
	for _, c := range s {
		switch c {
		case '<':
			r += "&lt;"
		case '>':
			r += "&gt;"
		case '&':
			r += "&amp;"
		default:
			r += string(c)
		}
	}
	return r
}

func die(f string, a ...any) {
	fmt.Fprintf(os.Stderr, "crashreport: "+f+"\n", a...)
	os.Exit(1)
}
