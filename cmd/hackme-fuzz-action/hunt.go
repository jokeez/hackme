package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"
)

const (
	modeHuntRegress = "hunt-regress"

	// Hunt CI replay is synchronous on the node. The node wall is at most
	// five minutes plus a short harness rebuild; keep the HTTP client above
	// that so a slow replay is not mistaken for a node outage.
	huntReplayTimeout = 6 * time.Minute
)

var baselineIDRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

// huntMarker keeps the Hunt regression verdict in its own sticky comment.
const huntMarker = "<!-- hackme-fuzz-action:hunt -->"

const huntSmokeNote = "CLEAN is frozen-corpus smoke of the replayed inputs, not a proof that this repository is safe."

type ciHuntBody struct {
	BaselineID string `json:"baseline_id"`
	Title      string `json:"title,omitempty"`
	Label      string `json:"label"`
}

type ciHuntResp struct {
	OK              bool    `json:"ok"`
	CampaignID      string  `json:"campaign_id"`
	ReportToken     string  `json:"customer_report_token"`
	BaselineID      string  `json:"baseline_id"`
	NewCrashes      int     `json:"new_crashes"`
	KnownCrashes    int     `json:"known_crashes"`
	Complete        bool    `json:"complete"`
	PoolDistributed bool    `json:"pool_distributed"`
	BudgetHMC       float64 `json:"budget_hmc"`
	AssuranceNote   string  `json:"assurance_note"`
	Replayed        int     `json:"replayed"`
}

func normalizeBaselineID(raw string) (string, error) {
	id := strings.ToLower(strings.TrimSpace(raw))
	if !baselineIDRE.MatchString(id) || strings.Contains(id, "..") {
		return "", usageErr("baseline-id %q: use [a-z0-9._-], max 64", raw)
	}
	return id, nil
}

func huntBody(baselineID, title, label string) (ciHuntBody, error) {
	id, err := normalizeBaselineID(baselineID)
	if err != nil {
		return ciHuntBody{}, err
	}
	return ciHuntBody{BaselineID: id, Title: strings.TrimSpace(title), Label: ciLabel(label)}, nil
}

// publishHuntRegress starts one frozen-corpus replay. One attempt only: a
// timeout after the node accepted the request would otherwise start a second
// replay and burn another CI cap slot. The call is unpaid (budget_hmc=0) but
// it is still a node-side Hunt, so fork PRs never reach this function.
func publishHuntRegress(ctx context.Context, c *gateClient, ciToken string, body ciHuntBody) (*ciHuntResp, error) {
	tok := strings.TrimSpace(ciToken)
	if tok == "" {
		return nil, usageErr("CI token missing: set %s", ciTokenEnv)
	}
	if strings.ContainsAny(tok, "\r\n") {
		return nil, usageErr("CI token contains a line break")
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	u := *c.base
	u.Path = c.base.Path + "/api/ci/hunt"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hackme-CI-Token", tok)
	res, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("POST /api/ci/hunt: %v (not retried: the replay may or may not have started, check the node)", err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, maxAPIBody+1))
	if err != nil {
		return nil, fmt.Errorf("POST /api/ci/hunt: %v", err)
	}
	if res.StatusCode >= 300 && res.StatusCode < 400 {
		return nil, fmt.Errorf("POST /api/ci/hunt: HTTP %d redirect refused (token is never sent cross-origin)", res.StatusCode)
	}
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("POST /api/ci/hunt: HTTP %d %s", res.StatusCode, shortText(b, 300))
	}
	if len(b) > maxAPIBody {
		return nil, fmt.Errorf("POST /api/ci/hunt: response larger than %d bytes", maxAPIBody)
	}
	var out ciHuntResp
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, fmt.Errorf("POST /api/ci/hunt: bad JSON: %v", err)
	}
	if !campaignIDRE.MatchString(out.CampaignID) || strings.Contains(out.CampaignID, "..") {
		return nil, fmt.Errorf("POST /api/ci/hunt: unexpected campaign_id %q", shortText([]byte(out.CampaignID), 80))
	}
	if strings.TrimSpace(out.ReportToken) == "" || strings.ContainsAny(out.ReportToken, "\r\n") {
		return nil, fmt.Errorf("POST /api/ci/hunt: no usable report token in the response")
	}
	if !out.Complete {
		return nil, fmt.Errorf("POST /api/ci/hunt: replay incomplete")
	}
	if out.PoolDistributed || out.BudgetHMC != 0 {
		return nil, fmt.Errorf("POST /api/ci/hunt: node returned a paid or pooled Hunt; refusing")
	}
	return &out, nil
}

