package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"strings"
)

func doHunt(base string, args []string) error {
	adm := adminToken()
	if adm == "" {
		return fmt.Errorf("HACKME_ADMIN_TOKEN required for hunt commands")
	}
	if len(args) < 1 {
		//lint:ignore ST1005 usage line: the trailing ellipsis is the convention, not stray punctuation
		return fmt.Errorf("usage: hackme-fuzzing hunt pin|inventory|template|build|create|pack-suggest|packages|targets ...")
	}
	switch args[0] {
	case "packages":
		b, code, err := apiDoAdmin(base, adm, http.MethodGet, "/api/hunt/packages", nil)
		if err != nil {
			return err
		}
		if code != http.StatusOK {
			return fmt.Errorf("GET /api/hunt/packages HTTP %d: %s", code, strings.TrimSpace(string(b)))
		}
		fmt.Println(string(prettyJSON(b)))
		return nil
	case "targets":
		b, code, err := apiDoAdmin(base, adm, http.MethodGet, "/api/hunt/targets", nil)
		if err != nil {
			return err
		}
		if code != http.StatusOK {
			return fmt.Errorf("GET /api/hunt/targets HTTP %d: %s", code, strings.TrimSpace(string(b)))
		}
		fmt.Println(string(prettyJSON(b)))
		return nil
	case "pin":
		fs := flag.NewFlagSet("hunt-pin", flag.ExitOnError)
		path := fs.String("path", "", "local repo path")
		gitURL := fs.String("git-url", "", "https:// or git@ clone URL")
		ref := fs.String("ref", "main", "git ref")
		_ = fs.Parse(args[1:])
		body, _ := json.Marshal(map[string]string{
			"path":    strings.TrimSpace(*path),
			"git_url": strings.TrimSpace(*gitURL),
			"ref":     strings.TrimSpace(*ref),
		})
		b, code, err := apiDoAdmin(base, adm, http.MethodPost, "/api/hunt/repo/pin", body)
		if err != nil {
			return err
		}
		if code != http.StatusOK {
			return fmt.Errorf("POST /api/hunt/repo/pin HTTP %d: %s", code, strings.TrimSpace(string(b)))
		}
		fmt.Println(string(prettyJSON(b)))
		return nil
	case "inventory":
		fs := flag.NewFlagSet("hunt-inventory", flag.ExitOnError)
		path := fs.String("path", "", "repo root to scan")
		maxFiles := fs.Int("max-files", 400, "max source files")
		_ = fs.Parse(args[1:])
		if strings.TrimSpace(*path) == "" {
			return fmt.Errorf("hunt inventory requires --path")
		}
		body, _ := json.Marshal(map[string]any{
			"path":      strings.TrimSpace(*path),
			"max_files": *maxFiles,
		})
		b, code, err := apiDoAdmin(base, adm, http.MethodPost, "/api/hunt/inventory", body)
		if err != nil {
			return err
		}
		if code != http.StatusOK {
			return fmt.Errorf("POST /api/hunt/inventory HTTP %d: %s", code, strings.TrimSpace(string(b)))
		}
		fmt.Println(string(prettyJSON(b)))
		return nil
	case "pack-suggest", "suggest":
		fs := flag.NewFlagSet("hunt-pack-suggest", flag.ExitOnError)
		sourceRel := fs.String("source", "", "relative source path for heuristics")
		path := fs.String("path", "", "absolute file path to read sample from")
		_ = fs.Parse(args[1:])
		if strings.TrimSpace(*sourceRel) == "" && strings.TrimSpace(*path) == "" {
			return fmt.Errorf("hunt pack-suggest requires --source or --path")
		}
		body, _ := json.Marshal(map[string]string{
			"source_rel": strings.TrimSpace(*sourceRel),
			"path":       strings.TrimSpace(*path),
		})
		b, code, err := apiDoAdmin(base, adm, http.MethodPost, "/api/hunt/pack-suggest", body)
		if err != nil {
			return err
		}
		if code != http.StatusOK {
			return fmt.Errorf("POST /api/hunt/pack-suggest HTTP %d: %s", code, strings.TrimSpace(string(b)))
		}
		fmt.Println(string(prettyJSON(b)))
		return nil
	case "template", "template-preview":
		fs := flag.NewFlagSet("hunt-template", flag.ExitOnError)
		pinPath := fs.String("pin-path", "", "pinned repo path from hunt pin")
		sourceRel := fs.String("source", "", "source file relative to pin")
		repoPath := fs.String("repo-path", "", "pin local path inline")
		gitURL := fs.String("git-url", "", "pin git URL inline")
		ref := fs.String("ref", "main", "git ref")
		_ = fs.Parse(args[1:])
		payload := map[string]any{
			"pin_path":   strings.TrimSpace(*pinPath),
			"source_rel": strings.TrimSpace(*sourceRel),
		}
		if strings.TrimSpace(*repoPath) != "" || strings.TrimSpace(*gitURL) != "" {
			payload["repo"] = map[string]string{
				"path":    strings.TrimSpace(*repoPath),
				"git_url": strings.TrimSpace(*gitURL),
				"ref":     strings.TrimSpace(*ref),
			}
		}
		if payload["source_rel"] == "" {
			return fmt.Errorf("hunt template requires --source")
		}
		b, code, err := apiDoAdmin(base, adm, http.MethodPost, "/api/hunt/template/preview", mustJSON(payload))
		if err != nil {
			return err
		}
		if code != http.StatusOK {
			return fmt.Errorf("POST /api/hunt/template/preview HTTP %d: %s", code, strings.TrimSpace(string(b)))
		}
		fmt.Println(string(prettyJSON(b)))
		return nil
	case "build":
		fs := flag.NewFlagSet("hunt-build", flag.ExitOnError)
		sourceRel := fs.String("source", "", "inventory source relative path")
		repoPath := fs.String("repo-path", "", "pinned local path")
		gitURL := fs.String("git-url", "", "git clone URL")
		ref := fs.String("ref", "main", "git ref")
		templateAccept := fs.Bool("template-accept", false, "wrap stdin driver when LLVMFuzzerTestOneInput missing")
		_ = fs.Parse(args[1:])
		if strings.TrimSpace(*sourceRel) == "" {
			return fmt.Errorf("hunt build requires --source")
		}
		payload := map[string]any{
			"source_rel":      strings.TrimSpace(*sourceRel),
			"template_accept": *templateAccept,
		}
		if strings.TrimSpace(*repoPath) != "" || strings.TrimSpace(*gitURL) != "" {
			payload["repo"] = map[string]string{
				"path":    strings.TrimSpace(*repoPath),
				"git_url": strings.TrimSpace(*gitURL),
				"ref":     strings.TrimSpace(*ref),
			}
		}
		b, code, err := apiDoAdmin(base, adm, http.MethodPost, "/api/hunt/harness/build", mustJSON(payload))
		if err != nil {
			return err
		}
		if code != http.StatusOK {
			return fmt.Errorf("POST /api/hunt/harness/build HTTP %d: %s", code, strings.TrimSpace(string(b)))
		}
		fmt.Println(string(prettyJSON(b)))
		return nil
	case "create":
		fs := flag.NewFlagSet("hunt-create", flag.ExitOnError)
		pkg := fs.String("package", "hunt_lite", "hunt_lite|hunt_standard|hunt_heavy|hunt_msan|hunt_harness|hunt_diff")
		title := fs.String("title", "", "campaign title")
		targetID := fs.String("target", "", "catalog target id")
		sourceRel := fs.String("source", "", "inventory source relative path")
		repoPath := fs.String("repo-path", "", "local repo for inventory")
		gitURL := fs.String("git-url", "", "git repo for inventory")
		ref := fs.String("ref", "main", "git ref")
		commit := fs.String("commit", "", "hunt_harness: full 40-hex commit pin")
		targetDesc := fs.String("target-desc", "", "hunt_harness: job label, not a synthesizer")
		synthInclude := fs.String("synth-include", "", "hunt_harness/hunt_diff: header relative to the pin")
		synthSymbol := fs.String("synth-symbol", "", "hunt_harness/hunt_diff: C function to call")
		synthShape := fs.String("synth-shape", "", "bytes_size or bytes_size_cstr")
		family := fs.String("family", "", "hunt_diff: target family label")
		leftCommit := fs.String("left-commit", "", "hunt_diff: full 40-hex left pin")
		rightCommit := fs.String("right-commit", "", "hunt_diff: full 40-hex right pin")
		leftTarget := fs.String("left-target", "", "hunt_diff: left catalog target id")
		rightTarget := fs.String("right-target", "", "hunt_diff: right catalog target id")
		leftSource := fs.String("left-source", "", "hunt_diff: harness source on the left pin")
		rightSource := fs.String("right-source", "", "hunt_diff: harness source on the right pin")
		var inputHex huntHexFlag
		fs.Var(&inputHex, "input-hex", "hunt_diff: frozen input as hex; repeat once per input")
		budgetHMC := fs.Float64("budget-hmc", 0, "override budget HMC")
		pool := fs.Bool("pool", true, "pool distributed shards")
		templateAccept := fs.Bool("template-accept", false, "template Accept for inventory build")
		status := fs.String("status", "running", "planned|running")
		campaignIDFlag := fs.String("id", "", "client-stable campaign id (reuse on retry)")
		idemFlag := fs.String("idempotency-key", "", "Idempotency-Key reused on retry")
		_ = fs.Parse(args[1:])
		poolDistributed, poolErr := huntCreatePoolDistributed(*pkg, *pool)
		if poolErr != nil {
			return poolErr
		}
		campaignID, idemKey := huntCreateIdentity(*campaignIDFlag, *idemFlag, strings.TrimSpace(*title), strings.TrimSpace(*pkg), strings.TrimSpace(*targetID), strings.TrimSpace(*sourceRel), strings.TrimSpace(*repoPath), strings.TrimSpace(*gitURL), strings.TrimSpace(*ref), strings.TrimSpace(*commit), strings.TrimSpace(*leftCommit), strings.TrimSpace(*rightCommit), strings.TrimSpace(*synthInclude), strings.TrimSpace(*synthSymbol), strings.TrimSpace(*synthShape), strings.TrimSpace(*family), strings.Join(inputHex, ","))
		payload := map[string]any{
			"id":               campaignID,
			"package":          strings.TrimSpace(*pkg),
			"title":            strings.TrimSpace(*title),
			"pool_distributed": poolDistributed,
			"template_accept":  *templateAccept,
			"status":           strings.TrimSpace(*status),
		}
		if *budgetHMC > 0 {
			payload["budget_hmc"] = *budgetHMC
		}
		switch strings.ToLower(strings.TrimSpace(*pkg)) {
		case "hunt_harness", "harness_for_hire", "hunt_hire":
			if strings.TrimSpace(*commit) == "" || strings.TrimSpace(*targetDesc) == "" {
				return fmt.Errorf("hunt_harness requires --commit and --target-desc")
			}
			if strings.TrimSpace(*sourceRel) == "" {
				if strings.TrimSpace(*synthInclude) == "" || strings.TrimSpace(*synthSymbol) == "" || strings.TrimSpace(*synthShape) == "" {
					return fmt.Errorf("hunt_harness requires --source or --synth-include/--synth-symbol/--synth-shape")
				}
			}
			if strings.TrimSpace(*repoPath) == "" && strings.TrimSpace(*gitURL) == "" {
				return fmt.Errorf("hunt_harness requires --repo-path or --git-url")
			}
			payload["commit"] = strings.TrimSpace(*commit)
			payload["target_desc"] = strings.TrimSpace(*targetDesc)
			payload["repo"] = map[string]string{
				"path":    strings.TrimSpace(*repoPath),
				"git_url": strings.TrimSpace(*gitURL),
				"ref":     strings.TrimSpace(*commit),
			}
			if strings.TrimSpace(*sourceRel) != "" {
				payload["source_rel"] = strings.TrimSpace(*sourceRel)
			} else {
				payload["synth_include"] = strings.TrimSpace(*synthInclude)
				payload["synth_symbol"] = strings.TrimSpace(*synthSymbol)
				payload["synth_shape"] = strings.TrimSpace(*synthShape)
			}
		case "hunt_diff", "differential", "diff":
			payload["family"] = strings.TrimSpace(*family)
			if strings.TrimSpace(*leftCommit) != "" || strings.TrimSpace(*rightCommit) != "" {
				if err := huntDiffCommitCLI(*family, *leftCommit, *rightCommit, *repoPath, *gitURL, *sourceRel, *leftSource, *rightSource, *synthInclude, *synthSymbol, *synthShape, inputHex); err != nil {
					return err
				}
				payload["left_commit"] = strings.TrimSpace(*leftCommit)
				payload["right_commit"] = strings.TrimSpace(*rightCommit)
				payload["repo"] = map[string]string{
					"path":    strings.TrimSpace(*repoPath),
					"git_url": strings.TrimSpace(*gitURL),
				}
				payload["inputs_hex"] = []string(inputHex)
				if strings.TrimSpace(*leftSource) != "" || strings.TrimSpace(*rightSource) != "" {
					payload["left_source_rel"] = strings.TrimSpace(*leftSource)
					payload["right_source_rel"] = strings.TrimSpace(*rightSource)
				} else if strings.TrimSpace(*sourceRel) != "" {
					payload["source_rel"] = strings.TrimSpace(*sourceRel)
				} else {
					payload["synth_include"] = strings.TrimSpace(*synthInclude)
					payload["synth_symbol"] = strings.TrimSpace(*synthSymbol)
					payload["synth_shape"] = strings.TrimSpace(*synthShape)
				}
			} else if strings.TrimSpace(*leftTarget) != "" || strings.TrimSpace(*rightTarget) != "" {
				payload["left_target_id"] = strings.TrimSpace(*leftTarget)
				payload["right_target_id"] = strings.TrimSpace(*rightTarget)
				if len(inputHex) > 0 {
					payload["inputs_hex"] = []string(inputHex)
				}
			} else {
				return fmt.Errorf("hunt_diff requires --left-target/--right-target or --left-commit/--right-commit")
			}
		default:
			if strings.TrimSpace(*targetID) != "" {
				payload["target_id"] = strings.TrimSpace(*targetID)
				payload["catalog"] = true
			} else if strings.TrimSpace(*sourceRel) != "" {
				payload["catalog"] = false
				payload["inventory_target"] = map[string]string{
					"path":   strings.TrimSpace(*sourceRel),
					"title":  filepathBase(*sourceRel),
					"source": "inventory",
				}
				if strings.TrimSpace(*repoPath) != "" || strings.TrimSpace(*gitURL) != "" {
					payload["repo"] = map[string]string{
						"path":    strings.TrimSpace(*repoPath),
						"git_url": strings.TrimSpace(*gitURL),
						"ref":     strings.TrimSpace(*ref),
					}
				} else if strings.TrimSpace(*repoPath) == "" && strings.TrimSpace(*gitURL) == "" {
					return fmt.Errorf("inventory hunt requires --repo-path or --git-url")
				}
			} else {
				return fmt.Errorf("hunt create requires --target (catalog) or --source (inventory)")
			}
		}
		if strings.TrimSpace(*title) == "" {
			payload["title"] = "Hunt CLI " + strings.TrimSpace(*pkg)
		}
		if err := huntCLIRejectHubForward(base, payload, *repoPath, *gitURL, poolDistributed); err != nil {
			return err
		}
		b, code, err := apiDoAdminHdr(base, adm, http.MethodPost, "/api/hunt/campaigns", mustJSON(payload), map[string]string{
			"Idempotency-Key": idemKey,
		})
		if err != nil {
			return err
		}
		if code != http.StatusOK && code != http.StatusPaymentRequired {
			return fmt.Errorf("POST /api/hunt/campaigns HTTP %d: %s", code, strings.TrimSpace(string(b)))
		}
		fmt.Println(string(prettyJSON(b)))
		return nil
	default:
		return fmt.Errorf("unknown hunt subcommand %q", args[0])
	}
}

