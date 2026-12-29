package hunt

// Coordinator/local crash-stack recapture for the payer deliverable.
//
// Default Hunt libFuzzer ASAN leaves print_stacktrace at the sanitizer default.
// This recapture is a separate isolated oneshot with print_stacktrace=1. Frames
// are accepted only after this process re-runs the crash input. Worker trap
// text is never sold as a stack. Private-repo Hunts withhold stacks.

import (
	"context"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"hackme/internal/fuzzupstream"
)

const (
	DeliverableMaxStacks     = 4
	deliverableMaxStackWall  = 8 * time.Second
	deliverableMaxStackFrame = 16
	stackUncapturedNote      = "Stack was not recaptured. Worker trap text is not a customer stack. Recapture runs only on the coordinator or local node, isolated, and fail-closed."
	stackCapturedNote        = "Stack frames come from a coordinator or local isolated recapture with print_stacktrace=1. Paths are reduced to basenames."
	stackPrivateNote         = "Stacks are withheld for a private-repository Hunt."
	stackSealedNote          = "Stacks are withheld on a sealed campaign."
)

var (
	reDeliverableStackFrame = regexp.MustCompile(`^\s*#\d+`)
	reDeliverableAbsPath    = regexp.MustCompile(`(?:[A-Za-z]:)?(?:/|\\)[^\s:]+`)
)

// CrashStack is one recaptured crash stack.
type CrashStack struct {
	InputSHA256 string   `json:"input_sha256"`
	Captured    bool     `json:"captured"`
	Withheld    bool     `json:"withheld,omitempty"`
	Frames      []string `json:"frames,omitempty"`
	PC          string   `json:"pc,omitempty"`
	Site        string   `json:"site,omitempty"`
	Note        string   `json:"note"`
}

// RecaptureCrashStackFn is coordinator/local recapture. Tests replace it.
var RecaptureCrashStackFn = RecaptureCrashStack

// SanitizeCrashStack keeps sanitizer frames and strips filesystem paths.
func SanitizeCrashStack(blob string) []string {
	var frames []string
	for _, line := range strings.Split(blob, "\n") {
		if !reDeliverableStackFrame.MatchString(line) {
			continue
		}
		cleaned := reDeliverableAbsPath.ReplaceAllStringFunc(line, func(p string) string {
			base := filepath.Base(strings.ReplaceAll(p, "\\", "/"))
			if base == "." || base == string(filepath.Separator) {
				return ""
			}
			return base
		})
		cleaned = strings.TrimSpace(cleaned)
		if cleaned == "" || strings.ContainsAny(cleaned, `/\`) || strings.Contains(cleaned, "..") {
			continue
		}
		frames = append(frames, cleaned)
		if len(frames) >= deliverableMaxStackFrame {
			break
		}
	}
	return frames
}

func sanitizeStackSite(site string) string {
	site = strings.TrimSpace(site)
	if site == "" {
		return ""
	}
	site = reDeliverableAbsPath.ReplaceAllStringFunc(site, func(p string) string {
		return filepath.Base(strings.ReplaceAll(p, "\\", "/"))
	})
	if strings.ContainsAny(site, `/\`) || strings.Contains(site, "..") {
		return ""
	}
	return site
}

// RecaptureCrashStack re-runs one crash input isolated and returns sanitized frames.
func RecaptureCrashStack(ctx context.Context, harness string, input []byte) CrashStack {
	out := CrashStack{Note: stackUncapturedNote}
	if strings.TrimSpace(harness) == "" || len(input) == 0 {
		return out
	}
	runCtx, cancel := context.WithTimeout(ctx, deliverableMaxStackWall)
	defer cancel()
	opts := fuzzupstream.DefaultRunInputOpts()
	opts.Runner = IsolatedHarnessRunner()
	crash, info, blob, err := fuzzupstream.RunInputDetailedBlob(runCtx, harness, input, opts)
	if err != nil || !crash {
		return out
	}
	frames := SanitizeCrashStack(blob)
	out.PC = strings.TrimSpace(info.PC)
	out.Site = sanitizeStackSite(info.Site)
	if len(frames) == 0 {
		return out
	}
	out.Captured = true
	out.Frames = frames
	out.Note = stackCapturedNote
	return out
}

// WithheldCrashStack is the fail-closed private/sealed stack view.
func WithheldCrashStack(sha, note string) CrashStack {
	if note == "" {
		note = stackPrivateNote
	}
	return CrashStack{InputSHA256: sha, Captured: false, Withheld: true, Note: note}
}

// ASANHarnessForDeliverable resolves the ASAN crash harness, not the showmap binary.
func ASANHarnessForDeliverable(ctx context.Context, repoRoot, targetID, harnessHash string) string {
	path, err := EnsureHarnessBinary(ctx, repoRoot, targetID, harnessHash)
	if err != nil {
		return ""
	}
	return path
}

// PortableHuntReproCmd is a customer repro that never names a coordinator path.
func PortableHuntReproCmd(inputHex string) string {
	inputHex = strings.TrimSpace(strings.ToLower(inputHex))
	if inputHex == "" {
		return ""
	}
	for _, c := range inputHex {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return ""
		}
	}
	if len(inputHex)%2 != 0 {
		return ""
	}
	return "printf '%s' '" + inputHex + "' | xxd -r -p > crash.bin && ASAN_OPTIONS=detect_leaks=0:abort_on_error=1:symbolize=0:print_stacktrace=1 ./harness.bin < crash.bin"
}

// DeliverablePortable reports whether the payer bundle can be claimed portable.
func DeliverablePortable(proven, minimized, sealed bool, publicCrashStacksMissing bool) bool {
	return proven && minimized && !sealed && !publicCrashStacksMissing
}
