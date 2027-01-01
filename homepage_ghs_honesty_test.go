package main

import (
	"os"
	"strings"
	"testing"
)

func TestHomepagePoolTableDoesNotCallShareRateDifficulty(t *testing.T) {
	html, err := os.ReadFile("web/site/index.html")
	if err != nil {
		t.Fatal(err)
	}
	page := string(html)
	if strings.Contains(page, "<th>Difficulty</th>") {
		t.Fatal("homepage still labels the delivered GH/s cell as Difficulty")
	}
	if !strings.Contains(page, "<th>Share rate</th>") {
		t.Fatal("homepage pool table must label the delivered GH/s cell as Share rate")
	}
	js, err := os.ReadFile("web/site/assets/app.js")
	if err != nil {
		t.Fatal(err)
	}
	src := string(js)
	if !strings.Contains(src, "pool_hashrate_gh_s_delivered") {
		t.Fatal("homepage must keep reading delivered verified shares")
	}
	if !strings.Contains(src, "Delivered verified share work") {
		t.Fatal("homepage share-rate cell must say it is delivered verified share work")
	}
	if strings.Contains(src, "if (gh >= 1) return `${gh.toFixed(2)} GH/s`;") {
		t.Fatal("homepage pool table GH/s must use the same 1-decimal headline as the hero")
	}
	if !strings.Contains(src, `gh.toFixed(1)`) {
		t.Fatal("homepage hero/pool table must keep the 1-decimal GH/s headline")
	}
}

func TestHomepageTickerUsesSameDeliveredGHAsHero(t *testing.T) {
	ticker, err := os.ReadFile("web/site/assets/disclosure-ticker.js")
	if err != nil {
		t.Fatal(err)
	}
	src := string(ticker)
	if !strings.Contains(src, "/pool/coordinator/api/work/stats") {
		t.Fatal("homepage ticker must read coordinator work/stats, the same source as the hero")
	}
	if !strings.Contains(src, "pool_hashrate_gh_s_delivered") {
		t.Fatal("homepage ticker must headline delivered verified shares")
	}
	if strings.Contains(src, "fmtHashrate(pool.hashrate)") || strings.Contains(src, "fmtHashrate(state.pool.hashrate)") {
		t.Fatal("homepage ticker must not format MiningPoolStats H/s independently of the hero")
	}
	if strings.Contains(src, "pool_hashrate_gh_s_device") {
		t.Fatal("homepage ticker must not headline board/device Σ")
	}
	hero, err := os.ReadFile("web/site/assets/app.js")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(hero), `coordinatorApi("/api/work/stats")`) {
		t.Fatal("homepage hero must keep reading coordinator work/stats")
	}
	if !strings.Contains(string(hero), "pool_hashrate_gh_s_delivered") {
		t.Fatal("homepage hero must keep reading delivered verified shares")
	}
	if !strings.Contains(src, "catch") {
		t.Fatal("homepage ticker fetchStats must catch thrown fetches")
	}
	shared, err := os.ReadFile("web/site/assets/delivered-ghs.js")
	if err != nil {
		t.Fatal("homepage ticker/hero/coins must share delivered-ghs.js")
	}
	if !strings.Contains(string(shared), "pool_hashrate_gh_s_delivered") {
		t.Fatal("shared delivered poller must read pool_hashrate_gh_s_delivered")
	}
	if !strings.Contains(string(hero), "HackMeDeliveredGHS") {
		t.Fatal("homepage hero must read the shared delivered GH/s snapshot")
	}
	sharedSrc := string(shared)
	if !strings.Contains(sharedSrc, "POLL_MS") || !strings.Contains(sharedSrc, "refresh()") {
		t.Fatal("shared delivered cache must keep refreshing instead of serving one snapshot forever")
	}
	index, err := os.ReadFile("web/site/index.html")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(index), "delivered-ghs.js?v=20270101ghs") {
		t.Fatal("homepage must load the shared delivered GH/s poller")
	}
	if strings.Contains(string(hero), "paintPoolRow(cache, { degraded: true })") ||
		strings.Contains(string(hero), "paintPoolRow(cached, { degraded: true })") {
		t.Fatal("homepage first paint must not headline cached GH/s before delivered work/stats")
	}
	if !strings.Contains(string(hero), "cacheWithoutHeadlineGHS") {
		t.Fatal("homepage must hide cached GH/s until delivered work/stats is known")
	}
	if strings.Contains(string(index), `href="/pool/coordinator/api/pool/stats"`) {
		t.Fatal("homepage public hashrate API link must point at work/stats delivered, not pool/stats")
	}
	if !strings.Contains(string(index), `href="/pool/coordinator/api/work/stats"`) {
		t.Fatal("homepage public hashrate API link must name coordinator work/stats")
	}
}

func TestCoinsPageUsesSameDeliveredGHAsHero(t *testing.T) {
	js, err := os.ReadFile("web/site/assets/coins-page.js")
	if err != nil {
		t.Fatal(err)
	}
	src := string(js)
	if !strings.Contains(src, "/pool/coordinator/api/work/stats") {
		t.Fatal("coins page must read coordinator work/stats, the same source as the hero")
	}
	if !strings.Contains(src, "pool_hashrate_gh_s_delivered") {
		t.Fatal("coins page must headline delivered verified shares")
	}
	if strings.Contains(src, "pool.hashrate") || strings.Contains(src, "fmtHash(hash)") {
		t.Fatal("coins page must not format MiningPoolStats H/s independently of the hero")
	}
	if strings.Contains(src, "toFixed(2) + \" GH/s\"") {
		t.Fatal("coins page GH/s must use the same 1-decimal headline as the hero")
	}
	if strings.Contains(src, "pool_hashrate_gh_s_device") {
		t.Fatal("coins page must not headline board/device Σ")
	}
	if !strings.Contains(src, "HackMeDeliveredGHS") {
		t.Fatal("coins page must read the shared delivered GH/s snapshot")
	}
	html, err := os.ReadFile("web/site/coins.html")
	if err != nil {
		t.Fatal(err)
	}
	page := string(html)
	if strings.Contains(page, "app.js?v=20261024eco1") {
		t.Fatal("coins.html must cache-bust app.js to the current GH/s JS version")
	}
	if !strings.Contains(page, "app.js?v=20270101ghs") {
		t.Fatal("coins.html must load app.js at the current GH/s JS version")
	}
	if !strings.Contains(page, "delivered-ghs.js?v=20270101ghs") {
		t.Fatal("coins.html must load the shared delivered GH/s poller")
	}
	coins, err := os.ReadFile("web/site/assets/ecosystem-coins.json")
	if err != nil {
		t.Fatal(err)
	}
	coinJSON := string(coins)
	if strings.Contains(coinJSON, `"pool": "https://hackme.tech/pool/coordinator/api/pool/stats"`) {
		t.Fatal("coin cards must not present pool/stats as the public hashrate link")
	}
	if !strings.Contains(coinJSON, `"pool": "https://hackme.tech/pool/coordinator/api/work/stats"`) {
		t.Fatal("coin cards must point the displayed pool hashrate link at work/stats")
	}
}
