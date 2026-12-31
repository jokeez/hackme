package main

import (
	"os"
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
	if !strings.Contains(page, "explorer-lite.js?v=20270101ghs") {
		t.Fatal("explorer-lite.html must cache-bust explorer-lite.js to the current GH/s JS version")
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
	if !strings.Contains(newsPage, "app.js?v=20270101ghs") {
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
		if !strings.Contains(html, "app.js?v=20270101ghs") {
			t.Fatalf("%s must load app.js at the current GH/s JS version", page)
		}
		if !strings.Contains(html, "delivered-ghs.js?v=20270101ghs") {
			t.Fatalf("%s must load the shared delivered GH/s poller", page)
		}
	}
}