// huntCreatePoolDistributed refuses pool MSAN instead of silently dropping --pool.
// hunt_msan CLI create must pass --pool=false; the default --pool=true fail-closes.
func huntCreatePoolDistributed(pkg string, pool bool) (bool, error) {
	pkg = strings.TrimSpace(pkg)
	if strings.EqualFold(pkg, "hunt_msan") || strings.EqualFold(pkg, "msan") {
		if pool {
			return false, fmt.Errorf("hunt_msan does not support --pool (MSAN pool scheduling is off; pass --pool=false)")
		}
		return false, nil
	}
	// hunt_diff still runs on the hub coordinator, not pool workers. Keep the
	// caller's --pool flag so a product Orders node forwards the paid create.
	return pool, nil
}

// huntCreateIdentity keeps a Hunt create retry on the same campaign. The local node
// forwards Idempotency-Key to the hub; a client-stable id is the fallback.
// When the operator omits --id, the id is derived from the create arguments so
// re-running the same command reuses the key instead of opening a second paid hunt.
func huntCreateIdentity(campaignID, idemKey string, parts ...string) (string, string) {
	id := strings.TrimSpace(campaignID)
	if id == "" {
		id = strings.TrimSpace(os.Getenv("HACKME_HUNT_CAMPAIGN_ID"))
	}
	if id == "" {
		sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
		id = "hunt-cli-" + hex.EncodeToString(sum[:8])
	}
	key := strings.TrimSpace(idemKey)
	if key == "" {
		key = strings.TrimSpace(os.Getenv("HACKME_ORDERS_IDEMPOTENCY_KEY"))
	}
	if key == "" {
		key = id
	}
	if len(key) < 8 {
		key += "-stable"
	}
	if len(key) > 200 {
		key = key[:200]
	}
	return id, key
}

