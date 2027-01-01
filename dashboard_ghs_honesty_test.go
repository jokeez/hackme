package main

import (
	"os"
	"strings"
	"testing"
)

func TestDashboardPoolHashUsesDeliveredPublicField(t *testing.T) {
	raw, err := os.ReadFile("dashboard.html")
	if err != nil {
		t.Fatal(err)
	}
	html := string(raw)
	fn := extractJSFunction(html, "poolGhFromWorkStats")
	if fn == "" {
		t.Fatal("dashboard.html must define poolGhFromWorkStats")
	}
	if !strings.Contains(fn, "pool_hashrate_gh_s_delivered") {
		t.Fatal("dashboard pool hash must read pool_hashrate_gh_s_delivered, the same public field as the site")
	}
	if strings.Contains(fn, "Number(ws.pool_hashrate_gh_s_device") || strings.Contains(fn, "ws.pool_hashrate_gh_s_device ||") {
		t.Fatal("dashboard pool hash must not read board/device Σ")
	}
	if strings.Contains(fn, "prefer board") || strings.Contains(html, "prefer board Σ") {
		t.Fatal("dashboard must not prefer board/device Σ as Pool hash")
	}
	if strings.Contains(fn, "workers[id].hashrate_gh_s") || strings.Contains(fn, "sumActiveRigsGh") {
		t.Fatal("dashboard pool hash must not sum named-fleet worker/rig cards")
	}
	if !strings.Contains(html, "Headline pool hash is verified delivered share work") {
		t.Fatal("dashboard must document that Pool hash is delivered verified share work")
	}
	if strings.Contains(html, "Pool hash (Σ GH/s)") {
		t.Fatal("dashboard must not label the public Pool hash headline as a board/device Σ")
	}
	if !strings.Contains(html, "Board GH/s") {
		t.Fatal("dashboard worker cards must label device/board GH/s separately from Pool hash")
	}
	if strings.Contains(html, "<th>Pool hashrate</th><th>Hash %</th>") {
		t.Fatal("overview worker cards must not label board/paced GH/s as Pool hashrate")
	}
	if !strings.Contains(html, "namedFleetDeclaredPaceGHS") || !strings.Contains(html, "workerCardHashrateInfo") {
		t.Fatal("dashboard must keep named-fleet board card helpers")
	}
	cardFn := extractJSFunction(html, "workerCardHashrateInfo")
	if cardFn == "" {
		t.Fatal("dashboard.html must define workerCardHashrateInfo")
	}
	if strings.Contains(cardFn, "gh = slope") {
		t.Fatal("named-fleet cards must show coordinator board/FORCE GH/s, not rewrite 0.1–0.8 pins to the attempts slope")
	}
	if !strings.Contains(html, "Declared/paced board GH/s") {
		t.Fatal("paced/forced worker cards must stay labeled as declared/paced board GH/s")
	}
	if strings.Contains(html, "GH/s fleet") {
		t.Fatal("mining pool status must not present delivered pool hash as a board/fleet Σ")
	}

	site, err := os.ReadFile("web/site/assets/app.js")
	if err != nil {
		t.Fatal(err)
	}
	src := string(site)
	if !strings.Contains(src, "pool_hashrate_gh_s_delivered") {
		t.Fatal("site homepage must read pool_hashrate_gh_s_delivered")
	}
	if strings.Contains(src, "pool_hashrate_gh_s_device) ||") {
		t.Fatal("site homepage must not prefer board/device Σ over delivered GH/s")
	}
}

func TestDashboardOverviewKPIUsesDeliveredWorkStatsNotNetworkPoll(t *testing.T) {
	raw, err := os.ReadFile("dashboard.html")
	if err != nil {
		t.Fatal(err)
	}
	html := string(raw)
	fn := extractJSFunction(html, "syncOverviewKpiCards")
	if fn == "" {
		t.Fatal("dashboard.html must define syncOverviewKpiCards")
	}
	if !strings.Contains(fn, "resolvePoolAggregateGh") {
		t.Fatal("overview Pool hashrate KPI must use the same delivered work/stats aggregate as the Pool hash strip")
	}
	if !strings.Contains(fn, "poolHashLabelFromGh") {
		t.Fatal("overview Pool hashrate KPI must format delivered GH/s with the same 1-decimal strip formatter")
	}
	if strings.Contains(fn, "fmtPoolAggHashrate(net.global_hashrate_th_s)") {
		t.Fatal("overview Pool hashrate KPI must not headline a separate network-stats poll")
	}
	if strings.Contains(fn, "pool_hashrate_gh_s_device") {
		t.Fatal("overview Pool hashrate KPI must not read board/device Σ")
	}
	refresh := extractJSFunction(html, "refreshWorkStats")
	if refresh == "" {
		t.Fatal("dashboard.html must define refreshWorkStats")
	}
	if !strings.Contains(refresh, "syncOverviewKpiCards") {
		t.Fatal("work/stats refresh must repaint the Pool hashrate KPI from the same delivered snapshot as the strip")
	}
}

func TestDashboardResolvePoolAggregateDoesNotFallBackToDeviceSum(t *testing.T) {
	raw, err := os.ReadFile("dashboard.html")
	if err != nil {
		t.Fatal(err)
	}
	fn := extractJSFunction(string(raw), "resolvePoolAggregateGh")
	if fn == "" {
		t.Fatal("dashboard.html must define resolvePoolAggregateGh")
	}
	if strings.Contains(fn, "Number((latestNetworkStats && latestNetworkStats.pool_hashrate_gh_s_device)") ||
		strings.Contains(fn, "pool_hashrate_gh_s_device ||") {
		t.Fatal("resolvePoolAggregateGh must not fall back to board/device Σ")
	}
	if !strings.Contains(fn, "pool_hashrate_gh_s_delivered") {
		t.Fatal("resolvePoolAggregateGh must use the delivered public field")
	}
}

func TestDashboardGPUCardUsesCoordinatorWorkCardNotLocalMeasured(t *testing.T) {
	raw, err := os.ReadFile("dashboard.html")
	if err != nil {
		t.Fatal(err)
	}
	html := string(raw)
	fn := extractJSFunction(html, "coordinatorWorkerGH")
	if fn == "" {
		t.Fatal("dashboard.html must define coordinatorWorkerGH")
	}
	if !strings.Contains(fn, "public_worker_id") && !strings.Contains(html, "function localWorkerStatsIds") {
		t.Fatal("GPU/pool worker GH/s must resolve the public work/stats card id")
	}
	ids := extractJSFunction(html, "localWorkerStatsIds")
	if ids == "" || !strings.Contains(ids, "public_worker_id") {
		t.Fatal("local worker lookup must include public_worker_id so redacted work/stats cards still match")
	}
	if !strings.Contains(fn, "active_rigs") {
		t.Fatal("coordinatorWorkerGH must fall back to work/stats active_rigs cards")
	}
	if strings.Contains(fn, "measured_hashrate_gh_s") {
		t.Fatal("coordinatorWorkerGH must not paint local measured GH/s as the pool worker card")
	}
}

func extractJSFunction(src, name string) string {
	needle := "function " + name + "("
	i := strings.Index(src, needle)
	if i < 0 {
		return ""
	}
	rest := src[i:]
	depth := 0
	started := false
	for j := 0; j < len(rest); j++ {
		switch rest[j] {
		case '{':
			depth++
			started = true
		case '}':
			depth--
			if started && depth == 0 {
				return rest[:j+1]
			}
		}
	}
	return rest
}
