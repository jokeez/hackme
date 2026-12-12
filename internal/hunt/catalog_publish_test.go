package hunt

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"hackme/internal/fuzzengine"
)

func TestCollectLibFuzzerPublishUnitsSkipsCrashBootSymlink(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	writeAt := func(name string, body []byte, age time.Duration) {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, body, 0o600); err != nil {
			t.Fatal(err)
		}
		mt := now.Add(age)
		if err := os.Chtimes(path, mt, mt); err != nil {
			t.Fatal(err)
		}
	}
	writeAt("grown.bin", []byte("grown-mid-wall"), time.Second)
	writeAt("boot.json", []byte("{}"), 2*time.Second)
	writeAt("arr.json", []byte("[]"), 3*time.Second)
	writeAt("null.json", []byte("null"), 4*time.Second)
	writeAt("z.bin", []byte{0x00}, 5*time.Second)
	writeAt("hi.bin", []byte{0x80}, 6*time.Second)
	writeAt("crash-deadbeef", []byte("crash-artifact"), 7*time.Second)
	secret := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(secret, []byte("symlink-secret-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(dir, "via-link.bin")); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(dir, "pipe.bin"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "subdir.bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	units := CollectLibFuzzerPublishUnits(dir, nil, 0, 0)
	if len(units) != 1 || string(units[0]) != "grown-mid-wall" {
		t.Fatalf("publish set = %q", units)
	}
}

func TestPublishCursorDoesNotDumpTheCorpusItStartedWith(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	oldPath := filepath.Join(dir, "old.bin")
	if err := os.WriteFile(oldPath, []byte("already-on-disk"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(oldPath, now, now); err != nil {
		t.Fatal(err)
	}
	cur := newPublishCursor()
	cur.absorbNames(dir)
	files, hashes := cur.snapshot()
	units, _, _, _ := scanLibFuzzerPublish(dir, files, hashes, LibFuzzerPublishTickItems, LibFuzzerPublishTickBytes)
	if len(units) != 0 {
		t.Fatalf("first tick dumped the corpus: %q", units)
	}
	grown := filepath.Join(dir, "grown.bin")
	if err := os.WriteFile(grown, []byte("grown-mid-wall"), 0o600); err != nil {
		t.Fatal(err)
	}
	later := now.Add(time.Second)
	if err := os.Chtimes(grown, later, later); err != nil {
		t.Fatal(err)
	}
	files, hashes = cur.snapshot()
	units, names, stamps, _ := scanLibFuzzerPublish(dir, files, hashes, LibFuzzerPublishTickItems, LibFuzzerPublishTickBytes)
	if len(units) != 1 || string(units[0]) != "grown-mid-wall" {
		t.Fatalf("new unit missing: %q", units)
	}
	cur.rememberFiles(names, stamps)
	cur.rememberBytes(units)
	files, hashes = cur.snapshot()
	again, _, _, _ := scanLibFuzzerPublish(dir, files, hashes, LibFuzzerPublishTickItems, LibFuzzerPublishTickBytes)
	if len(again) != 0 {
		t.Fatalf("second tick repeated the unit: %q", again)
	}
}

func TestCollectLibFuzzerPublishUnitsCapsOneTick(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	for i := 0; i < 40; i++ {
		path := filepath.Join(dir, fmt.Sprintf("unit-%02d.bin", i))
		if err := os.WriteFile(path, []byte(fmt.Sprintf("unit-%02d", i)), 0o600); err != nil {
			t.Fatal(err)
		}
		mt := now.Add(time.Duration(i) * time.Second)
		if err := os.Chtimes(path, mt, mt); err != nil {
			t.Fatal(err)
		}
	}
	units := CollectLibFuzzerPublishUnits(dir, nil, LibFuzzerPublishTickItems, LibFuzzerPublishTickBytes)
	if len(units) != LibFuzzerPublishTickItems {
		t.Fatalf("tick took %d units", len(units))
	}
	if string(units[0]) != "unit-39" {
		t.Fatalf("newest missing: %q", units[0])
	}
	seen := map[string]struct{}{}
	for _, u := range units {
		sum := sha256.Sum256(u)
		seen[hex.EncodeToString(sum[:])] = struct{}{}
	}
	rest := CollectLibFuzzerPublishUnits(dir, seen, LibFuzzerPublishTickItems, LibFuzzerPublishTickBytes)
	if len(rest) != 8 {
		t.Fatalf("rest = %d %q", len(rest), rest)
	}
	got := map[string]struct{}{}
	for _, u := range append(units, rest...) {
		got[string(u)] = struct{}{}
	}
	for i := 0; i < 40; i++ {
		if _, ok := got[fmt.Sprintf("unit-%02d", i)]; !ok {
			t.Fatalf("unit-%02d missing across ticks", i)
		}
	}
}

func TestPublishTickPrefersRareFrontierOverNewerMutants(t *testing.T) {
	buckets := map[int][][]byte{}
	for i := 0; i < 256; i++ {
		for j := 0; j < 256; j++ {
			b := []byte{byte(i), byte(j)}
			edge, _ := fuzzengine.CoverageBucketsStructural(b)
			buckets[edge] = append(buckets[edge], append([]byte(nil), b...))
		}
	}
	var mutants [][]byte
	shared := 0
	for edge, group := range buckets {
		if len(group) > len(mutants) {
			shared = edge
			mutants = group
		}
	}
	if len(mutants) < 40 {
		t.Fatalf("need a shared structural bucket, got %d", len(mutants))
	}
	mutants = mutants[:40]
	var rare []byte
	for n := 0; n < 200; n++ {
		cand := []byte(fmt.Sprintf(`{"frontier":%d,"stage":"opened-next","pad":"coverage-unit-xx"}`, n))
		edge, _ := fuzzengine.CoverageBucketsStructural(cand)
		if edge != shared && !genericBootSeed(cand) {
			rare = cand
			break
		}
	}
	if len(rare) <= len(mutants[0]) {
		t.Fatal("rare unit is not longer than the mutants")
	}
	dir := t.TempDir()
	now := time.Now()
	writeAt := func(name string, body []byte, mt time.Time) {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, body, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, mt, mt); err != nil {
			t.Fatal(err)
		}
	}
	writeAt("rare.bin", rare, now.Add(-time.Hour))
	for i, b := range mutants {
		writeAt(fmt.Sprintf("mut-%02d.bin", i), b, now.Add(time.Duration(i+1)*time.Second))
	}
	units := CollectLibFuzzerPublishUnits(dir, nil, LibFuzzerPublishTickItems, LibFuzzerPublishTickBytes)
	if len(units) != LibFuzzerPublishTickItems {
		t.Fatalf("tick took %d units", len(units))
	}
	pos := -1
	keptMutants := 0
	for i, u := range units {
		if bytes.Equal(u, rare) {
			pos = i
			continue
		}
		keptMutants++
	}
	if pos < 0 {
		t.Fatal("rare longer unit was dropped for newer trivial mutants")
	}
	if pos >= len(units)-1 {
		t.Fatal("rare unit ranked behind the whole mutant pile")
	}
	if keptMutants >= len(mutants) {
		t.Fatal("tick kept every newer mutant")
	}
	var after int
	for _, u := range units[pos+1:] {
		if !bytes.Equal(u, rare) {
			after++
		}
	}
	if after == 0 {
		t.Fatal("no newer mutant was published after the rare unit")
	}
}

func TestPublishLoopRetriesUntilAccepted(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "grown.bin"), []byte("grown-mid-wall"), 0o600); err != nil {
		t.Fatal(err)
	}
	cur := newPublishCursor()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var calls atomic.Int32
	go publishLibFuzzerSeeds(ctx, dir, 10*time.Millisecond, cur, func(context.Context, [][]byte) error {
		if calls.Add(1) == 1 {
			return errors.New("try again")
		}
		return nil
	})
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		files, hashes := cur.snapshot()
		left, _, _, _ := scanLibFuzzerPublish(dir, files, hashes, LibFuzzerPublishTickItems, LibFuzzerPublishTickBytes)
		if calls.Load() >= 2 && len(left) == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("publish did not stick after retry, calls=%d", calls.Load())
}