type huntHexFlag []string

func (h *huntHexFlag) String() string { return strings.Join(*h, ",") }

func (h *huntHexFlag) Set(v string) error {
	v = strings.TrimSpace(v)
	if v == "" {
		return fmt.Errorf("input-hex is empty")
	}
	*h = append(*h, v)
	return nil
}

func huntHubPoolStartRejected(base string) bool {
	b, code, err := apiDo(base, "", http.MethodGet, "/api/status", nil)
	if err != nil || code != http.StatusOK {
		return false
	}
	var st map[string]any
	if json.Unmarshal(b, &st) != nil {
		return false
	}
	if v, _ := st["orders_hub_forward"].(bool); v {
		return true
	}
	minting, _ := st["chain_minting_hub"].(bool)
	desktop, _ := st["desktop_mode"].(bool)
	return minting && !desktop
}

func huntCLIRejectHubForward(base string, payload map[string]any, repoPath, gitURL string, pool bool) error {
	if !huntHubPoolStartRejected(base) {
		return nil
	}
	pkg := strings.ToLower(strings.TrimSpace(fmt.Sprint(payload["package"])))
	hire := pkg == "hunt_harness" || pkg == "harness_for_hire" || pkg == "hunt_hire"
	diff := pkg == "hunt_diff" || pkg == "differential" || pkg == "diff"
	if hire || diff {
		if strings.TrimSpace(repoPath) != "" {
			return fmt.Errorf("product Orders Hunt cannot pin a customer filesystem path; use a public https --git-url and a 40-hex commit")
		}
		leftCommit, _ := payload["left_commit"].(string)
		if hire || strings.TrimSpace(leftCommit) != "" {
			gitURL = strings.TrimSpace(gitURL)
			if gitURL == "" || !strings.HasPrefix(strings.ToLower(gitURL), "https://") {
				return fmt.Errorf("product Orders hunt_harness / two-commit hunt_diff require a public https --git-url")
			}
		}
		return nil
	}
	if pool && (strings.TrimSpace(repoPath) != "" || strings.TrimSpace(gitURL) != "" || payload["catalog"] == false) {
		return fmt.Errorf("inventory Hunt is a local-lab path; the hub rejects a customer filesystem path. Use catalog Hunt, or hunt_harness with a public https commit pin")
	}
	return nil
}

