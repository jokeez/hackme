package main

import (
	"os"
	"strings"
	"testing"
)

func TestHuntHonestyCopyDoesNotOverclaimOwnRepoOrInventoryStart(t *testing.T) {
	index, err := os.ReadFile("web/site/index.html")
	if err != nil {
		t.Fatal(err)
	}
	page := string(index)
	if strings.Contains(page, "against your own repository") {
		t.Fatal("homepage still promises Hunt budget against the customer's own repository")
	}
	if !strings.Contains(page, "catalog Hunt pool budget") {
		t.Fatal("homepage must name catalog Hunt as the pool budget")
	}
	if !strings.Contains(page, "minting hub") {
		t.Fatal("homepage Hunt copy must say the minting hub rejects customer inventory Hunt Start paths")
	}
	if !strings.Contains(page, "repo.path") || !strings.Contains(page, "git_url") {
		t.Fatal("homepage must name repo.path and git_url in the hub reject")
	}
	if !strings.Contains(page, "Compiled one-shot attach is not a Start path") {
		t.Fatal("homepage must say compiled one-shot attach is not a Start path")
	}
	if !strings.Contains(page, "Catalog Hunt remains the pool Start path") {
		t.Fatal("homepage must keep catalog Hunt as the pool Start path")
	}

	for _, path := range []string{"web/site/docs.html", "web/site/fuzz-campaigns.html"} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		site := string(raw)
		if !strings.Contains(site, "minting hub") {
			t.Fatalf("%s must say the minting hub rejects customer inventory Hunt Start paths", path)
		}
		if !strings.Contains(site, "repo.path") || !strings.Contains(site, "git_url") {
			t.Fatalf("%s must name repo.path and git_url in the hub reject", path)
		}
		if !strings.Contains(site, "Compiled one-shot attach is not a Start path") {
			t.Fatalf("%s must say compiled one-shot attach is not a Start path", path)
		}
		if !strings.Contains(site, "Catalog Hunt remains the pool Start path") {
			t.Fatalf("%s must keep catalog Hunt as the pool Start path", path)
		}
	}

	exiv, err := os.ReadFile("web/site/reports/portfolio/exiv2.html")
	if err != nil {
		t.Fatal(err)
	}
	exivHTML := string(exiv)
	if strings.Contains(exivHTML, "same path customers use") {
		t.Fatal("Exiv2 case still says inventory attach is the customer path")
	}
	if strings.Contains(exivHTML, "custom inventory works end-to-end") {
		t.Fatal("Exiv2 case still claims custom inventory works end-to-end as a customer Start path")
	}

	trap, err := os.ReadFile("web/site/reports/portfolio/traplib.html")
	if err != nil {
		t.Fatal(err)
	}
	trapHTML := string(trap)
	if strings.Contains(trapHTML, "Proves the public pool Hunt path: publish harness") {
		t.Fatal("traplib case still presents inventory harness publish as the current public pool Start path")
	}
	if strings.Contains(trapHTML, "Custom inventory harness (prebuild") {
		t.Fatal("traplib case still presents inventory attach as the current customer Start path")
	}
	if !strings.Contains(trapHTML, "not the current customer Start path") {
		t.Fatal("traplib case must say historical inventory attach is not the current customer Start path")
	}

	for _, path := range []string{"web/site/fuzz-guide.html", "web/site/developers.html"} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		page := string(raw)
		if strings.Contains(page, "A product Orders node that forwards\n        # to the hub rejects a customer filesystem path.") ||
			strings.Contains(page, "A product Orders node that forwards\n# to the hub rejects a customer filesystem path.") {
			t.Fatalf("%s still describes only the Orders hub-forward reject", path)
		}
		if !strings.Contains(page, "minting hub") {
			t.Fatalf("%s must say the minting hub rejects customer inventory Hunt Start paths", path)
		}
		if !strings.Contains(page, "repo.path") || !strings.Contains(page, "git_url") {
			t.Fatalf("%s must name repo.path and git_url in the hub reject", path)
		}
		if !strings.Contains(page, "Compiled one-shot attach is not a Start path") &&
			!strings.Contains(page, "compiled one-shot") {
			t.Fatalf("%s must say compiled one-shot attach is not a Start path", path)
		}
		if !strings.Contains(page, "Catalog Hunt remains the pool Start path") {
			t.Fatalf("%s must keep catalog Hunt as the pool Start path", path)
		}
	}

	devDocs, err := os.ReadFile("docs/DEVELOPERS_FUZZING.md")
	if err != nil {
		t.Fatal(err)
	}
	dev := string(devDocs)
	if strings.Contains(dev, "A product Orders node that forwards to the hub rejects a customer filesystem path.") {
		t.Fatal("docs/DEVELOPERS_FUZZING.md still describes only the Orders hub-forward reject")
	}
	if !strings.Contains(dev, "minting hub itself") {
		t.Fatal("docs/DEVELOPERS_FUZZING.md must say the minting hub itself rejects customer inventory Hunt Start paths")
	}
	if !strings.Contains(dev, "repo.path") || !strings.Contains(dev, "git_url") {
		t.Fatal("docs/DEVELOPERS_FUZZING.md must name repo.path and git_url in the hub reject")
	}
	if !strings.Contains(dev, "Compiled one-shot attach is not a Start path") {
		t.Fatal("docs/DEVELOPERS_FUZZING.md must say compiled one-shot attach is not a Start path")
	}
	if !strings.Contains(dev, "Catalog Hunt remains the pool Start path") {
		t.Fatal("docs/DEVELOPERS_FUZZING.md must keep catalog Hunt as the pool Start path")
	}

	guideDocs, err := os.ReadFile("docs/FUZZ_PRODUCT_GUIDE.md")
	if err != nil {
		t.Fatal(err)
	}
	guide := string(guideDocs)
	if strings.Contains(guide, "A product Orders node that forwards to the\n# hub rejects a customer inventory path") {
		t.Fatal("docs/FUZZ_PRODUCT_GUIDE.md still describes only the Orders hub-forward reject")
	}
	if !strings.Contains(guide, "minting hub itself") {
		t.Fatal("docs/FUZZ_PRODUCT_GUIDE.md must say the minting hub itself rejects customer inventory Hunt Start paths")
	}
	if !strings.Contains(guide, "repo.path") || !strings.Contains(guide, "git_url") {
		t.Fatal("docs/FUZZ_PRODUCT_GUIDE.md must name repo.path and git_url in the hub reject")
	}
	if !strings.Contains(guide, "Compiled one-shot attach is not a Start path") {
		t.Fatal("docs/FUZZ_PRODUCT_GUIDE.md must say compiled one-shot attach is not a Start path")
	}
	if !strings.Contains(guide, "Catalog Hunt remains the pool Start path") &&
		!strings.Contains(guide, "Catalog\n# Hunt remains the pool Start path") {
		t.Fatal("docs/FUZZ_PRODUCT_GUIDE.md must keep catalog Hunt as the pool Start path")
	}

	reportTpl, err := os.ReadFile("fuzz_report_html.go")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(reportTpl), "catalog or inventory harness") {
		t.Fatal("Hunt report template still presents inventory as the customer harness")
	}

	dash, err := os.ReadFile("dashboard.html")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(dash), "payer-supplied harness bytes") {
		t.Fatal("dashboard still says hunt_harness needs payer-supplied harness bytes")
	}
	if !strings.Contains(string(dash), "sj.chain_minting_hub && !sj.desktop_mode") {
		t.Fatal("dashboard pool inventory Start must fail-close on the minting hub")
	}
	if strings.Contains(string(dash), "Dig · Hunt · customer campaigns first") {
		t.Fatal("dashboard mining banner still says Dig · Hunt · customer campaigns first")
	}
	if !strings.Contains(string(dash), "catalog Hunt") || !strings.Contains(string(dash), "minting hub") {
		t.Fatal("dashboard mining banner must name catalog Hunt and the minting hub reject")
	}

	for _, path := range []string{"web/site/downloads.html", "web/site/orders.html", "web/site/fuzz-guide.html", "web/site/roadmap.html"} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		site := string(raw)
		if strings.Contains(site, "0.1.1 STABLE") {
			t.Fatalf("%s still titles or pills published 0.1.1 as STABLE", path)
		}
		if !strings.Contains(site, "Idempotency-Key") {
			t.Fatalf("%s must say published 0.1.1 omits Idempotency-Key", path)
		}
		if !strings.Contains(site, "catalog Hunt") && !strings.Contains(site, "Catalog Hunt") {
			t.Fatalf("%s must keep catalog Hunt as the pool Start path", path)
		}
	}
	dl, err := os.ReadFile("web/site/downloads.html")
	if err != nil {
		t.Fatal(err)
	}
	dlHTML := string(dl)
	if strings.Contains(dlHTML, "Hunt (Linux): <code>hunt pin</code> → <code>hunt build</code> → <code>hunt create</code>") {
		t.Fatal("downloads.html still tells customers that published 0.1.1 hunt pin/build/create is the live pool path")
	}
	if !strings.Contains(dlHTML, "live hub dashboard") {
		t.Fatal("downloads.html must name the live hub dashboard as the current hub UI")
	}

	place, err := os.ReadFile("scripts/ops/place_customer_hunt.sh")
	if err != nil {
		t.Fatal(err)
	}
	placeSh := string(place)
	if !strings.Contains(placeSh, "minting hub itself") {
		t.Fatal("place_customer_hunt.sh must say the minting hub itself rejects customer inventory Hunt")
	}
	if !strings.Contains(placeSh, "repo.path") || !strings.Contains(placeSh, "git_url") {
		t.Fatal("place_customer_hunt.sh must name repo.path and git_url in the hub reject")
	}

	for _, path := range []string{"docs/API.md", "docs/DEVELOPERS_FUZZING.md", "docs/FUZZ_ESCROW_20_80.md", "docs/design/escrow-close-v2-contract.md"} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "78e8f34b") {
			t.Fatalf("%s still cites stale hub 78e8f34b", path)
		}
		if strings.Contains(string(raw), "8415a880") {
			t.Fatalf("%s still cites stale hub 8415a880", path)
		}
		if strings.Contains(string(raw), "live hub `7b3505b1`") || strings.Contains(string(raw), "Live on hub `7b3505b1`") || strings.Contains(string(raw), "nginx on hub `7b3505b1`") {
			t.Fatalf("%s still cites stale live hub 7b3505b1", path)
		}
		if strings.Contains(string(raw), "live hub `6a0b19d9`") || strings.Contains(string(raw), "Live on hub `6a0b19d9`") || strings.Contains(string(raw), "nginx on hub `6a0b19d9`") {
			t.Fatalf("%s still cites stale live hub 6a0b19d9", path)
		}
		if strings.Contains(string(raw), "live hub `9ce45571`") || strings.Contains(string(raw), "Live on hub `9ce45571`") || strings.Contains(string(raw), "nginx on hub `9ce45571`") {
			t.Fatalf("%s still cites stale live hub 9ce45571", path)
		}
		if strings.Contains(string(raw), "live hub `82acbdf6`") || strings.Contains(string(raw), "Live on hub `82acbdf6`") || strings.Contains(string(raw), "nginx on hub `82acbdf6`") {
			t.Fatalf("%s still cites stale live hub 82acbdf6", path)
		}
		if strings.Contains(string(raw), "live hub `fa430b63`") || strings.Contains(string(raw), "Live on hub `fa430b63`") || strings.Contains(string(raw), "nginx on hub `fa430b63`") {
			t.Fatalf("%s still cites stale live hub fa430b63", path)
		}
		if strings.Contains(string(raw), "live hub `9ead406b`") || strings.Contains(string(raw), "Live on hub `9ead406b`") || strings.Contains(string(raw), "nginx on hub `9ead406b`") {
			t.Fatalf("%s still cites stale live hub 9ead406b", path)
		}
		if strings.Contains(string(raw), "live hub `42ed7a96`") || strings.Contains(string(raw), "Live on hub `42ed7a96`") || strings.Contains(string(raw), "nginx on hub `42ed7a96`") {
			t.Fatalf("%s still cites stale live hub 42ed7a96", path)
		}
		if strings.Contains(string(raw), "live hub `b2aac534`") || strings.Contains(string(raw), "Live on hub `b2aac534`") || strings.Contains(string(raw), "nginx on hub `b2aac534`") {
			t.Fatalf("%s still cites stale live hub b2aac534", path)
		}
		if strings.Contains(string(raw), "live hub `b041ee16`") || strings.Contains(string(raw), "Live on hub `b041ee16`") || strings.Contains(string(raw), "nginx on hub `b041ee16`") {
			t.Fatalf("%s still cites stale live hub b041ee16", path)
		}
		if strings.Contains(string(raw), "live hub `739947ed`") || strings.Contains(string(raw), "Live on hub `739947ed`") || strings.Contains(string(raw), "nginx on hub `739947ed`") {
			t.Fatalf("%s still cites stale live hub 739947ed", path)
		}
		if strings.Contains(string(raw), "live hub `f6947483`") || strings.Contains(string(raw), "Live on hub `f6947483`") || strings.Contains(string(raw), "nginx on hub `f6947483`") {
			t.Fatalf("%s still cites stale live hub f6947483", path)
		}
		if strings.Contains(string(raw), "live hub `ae8e1cba`") || strings.Contains(string(raw), "Live on hub `ae8e1cba`") || strings.Contains(string(raw), "nginx on hub `ae8e1cba`") {
			t.Fatalf("%s still cites stale live hub ae8e1cba", path)
		}
		if strings.Contains(string(raw), "live hub `1ef599d5`") || strings.Contains(string(raw), "Live on hub `1ef599d5`") || strings.Contains(string(raw), "nginx on hub `1ef599d5`") {
			t.Fatalf("%s still cites stale live hub 1ef599d5", path)
		}
		if strings.Contains(string(raw), "live hub `0aceee5b`") || strings.Contains(string(raw), "Live on hub `0aceee5b`") || strings.Contains(string(raw), "nginx on hub `0aceee5b`") {
			t.Fatalf("%s still cites stale live hub 0aceee5b", path)
		}
		if !strings.Contains(string(raw), "f3e40802") {
			t.Fatalf("%s must cite live hub f3e40802 for the current binary", path)
		}
	}
	for _, path := range []string{"docs/API.md", "docs/design/escrow-close-v2-contract.md"} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		doc := string(raw)
		if path == "docs/API.md" && strings.Contains(doc, "is not re-run here") {
			t.Fatal("docs/API.md still says the pending-no-escrow admin drain-read is not re-run")
		}
		if strings.Contains(doc, "after hub `0aceee5b`: public escrow GET without a token still returns 401, public pending-no-escrow still returns nginx 403, and loopback pending-no-escrow without a token still returns 401. Admin drain-read was not re-run") {
			t.Fatalf("%s still says the post-0aceee5b admin drain-read was not re-run", path)
		}
		if strings.Contains(doc, "after hub `f3e40802`: public escrow GET without a token still returns 401, public pending-no-escrow still returns nginx 403, and loopback pending-no-escrow without a token still returns 401. Admin drain-read was not re-run") {
			t.Fatalf("%s still says the post-f3e40802 admin drain-read was not re-run", path)
		}
		if !strings.Contains(doc, "hold_for_review") {
			t.Fatalf("%s must keep the pending-no-escrow hold_for_review wording", path)
		}
		if !strings.Contains(doc, "6 campaigns and 14 pending settles") && !strings.Contains(doc, "14 pending settles") {
			t.Fatalf("%s must keep the 14/6 hold inventory", path)
		}
	}

	orders, err := os.ReadFile("web/site/orders.html")
	if err != nil {
		t.Fatal(err)
	}
	ordersHTML := string(orders)
	if strings.Contains(ordersHTML, "harness binary is distributed to pool workers") {
		t.Fatal("orders.html closed-source copy still says a built harness binary goes to pool workers")
	}
	if strings.Contains(ordersHTML, "What differs after the harness exists is where that binary then runs") {
		t.Fatal("orders.html closed-source intro still implies a built harness binary is placed on workers")
	}
	if !strings.Contains(ordersHTML, "hunt_diff") || !strings.Contains(ordersHTML, "pool workers stay off") {
		t.Fatal("orders.html must keep hunt_diff pool workers off")
	}

	if strings.Contains(string(dash), "Dig on Windows · 0.1.1") {
		t.Fatal("Windows dashboard kicker still implies Windows Dig is a live pool path on 0.1.1")
	}
	if !strings.Contains(string(dash), "local Dig lab") {
		t.Fatal("Windows dashboard copy must describe local Dig lab")
	}
	if strings.Contains(string(dash), "Stable channel") {
		t.Fatal("dashboard still sells published 0.1.1 as a stable channel")
	}
	if !strings.Contains(string(dash), "published installer channel") {
		t.Fatal("dashboard must name the published installer channel")
	}

	appJS, err := os.ReadFile("web/site/assets/app.js")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(appJS), "stable channel") {
		t.Fatal("app.js still sells published 0.1.1 as a stable channel")
	}
	if !strings.Contains(string(appJS), "published installer channel") {
		t.Fatal("app.js must name the published installer channel")
	}
	if !strings.Contains(string(appJS), "not a product-stable declaration") {
		t.Fatal("app.js must say published 0.1.1 is not a product-stable declaration")
	}

	for _, path := range []string{
		"web/site/assets/news.json",
		"web/site/assets/news-feed.json",
		"web/site/assets/miner-notices.json",
		"web/site/assets/disclosure-ticker.json",
	} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		copy := string(raw)
		if strings.Contains(copy, "0.1.1 STABLE") || strings.Contains(copy, "current stable channel") {
			t.Fatalf("%s still sells published 0.1.1 as a completed stable channel", path)
		}
	}
}