func TestPublishLoopStopsWhenLeaseIsGone(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "grown.bin"), []byte("grown-mid-wall"), 0o600); err != nil {
		t.Fatal(err)
	}
	cur := newPublishCursor()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var calls atomic.Int32
	done := make(chan struct{})
	go func() {
		publishLibFuzzerSeeds(ctx, dir, 10*time.Millisecond, cur, func(context.Context, [][]byte) error {
			calls.Add(1)
			return errors.New("catalog_publish HTTP 403: poolfuzz: research corpus_delta requires active lease")
		})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("publish loop kept running after the lease was gone")
	}
	if calls.Load() != 1 {
		t.Fatalf("calls=%d, want one attempt", calls.Load())
	}
	// A transient refusal still retries. The first test covers acceptance.
	if leaseLostPublish(errors.New("try again")) {
		t.Fatal("a plain refusal is not a lost lease")
	}
}

func TestLibFuzzerShareStopsBeforeReturn(t *testing.T) {
	dir := t.TempDir()
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	share := startLibFuzzerShare(context.Background(), dir, 5*time.Millisecond, func(ctx context.Context) ([][]byte, error) {
		once.Do(func() { close(entered) })
		<-release
		return [][]byte{[]byte("too-late")}, nil
	}, nil, newPublishCursor())
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("pull did not start")
	}
	finished := make(chan struct{})
	go func() {
		share.stop()
		close(finished)
	}()
	deadline := time.Now().Add(2 * time.Second)
	for {
		share.mu.Lock()
		closed := share.stopped
		share.mu.Unlock()
		if closed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("stop did not close the share")
		}
		time.Sleep(time.Millisecond)
	}
	select {
	case <-finished:
		t.Fatal("stop returned while the pull was still inside the request")
	default:
	}
	close(release)
	select {
	case <-finished:
	case <-time.After(2 * time.Second):
		t.Fatal("stop did not wait for the pull goroutine")
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(ents) != 0 {
		t.Fatalf("InstallEngineSeedFiles ran after stop: %d files", len(ents))
	}
}

