package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExplorerLitePoolHashUsesDeliveredNotDeviceSum(t *testing.T) {
	raw, err := os.ReadFile("web/site/assets/explorer-lite.js")
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	if !strings.Contains(src, "pool_hashrate_gh_s_delivered") {
		t.Fatal("explorer-lite must read delivered verified shares")
	}
	if strings.Contains(src, "pool_hashrate_gh_s_device") {
		t.Fatal("explorer-lite must not publish board/device Σ as pool hash")
	}
	if strings.Contains(src, "toFixed(3)") {
		t.Fatal("explorer-lite pool hash must use the same 1-decimal delivered headline as the homepage")
	}
	if !strings.Contains(src, "HackMeDeliveredGHS") {
		t.Fatal("explorer-lite must read the shared delivered GH/s snapshot")
	}
	if !strings.Contains(src, "/pool/coordinator/api/work/stats") {
		t.Fatal("explorer-lite must keep coordinator work/stats as the delivered GH/s source")
	}
	html, err := os.ReadFile("web/site/explorer-lite.html")
	if err != nil {
		t.Fatal(err)
	}
	page := string(html)
	if !strings.Contains(page, "delivered-ghs.js?v=20270101ghs") {
		t.Fatal("explorer-lite.html must load the shared delivered GH/s poller")
	}
	if !strings.Contains(page, "explorer-lite.js?v=20270101min") {
		t.Fatal("explorer-lite.html must cache-bust explorer-lite.js to the current GH/s JS version")
	}
	if !strings.Contains(page, "GH/s = delivered verified shares (~10m)") {
		t.Fatal("explorer-lite.html must say public GH/s is delivered verified shares (~10m)")
	}
	if strings.Contains(page, "pool_hashrate_gh_s_device") {
		t.Fatal("explorer-lite.html must not headline board/device Σ")
	}
	if strings.Contains(src, "return lastPoolStats") {
		t.Fatal("explorer-lite must not headline pool/stats when work/stats delivered is missing")
	}
	ticker, err := os.ReadFile("web/site/assets/disclosure-ticker.json")
	if err != nil {
		t.Fatal(err)
	}
	copy := string(ticker)
	if strings.Contains(copy, "blake3_pow_ghs") {
		t.Fatal("explorer/site ticker copy still claims public GH/s is blake3_pow_ghs")
	}
	if !strings.Contains(copy, "delivered verified shares") {
		t.Fatal("explorer/site ticker copy must say public GH/s is delivered verified shares")
	}
}

func TestNewsAndMinerNoticesDoNotHeadlineBlake3PowGHS(t *testing.T) {
	notices, err := os.ReadFile("web/site/assets/miner-notices.json")
	if err != nil {
		t.Fatal(err)
	}
	noticeCopy := string(notices)
	if strings.Contains(noticeCopy, "blake3_pow_ghs") {
		t.Fatal("miner notices still present blake3_pow_ghs as the public pool GH/s")
	}
	if !strings.Contains(noticeCopy, "delivered verified shares") {
		t.Fatal("miner notices must say public pool GH/s is delivered verified shares")
	}
	for _, path := range []string{
		"web/site/assets/news.json",
		"web/site/assets/news-feed.json",
		"web/site/assets/news-display.json",
		"web/site/assets/news-display-00.json",
		"web/site/news.xml",
	} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		copy := string(raw)
		if strings.Contains(copy, "Pool GH/s is blake3_pow_ghs") ||
			strings.Contains(copy, "Pool hashrate kind is blake3_pow_ghs") ||
			strings.Contains(copy, "Dashboard/site must show blake3_pow_ghs") ||
			strings.Contains(copy, "GH/s = **blake3_pow_ghs**") ||
			strings.Contains(copy, "SHARE_STRICT share-PPS · blake3_pow_ghs") {
			t.Fatalf("%s still presents blake3_pow_ghs as the current public pool hashrate", path)
		}
	}
	display, err := os.ReadFile("web/site/assets/news-display-00.json")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(display), "Current public pool GH/s is delivered verified shares") {
		t.Fatal("news display must say current public pool GH/s is delivered verified shares")
	}
}

func TestNewsAndCoinPagesUseSameDeliveredGHCache(t *testing.T) {
	news, err := os.ReadFile("web/site/news.html")
	if err != nil {
		t.Fatal(err)
	}
	newsPage := string(news)
	if !strings.Contains(newsPage, "delivered-ghs.js?v=20270101ghs") {
		t.Fatal("news.html must load the shared delivered GH/s poller")
	}
	if !strings.Contains(newsPage, "app.js?v=20270101min") {
		t.Fatal("news.html must cache-bust app.js to the current GH/s JS version")
	}
	app, err := os.ReadFile("web/site/assets/app.js")
	if err != nil {
		t.Fatal(err)
	}
	src := string(app)
	if !strings.Contains(src, "news-health-hashrate") {
		t.Fatal("news health snapshot must keep a pool hashrate headline")
	}
	if !strings.Contains(src, "HackMeDeliveredGHS") {
		t.Fatal("news health must read the shared delivered GH/s snapshot")
	}
	for _, page := range []string{"web/site/coin-hmc.html", "web/site/fuzz-marketplace.html"} {
		raw, err := os.ReadFile(page)
		if err != nil {
			t.Fatal(err)
		}
		html := string(raw)
		if strings.Contains(html, "app.js?v=20261024eco1") {
			t.Fatalf("%s must cache-bust app.js to the current GH/s JS version", page)
		}
		if !strings.Contains(html, "app.js?v=20270101min") {
			t.Fatalf("%s must load app.js at the current GH/s JS version", page)
		}
		if !strings.Contains(html, "delivered-ghs.js?v=20270101ghs") {
			t.Fatalf("%s must load the shared delivered GH/s poller", page)
		}
	}
}

func TestInnerPagesCacheBustAppJSAndContactHashrateLink(t *testing.T) {
	stale := []string{
		"app.js?v=20260914dev1",
		"app.js?v=20261024plain1",
		"app.js?v=20261015site1",
		"app.js?v=20261222v011",
	}
	err := filepath.WalkDir("web/site", func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".html") {
			return nil
		}
		raw, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		html := string(raw)
		if !strings.Contains(html, "site-shell.js") || !strings.Contains(html, "app.js?v=") {
			return nil
		}
		for _, ver := range stale {
			if strings.Contains(html, ver) {
				t.Fatalf("%s still loads stale app.js cache-bust %s while showing the public ticker", path, ver)
			}
		}
		if !strings.Contains(html, "app.js?v=20270101min") {
			t.Fatalf("%s must cache-bust app.js to the current GH/s JS version", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	contacts, err := os.ReadFile("web/site/contacts.html")
	if err != nil {
		t.Fatal(err)
	}
	page := string(contacts)
	if strings.Contains(page, "https://hackme.tech/pool/coordinator/api/pool/stats") {
		t.Fatal("contacts official pool stats card must not present pool/stats as the public hashrate headline")
	}
	if !strings.Contains(page, "https://hackme.tech/pool/coordinator/api/work/stats") {
		t.Fatal("contacts official pool stats card must point the displayed hashrate link at work/stats")
	}
}
