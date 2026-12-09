// Blake3 local backend burn bench (CUDA device vs OpenCL path vs CPU host).
//
//	source scripts/ops/cuda_env.sh
//	go run -tags cuda,opencl ./cmd/blake3bench -backend cuda
//	go run -tags cuda,opencl ./cmd/blake3bench -backend opencl
//	go run -tags cuda,opencl ./cmd/blake3bench -backend cpu
//	go run -tags cuda,opencl ./cmd/blake3bench -prefix-sweep   # 0..160, one process each
package main

import (
	"context"
	"encoding/binary"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"
	"time"

	"github.com/zeebo/blake3"

	"hackme/internal/gpupoh"
)

func main() {
	backend := flag.String("backend", "cuda", "cuda|opencl|cpu")
	batch := flag.Uint64("batch", 1<<26, "nonce count per sample")
	samples := flag.Int("samples", 3, "timed samples after 1 warmup")
	device := flag.Int("device", 0, "GPU device index")
	prefixSweep := flag.Bool("prefix-sweep", false, "parity: each prefix len 0..160 in a fresh process")
	prefixLen := flag.Int("prefix-len", -1, "child: check one prefix length (used by -prefix-sweep)")
	// A small mod means the search finds a hit almost immediately and the host
	// chunk loop stops, so dividing the requested batch by the wall clock reports
	// a throughput the GPU never delivered: at mod 1000003 a 2^30 batch "measured"
	// 35 GH/s while hashing about one chunk. Keep the default for a realistic
	// mining sample, and use a mod far larger than the batch to time a full scan.
	mod := flag.Uint64("mod", 1_000_003, "PoH modulus; use a value >> batch to force a full scan")
	// GPU boost clocks drift with temperature and power, so a single average over
	// a few short samples moves by ~25% run to run on an unlocked card. warmupSec
	// runs the kernel until the card settles, and the report is a median with the
	// spread next to it: without the spread there is no way to tell a real gain
	// from boost noise.
	warmupSec := flag.Float64("warmup-sec", 0, "run untimed until this many seconds elapse, to settle boost clocks")
	// A live claim hashes a 64-char tip plus the miner address, which is the
	// kernel's fast path (one compressed block, then only the tail). The short
	// default measures the other path. Set these to time the shape miners run.
	prevHash := flag.String("prev", "00", "previous hash hex, as the pool sends it")
	minerAddr := flag.String("miner", "HMC-bench", "miner address appended after the previous hash")
	flag.Parse()

	if *prefixSweep {
		os.Exit(runPrefixSweep())
	}
	if *prefixLen >= 0 {
		os.Exit(runPrefixLenChild(*backend, *device, *prefixLen))
	}

	req := gpupoh.SearchRequest{
		Base: 1, Count: *batch, Mod: *mod,
		FormulaVersion: 3,
		PrevHash:       *prevHash,
		MinerAddress:   *minerAddr,
	}
	fmt.Printf("prefix_bytes=%d\n", len(*prevHash)+len(*minerAddr))

	var (
		label string
		// search reports how many nonces were really hashed, which is not the
		// requested count whenever the chunk loop stops early on a hit.
		search  func(context.Context, gpupoh.SearchRequest) (scanned uint64, err error)
		cleanup func()
	)

	switch *backend {
	case "cpu":
		label = "CPU host Blake3Search"
		search = func(ctx context.Context, r gpupoh.SearchRequest) (uint64, error) {
			// Blake3SearchCollect, not Blake3Search: the host scan also stops at
			// the chunk containing a hit, so returning r.Count here would inflate
			// the CPU figure exactly the way the accelerator figure used to be
			// inflated. Only the collector reports what it really walked.
			res, err := gpupoh.Blake3SearchCollect(ctx, r)
			return res.Scanned, err
		}
		cleanup = func() {}
	case "cuda", "opencl":
		if *backend == "opencl" {
			_ = os.Setenv("HACKME_FORCE_OPENCL", "1")
			_ = os.Setenv("HACKME_GPU_BACKEND", "opencl")
		} else {
			_ = os.Unsetenv("HACKME_FORCE_OPENCL")
			_ = os.Setenv("HACKME_GPU_BACKEND", "cuda")
		}
		accs, err := gpupoh.DiscoverAccelerators()
		if err != nil {
			fmt.Fprintf(os.Stderr, "discover: %v\n", err)
			os.Exit(1)
		}
		var pick gpupoh.Accelerator
		for _, a := range accs {
			if a == nil {
				continue
			}
			if a.Backend() == *backend || (*backend == "opencl" && a.Backend() == "opencl") {
				if a.DeviceIndex() == *device || pick == nil {
					pick = a
					if a.DeviceIndex() == *device {
						break
					}
				}
			}
		}
		if pick == nil {
			fmt.Fprintf(os.Stderr, "no %s accelerator found\n", *backend)
			os.Exit(2)
		}
		label = fmt.Sprintf("%s %s", pick.Backend(), pick.Label())
		search = func(ctx context.Context, r gpupoh.SearchRequest) (uint64, error) {
			if ss, ok := pick.(gpupoh.ShareSearcher); ok {
				res, err := ss.SearchPoHCollect(ctx, r)
				if res.Scanned > 0 {
					return res.Scanned, err
				}
				return 0, err
			}
			_, _, err := pick.SearchPoH(ctx, r)
			return r.Count, err
		}
		cleanup = func() { _ = pick.Close() }
	default:
		fmt.Fprintf(os.Stderr, "unknown backend %q\n", *backend)
		os.Exit(2)
	}
	defer cleanup()

	fmt.Printf("backend=%s label=%q batch=%d samples=%d\n", *backend, label, *batch, *samples)
	if *warmupSec > 0 {
		t0 := time.Now()
		for time.Since(t0).Seconds() < *warmupSec {
			ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
			_, _ = search(ctx, req)
			cancel()
		}
		fmt.Printf("warmed %.1fs\n", time.Since(t0).Seconds())
	}
	var sum float64
	var n int
	var all []float64
	for i := 0; i < 1+*samples; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		t0 := time.Now()
		scanned, err := search(ctx, req)
		wall := time.Since(t0).Seconds()
		cancel()
		if err != nil {
			fmt.Fprintf(os.Stderr, "sample %d err: %v\n", i, err)
			continue
		}
		if scanned == 0 || wall <= 0 {
			fmt.Fprintf(os.Stderr, "sample %d: nothing scanned\n", i)
			continue
		}
		ghs := float64(scanned) / wall / 1e9
		tag := "sample"
		if i == 0 {
			tag = "warmup"
		} else {
			sum += ghs
			n++
			all = append(all, ghs)
		}
		short := ""
		if scanned < *batch {
			// Worth saying out loud: the run stopped early, so this sample times
			// a partial scan and the figure is not the batch's throughput.
			short = fmt.Sprintf(" scanned=%d of %d (stopped early on a hit)", scanned, *batch)
		}
		fmt.Printf("%s wall=%.4fs ghs=%.3f%s\n", tag, wall, ghs, short)
	}
	if n == 0 {
		os.Exit(1)
	}
	sort.Float64s(all)
	med := all[len(all)/2]
	if len(all)%2 == 0 {
		med = (all[len(all)/2-1] + all[len(all)/2]) / 2
	}
	spread := 0.0
	if med > 0 {
		spread = (all[len(all)-1] - all[0]) / med * 100
	}
	fmt.Printf("MEDIAN_GHS=%.3f spread=%.1f%% min=%.3f max=%.3f (%s)\n", med, spread, all[0], all[len(all)-1], label)
	fmt.Printf("BEST_AVG_GHS=%.3f (%s)\n", sum/float64(n), label)
}

