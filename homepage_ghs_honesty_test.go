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
}