func TestPublishTickCountsDuplicateAndRare(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Newest-first is by mtime. Sleep so the rare unit is older than the duplicates.
	write("rare.bin", "structurally-distinct-unit-aaaa")
	time.Sleep(20 * time.Millisecond)
	write("new-a.bin", "same-bytes")
	time.Sleep(20 * time.Millisecond)
	write("new-b.bin", "same-bytes")
	sum := sha256.Sum256([]byte("already"))
	write("old.bin", "already")
	skip := map[string]struct{}{hex.EncodeToString(sum[:]): {}}
	units, _, _, stats := scanLibFuzzerPublish(dir, nil, skip, 3, 256<<10)
	if stats.AlreadyShared != 1 {
		t.Fatalf("already shared=%d", stats.AlreadyShared)
	}
	if stats.BatchDup != 1 {
		t.Fatalf("batch dup=%d", stats.BatchDup)
	}
	if stats.Posted != 2 {
		t.Fatalf("posted=%d units=%d", stats.Posted, len(units))
	}
	if stats.RareFill < 1 {
		t.Fatalf("rare fill=%d stats=%+v", stats.RareFill, stats)
	}
	fresh, dup := corpusPullNovelty(dir, [][]byte{[]byte("same-bytes"), []byte("brand-new")})
	// same-bytes is not stored under the claim-seed name, so both look fresh.
	if fresh != 2 || dup != 0 {
		t.Fatalf("pull novelty fresh=%d dup=%d", fresh, dup)
	}
	if _, err := InstallEngineSeedFiles(dir, [][]byte{[]byte("brand-new")}); err != nil {
		t.Fatal(err)
	}
	fresh, dup = corpusPullNovelty(dir, [][]byte{[]byte("brand-new"), []byte("other")})
	if fresh != 1 || dup != 1 {
		t.Fatalf("after install fresh=%d dup=%d", fresh, dup)
	}
}

// A structural singleton is not a libFuzzer feature. CoverageBucketsStructural
// hashes byte shape into 257 buckets, and corpusBetterEx keeps every hits<=1
// bucket ahead of a shared one before it looks at length. Three heavy unique
// blobs therefore fill a 4-slot tick (one slot is the newest-third pin) and
// the small input that shares the pin's bucket is dropped, even though every
// hash is new and the byte cap still has room.
func TestPublishTickKeepsSmallInputOverHeavySingleton(t *testing.T) {
	pinBody, featureBody, edge := sharedStructuralPair(t)
	heavies := heavyStructuralSingletons(t, edge, 3, LibFuzzerPublishTickBytes/8+4096)
	dir := t.TempDir()
	now := time.Now()
	writeAt := func(name string, body []byte, age time.Duration) {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, body, 0o600); err != nil {
			t.Fatal(err)
		}
		mt := now.Add(age)
		if err := os.Chtimes(path, mt, mt); err != nil {
			t.Fatal(err)
		}
	}
	// Newest-first: the pin, then the heavy blobs, then the older small input.
	writeAt("pin.bin", pinBody, 0)
	for i, body := range heavies {
		writeAt(fmt.Sprintf("heavy-%d.bin", i), body, -time.Duration(i+1)*time.Hour)
	}
	writeAt("feature.bin", featureBody, -4*time.Hour)

	seeds := [][]byte{pinBody}
	seeds = append(seeds, heavies...)
	seeds = append(seeds, featureBody)
	old := RankLibFuzzerSeeds(seeds, 4)
	if bytesHave(old, featureBody) || !bytesHaveAll(old, heavies) {
		t.Fatalf("fixture: structural rank did not prefer the heavy singletons: %d units", len(old))
	}

	units := CollectLibFuzzerPublishUnits(dir, nil, 4, LibFuzzerPublishTickBytes)
	if len(units) != 4 {
		t.Fatalf("tick took %d units", len(units))
	}
	if !bytes.Equal(units[0], pinBody) {
		t.Fatalf("newest third not pinned: %d bytes", len(units[0]))
	}
	if !bytesHave(units, featureBody) {
		t.Fatal("small input dropped for heavy structural singletons")
	}
	if bytesHaveAll(units, heavies) {
		t.Fatal("heavy singletons still filled every non-pin slot")
	}
}