func runPrefixSweep() int {
	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintf(os.Stderr, "executable: %v\n", err)
		return 1
	}
	// Prefer the go-run path when invoked via `go run`.
	self := exe
	fail := 0
	for plen := 0; plen <= 160; plen++ {
		cmd := exec.Command(self, "-prefix-len", fmt.Sprintf("%d", plen), "-backend", "cuda")
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		cmd.Env = os.Environ()
		if err := cmd.Run(); err != nil {
			fmt.Fprintf(os.Stderr, "FAIL plen=%d: %v\n", plen, err)
			fail++
			continue
		}
	}
	if fail > 0 {
		fmt.Fprintf(os.Stderr, "prefix-sweep: %d/%d failed\n", fail, 161)
		return 1
	}
	fmt.Printf("prefix-sweep: 0..160 OK\n")
	return 0
}

func runPrefixLenChild(backend string, device, plen int) int {
	if plen < 0 || plen > 160 {
		fmt.Fprintf(os.Stderr, "prefix-len out of range: %d\n", plen)
		return 2
	}
	_ = os.Unsetenv("HACKME_CUDA_BLAKE3_HOST")
	_ = os.Unsetenv("HACKME_FORCE_OPENCL")
	_ = os.Setenv("HACKME_GPU_BACKEND", "cuda")

	prev, addr := prefixPartsForLen(plen)
	const mod = uint64(97)
	const scan = uint64(1 << 18)

	var hostHit uint64
	var have bool
	for n := uint64(0); n < scan; n++ {
		if pohWork(prev, addr, n)%mod == 0 {
			hostHit = n
			have = true
			break
		}
	}
	if !have {
		fmt.Fprintf(os.Stderr, "plen=%d: no host hit in scan\n", plen)
		return 1
	}

	var search func(context.Context, gpupoh.SearchRequest) (bool, uint64, error)
	var cleanup func()
	switch backend {
	case "cpu":
		search = func(ctx context.Context, r gpupoh.SearchRequest) (bool, uint64, error) {
			return gpupoh.Blake3Search(ctx, r.Base, r.Count, r.Mod, r.PrevHash, r.MinerAddress)
		}
		cleanup = func() {}
	default:
		accs, err := gpupoh.DiscoverAccelerators()
		if err != nil || len(accs) == 0 {
			fmt.Fprintf(os.Stderr, "plen=%d: no accelerator: %v\n", plen, err)
			return 1
		}
		var pick gpupoh.Accelerator
		for _, a := range accs {
			if a != nil && a.Backend() == "cuda" && (a.DeviceIndex() == device || pick == nil) {
				pick = a
				if a.DeviceIndex() == device {
					break
				}
			}
		}
		if pick == nil {
			pick = accs[0]
		}
		search = func(ctx context.Context, r gpupoh.SearchRequest) (bool, uint64, error) {
			return pick.SearchPoH(ctx, r)
		}
		cleanup = func() {
			for _, a := range accs {
				_ = a.Close()
			}
		}
	}
	defer cleanup()

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	ok, nonce, err := search(ctx, gpupoh.SearchRequest{
		Base: 0, Count: hostHit + 1, Mod: mod,
		PrevHash: prev, MinerAddress: addr, FormulaVersion: 3,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "plen=%d SearchPoH: %v\n", plen, err)
		return 1
	}
	if !ok || nonce != hostHit {
		fmt.Fprintf(os.Stderr, "plen=%d mismatch ok=%v nonce=%d hostHit=%d\n", plen, ok, nonce, hostHit)
		return 1
	}
	fmt.Printf("OK plen=%d nonce=%d\n", plen, nonce)
	return 0
}

func prefixPartsForLen(plen int) (prev, addr string) {
	if plen <= 0 {
		return "", ""
	}
	if plen <= 64 {
		return strings.Repeat("a", plen), ""
	}
	return strings.Repeat("b", 64), strings.Repeat("X", plen-64)
}

func pohWork(prev, addr string, nonce uint64) uint64 {
	msg := make([]byte, 0, len(prev)+len(addr)+8)
	msg = append(msg, prev...)
	msg = append(msg, addr...)
	var nb [8]byte
	binary.LittleEndian.PutUint64(nb[:], nonce)
	msg = append(msg, nb[:]...)
	sum := blake3.Sum256(msg)
	return binary.LittleEndian.Uint64(sum[0:8])
}
