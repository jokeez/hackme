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
}