func huntDiffCommitCLI(family, leftCommit, rightCommit, repoPath, gitURL, sourceRel, leftSource, rightSource, synthInclude, synthSymbol, synthShape string, inputs []string) error {
	if strings.TrimSpace(family) == "" {
		return fmt.Errorf("hunt_diff commit pins require --family")
	}
	if strings.TrimSpace(leftCommit) == "" || strings.TrimSpace(rightCommit) == "" {
		return fmt.Errorf("hunt_diff commit pins require --left-commit and --right-commit")
	}
	if strings.TrimSpace(repoPath) == "" && strings.TrimSpace(gitURL) == "" {
		return fmt.Errorf("hunt_diff commit pins require --repo-path or --git-url")
	}
	hasSideSource := strings.TrimSpace(leftSource) != "" || strings.TrimSpace(rightSource) != ""
	if hasSideSource && (strings.TrimSpace(leftSource) == "" || strings.TrimSpace(rightSource) == "") {
		return fmt.Errorf("hunt_diff commit pins require both --left-source and --right-source")
	}
	if !hasSideSource && strings.TrimSpace(sourceRel) == "" && strings.TrimSpace(synthSymbol) == "" {
		return fmt.Errorf("hunt_diff commit pins require --source, --left-source/--right-source, or synth fields")
	}
	if strings.TrimSpace(synthSymbol) != "" && (strings.TrimSpace(synthInclude) == "" || strings.TrimSpace(synthShape) == "") {
		return fmt.Errorf("hunt_diff synth requires --synth-include, --synth-symbol, and --synth-shape")
	}
	if len(inputs) == 0 {
		return fmt.Errorf("hunt_diff commit pins require --input-hex")
	}
	return nil
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		fmt.Fprintln(os.Stderr, "json:", err)
		os.Exit(2)
	}
	return b
}

func filepathBase(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return "inventory"
	}
	if i := strings.LastIndexAny(p, `/\`); i >= 0 && i+1 < len(p) {
		return p[i+1:]
	}
	return p
}
