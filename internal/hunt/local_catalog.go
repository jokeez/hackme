package hunt

import (
	"context"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"hackme/internal/crashexplain"
	"hackme/internal/fuzzupstream"
)

// localCatalogCoverageTick runs one catalog libFuzzer/AFL wall and returns the
// crashes from that wall. The previous local catalog path used the byte mutator,
// which finished thousands of execs and left the corpus at the two boot seeds.
func localCatalogCoverageTick(ctx context.Context, repoRoot, targetID string, cfg map[string]any, wallSec int) (*fuzzupstream.HuntReport, error) {
	engine := HuntEngineFromConfig(cfg)
	if !IsCoverageEngine(engine) {
		engine = EngineLibFuzzer
	}
	if ok, reason := RunnerAvailable(engine); !ok {
		return nil, fmt.Errorf("hunt local: %s unavailable (%s) — run install_hunt_engines.sh --desktop", engine, reason)
	}
	if wallSec < MinEngineLeaseSec {
		wallSec = MinEngineLeaseSec
	}
	if wallSec > MaxEngineLeaseSec {
		wallSec = MaxEngineLeaseSec
	}
	manifest, err := fuzzupstream.LoadManifest(repoRoot)
	if err != nil {
		return nil, err
	}
	target, err := manifest.TargetByID(targetID)
	if err != nil {
		return nil, err
	}
	started := time.Now()
	res := RunEngineShard(ctx, EngineShardOpts{
		RepoRoot: repoRoot,
		TargetID: targetID,
		Engine:   engine,
		WallSec:  wallSec,
	})
	if err := localCoverageTickIncomplete(res); err != nil {
		return nil, fmt.Errorf("hunt local: coverage engine did not run (%s)", err)
	}
	rep := &fuzzupstream.HuntReport{
		TargetID:   target.ID,
		Title:      target.Title,
		Repo:       target.Repo,
		Language:   fuzzupstream.TargetLanguage(target),
		Iterations: res.Execs,
		ElapsedSec: time.Since(started).Seconds(),
		CorpusSize: res.CorpusAfter,
		CorpusDir:  res.CorpusDir,
		Driver:     engine,
		Verdict:    "CLEAN",
		Crashes:    []fuzzupstream.CrashFinding{},
	}
	if res.Subprocess || catalogLibFuzzerIsStub(repoRoot, targetID) {
		rep.Driver = engine + "_subprocess"
	} else if engine == EngineLibFuzzer {
		rep.Driver = "libfuzzer_inprocess"
	}
	bin := ""
	// The wall context is often already cancelled when the bench deadline
	// matches the lease. Replay on a fresh deadline so a timeout artifact
	// is not reported as an unclassified crash.
	replayCtx, replayCancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer replayCancel()
	if engine == EngineLibFuzzer {
		if b, _, berr := BuildLibFuzzerImport(replayCtx, repoRoot, targetID); berr == nil {
			bin = b
		}
	}
	for _, f := range res.CrashFiles {
		data, err := ReadRegularCorpusFile(f, 1<<20)
		if err != nil || len(data) == 0 {
			return nil, fmt.Errorf("hunt local: crash artifact unreadable")
		}
		cf := fuzzupstream.CrashFinding{
			TargetID: target.ID,
			Title:    target.Title,
			Repo:     target.Repo,
			InputHex: hex.EncodeToString(data),
			InputLen: len(data),
			CWE:      target.CWE,
		}
		if bin != "" {
			info, tail := replayInventoryCrash(replayCtx, bin, f)
			cf.Sanitizer = info.Raw
			cf.SanitizerClass = info.Class
			cf.SanitizerSubtype = info.Subtype
			cf.SanitizerLabel = info.Label
			cf.Tail = tail
			ex := crashexplain.Explain(tail, crashexplain.Options{})
			cf.Explanation = &ex
			cf.Brief = ex.Report(crashexplain.ReportOptions{Target: target.ID, Repo: target.Repo, Input: data})
		}
		// libFuzzer writes crash-timeout-* and hang files for inputs that
		// exceeded -timeout. Those are not sanitizer crashes. Keep one only
		// when replay actually reports a sanitizer.
		base := filepath.Base(f)
		slow := strings.Contains(base, "timeout") || strings.Contains(base, "hang") || strings.Contains(base, "slow-unit")
		if slow && cf.SanitizerClass == "" && !fuzzupstream.IsSecuritySanitizer(cf.Sanitizer) {
			continue
		}
		rep.Crashes = append(rep.Crashes, cf)
	}
	sec := 0
	for _, c := range rep.Crashes {
		if c.SanitizerClass == "asan" || fuzzupstream.IsSecuritySanitizer(c.Sanitizer) {
			sec++
		}
	}
	switch {
	case sec > 0:
		rep.Verdict = "CVE_CANDIDATE"
	case len(rep.Crashes) > 0:
		rep.Verdict = "INFORMATIONAL"
	}
	return rep, nil
}

// localCoverageTickIncomplete is true when a coverage wall neither ran nor
// produced crash files. A short wall, isolate miss, or empty skip must not
// become a CLEAN report.
func localCoverageTickIncomplete(res EngineShardResult) error {
	if res.Ran || len(res.CrashFiles) > 0 {
		return nil
	}
	msg := res.SkippedReason
	if res.Err != "" {
		if msg != "" {
			msg += ": "
		}
		msg += res.Err
	}
	if msg == "" {
		msg = "engine did not run"
	}
	return fmt.Errorf("%s", msg)
}

// catalogLibFuzzerIsStub reports the fork-wrapper binary. The shard leaves
// Subprocess unset when the session builds the catalog binary itself, and that
// build falls back to the wrapper when the in-process compile fails.
func catalogLibFuzzerIsStub(repoRoot, targetID string) bool {
	return readLibFuzzerBinKind(LibFuzzerImportBinPath(repoRoot, targetID)) == "stub"
}