func huntAPIClient(baseURL string) (*gateClient, error) {
	c, err := newAPIClient(baseURL)
	if err != nil {
		return nil, err
	}
	c.http.Timeout = huntReplayTimeout
	return c, nil
}

func runHuntRegress(g GateOptions, baselineID, title, label, publishLabel, markdownOut, githubOutput string, stdout, stderr io.Writer) int {
	if err := checkPublishAllowed(PublishGuard{
		Event:        os.Getenv("GITHUB_EVENT_NAME"),
		RefType:      os.Getenv("GITHUB_REF_TYPE"),
		RefProtected: os.Getenv("HFA_REF_PROTECTED"),
		PRLabels:     os.Getenv("HFA_PR_LABELS"),
		PublishLabel: publishLabel,
		HeadRepo:     os.Getenv("HFA_HEAD_REPO"),
		BaseRepo:     os.Getenv("HFA_BASE_REPO"),
	}); err != nil {
		fmt.Fprintln(stderr, "error:", strings.Replace(err.Error(), "publish", "hunt-regress", 1))
		return 2
	}
	if strings.TrimSpace(os.Getenv(ciTokenEnv)) == "" {
		fmt.Fprintf(stderr, "error: hunt-regress needs %s (scoped Orders CI token)\n", ciTokenEnv)
		return 2
	}
	body, err := huntBody(baselineID, title, label)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 2
	}
	if err := validateGateTiming(g); err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 2
	}
	api, err := huntAPIClient(g.BaseURL)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 2
	}

	pctx, pcancel := context.WithTimeout(context.Background(), huntReplayTimeout)
	defer pcancel()
	created, err := publishHuntRegress(pctx, api, os.Getenv(ciTokenEnv), body)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		if errors.Is(err, errUsage) {
			return 2
		}
		return 1
	}
	fmt.Fprintf(stdout, "hunt regression %s replayed baseline %s (%d inputs, new crash-class %d)\n",
		created.CampaignID, created.BaselineID, created.Replayed, created.NewCrashes)
	fmt.Fprintln(stdout, huntSmokeNote)
	if githubOutput != "" {
		if err := appendFile(githubOutput, func(w io.Writer) error {
			return writeOutputs(w, [][2]string{{"campaign-id", created.CampaignID}})
		}); err != nil {
			fmt.Fprintln(stderr, "error: write outputs:", err)
			return 1
		}
	}
	g.CampaignID = created.CampaignID
	g.Token = created.ReportToken
	return runHuntGate(g, created, markdownOut, githubOutput, stdout, stderr)
}

func runHuntGate(g GateOptions, created *ciHuntResp, markdownOut, githubOutput string, stdout, stderr io.Writer) int {
	if err := validateGateTiming(g); err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 2
	}
	c, err := newGateClient(g)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 2
	}
	res, err := WaitGate(context.Background(), c, g)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	if created != nil && created.NewCrashes > 0 {
		res.Pass = false
		res.Reasons = append(res.Reasons, fmt.Sprintf("new crash-class buckets: %d", created.NewCrashes))
	}
	b, _ := json.MarshalIndent(res, "", "  ")
	_, _ = stdout.Write(append(b, '\n'))
	if markdownOut != "" {
		if err := os.WriteFile(markdownOut, []byte(RenderHuntMarkdown(res, created)), 0o644); err != nil {
			fmt.Fprintln(stderr, "error: write markdown:", err)
			return 1
		}
	}
	if githubOutput != "" {
		if err := appendFile(githubOutput, func(w io.Writer) error { return writeOutputs(w, GateOutputs(res)) }); err != nil {
			fmt.Fprintln(stderr, "error: write outputs:", err)
			return 1
		}
	}
	if !res.OK() {
		fmt.Fprintln(stderr, "hunt regression gate did not pass:", strings.Join(res.Reasons, "; "))
		return 1
	}
	return 0
}