func TestPublishTickPinsNewestHeavyUnit(t *testing.T) {
	heavy := bytes.Repeat([]byte{0x5a}, LibFuzzerPublishTickBytes/8+4096)
	heavy[0] = 0x11
	heavy[len(heavy)/2] = 0x22
	if genericBootSeed(heavy) {
		t.Fatal("heavy fixture is a boot seed")
	}
	dir := t.TempDir()
	now := time.Now()
	writeAt := func(name string, body []byte, age time.Duration) {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, body, 0o600); err != nil {
			t.Fatal(err)
		}
		mt := now.Add(age)
		if err := os.Chtimes(path, mt, mt); err != nil {
			t.Fatal(err)
		}
	}
	writeAt("just-written.bin", heavy, 0)
	for i := 0; i < 8; i++ {
		writeAt(fmt.Sprintf("small-%d.bin", i), []byte{0x41, byte(i + 1), 0x42, 0x43}, -time.Hour)
	}
	units := CollectLibFuzzerPublishUnits(dir, nil, 4, LibFuzzerPublishTickBytes)
	if len(units) == 0 || !bytes.Equal(units[0], heavy) {
		t.Fatalf("newest heavy unit was not pinned: %d units", len(units))
	}
}

func sharedStructuralPair(t *testing.T) (pin, feature []byte, edge int) {
	t.Helper()
	seen := map[int][]byte{}
	for i := 0; i < 180; i++ {
		for j := 0; j < 180; j++ {
			body := []byte{byte(i), byte(j), 'k'}
			if genericBootSeed(body) {
				continue
			}
			e, _ := fuzzengine.CoverageBucketsStructural(body)
			if e == 0 {
				continue
			}
			if prev, ok := seen[e]; ok && !bytes.Equal(prev, body) {
				return append([]byte(nil), prev...), append([]byte(nil), body...), e
			}
			seen[e] = append([]byte(nil), body...)
		}
	}
	t.Fatal("no shared structural bucket")
	return nil, nil, 0
}

func heavyStructuralSingletons(t *testing.T, avoid, n, size int) [][]byte {
	t.Helper()
	if size > libFuzzerSeedMaxBytes {
		t.Fatalf("heavy fixture %d exceeds seed max", size)
	}
	used := map[int]bool{avoid: true, 0: true}
	out := make([][]byte, 0, n)
	for k := 0; len(out) < n && k < 2000; k++ {
		body := bytes.Repeat([]byte{0x41}, size)
		body[0] = byte(k + 1)
		body[size/4] = byte(k*3 + 1)
		body[size/2] = byte(k*5 + 2)
		body[size-1] = byte(k*7 + 3)
		if genericBootSeed(body) {
			continue
		}
		e, _ := fuzzengine.CoverageBucketsStructural(body)
		if used[e] {
			continue
		}
		used[e] = true
		out = append(out, body)
	}
	if len(out) < n {
		t.Fatalf("found %d heavy singletons, want %d", len(out), n)
	}
	return out
}

func bytesHave(units [][]byte, want []byte) bool {
	for _, u := range units {
		if bytes.Equal(u, want) {
			return true
		}
	}
	return false
}

func bytesHaveAll(units [][]byte, wants [][]byte) bool {
	for _, w := range wants {
		if !bytesHave(units, w) {
			return false
		}
	}
	return true
}

func TestAccountLibFuzzerSeedsCountsDuplicate(t *testing.T) {
	root := t.TempDir()
	first, err := AccountLibFuzzerSeeds(root, "mpack", [][]byte{[]byte("unit-a"), []byte("unit-b")})
	if err != nil || first.Written != 2 || first.Duplicate != 0 {
		t.Fatalf("first=%+v err=%v", first, err)
	}
	second, err := AccountLibFuzzerSeeds(root, "mpack", [][]byte{[]byte("unit-a"), []byte("unit-c")})
	if err != nil || second.Written != 1 || second.Duplicate != 1 {
		t.Fatalf("second=%+v err=%v", second, err)
	}
}
