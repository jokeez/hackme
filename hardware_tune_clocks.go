package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"hackme/internal/logsafe"
)

type gpuClockRow struct {
	Index    int
	CoreMHz  float64
	MemMHz   float64
	CoreMax  float64
	MemMax   float64
	Readable bool
}

func queryNVIDIAClockRows() []gpuClockRow {
	ctx, cancel := context.WithTimeout(context.Background(), nvidiaSMITimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "nvidia-smi",
		"--query-gpu=index,clocks.current.graphics,clocks.current.memory,clocks.max.graphics,clocks.max.memory",
		"--format=csv,noheader,nounits")
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return nil
	}
	var rows []gpuClockRow
	for _, line := range strings.Split(out.String(), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.Split(line, ",")
		if len(parts) < 5 {
			continue
		}
		idx, err := strconv.Atoi(strings.TrimSpace(parts[0]))
		if err != nil {
			continue
		}
		row := gpuClockRow{Index: idx, Readable: true}
		row.CoreMHz = parseClockMHz(parts[1])
		row.MemMHz = parseClockMHz(parts[2])
		row.CoreMax = parseClockMHz(parts[3])
		row.MemMax = parseClockMHz(parts[4])
		rows = append(rows, row)
	}
	return rows
}

func parseClockMHz(raw string) float64 {
	raw = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(raw), "MHz"))
	if raw == "" || strings.EqualFold(raw, "[N/A]") || strings.EqualFold(raw, "N/A") {
		return 0
	}
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil || v < 0 {
		return 0
	}
	return v
}

func attachNVIDIAClocks(dev *gpuTuneDevice, rows []gpuClockRow) {
	if dev == nil {
		return
	}
	for _, row := range rows {
		if row.Index != dev.Index {
			continue
		}
		dev.CoreClockMHz = row.CoreMHz
		dev.MemClockMHz = row.MemMHz
		dev.CoreClockMaxMHz = row.CoreMax
		dev.MemClockMaxMHz = row.MemMax
		dev.CanSetClocks = row.Readable && (row.CoreMax > 0 || row.MemMax > 0)
		return
	}
}

func clockTargetOK(want, max float64) error {
	if want <= 0 {
		return fmt.Errorf("clock must be > 0")
	}
	if want < 100 {
		return fmt.Errorf("clock %.0f MHz is below the safe floor", want)
	}
	if max > 0 && want > max {
		return fmt.Errorf("clock %.0f MHz is above driver max %.0f MHz", want, max)
	}
	return nil
}

func nvidiaTuneHelperPath() string {
	if p := strings.TrimSpace(os.Getenv("HACKME_NVIDIA_TUNE_HELPER")); p != "" {
		return p
	}
	return "/usr/local/libexec/hackme-nvidia-tune"
}

func nvidiaSMIPermissionDenied(detail string) bool {
	lower := strings.ToLower(detail)
	return strings.Contains(lower, "permission") || strings.Contains(lower, "not permitted")
}

func runNvidiaSMI(args ...string) (string, error) {
	out, err := runNvidiaSMIDirect(args...)
	if err == nil || os.Geteuid() == 0 || !nvidiaSMIPermissionDenied(out+" "+nvidiaTuneErrText(err)) {
		return out, err
	}
	helper := nvidiaTuneHelperPath()
	if _, statErr := os.Stat(helper); statErr != nil {
		return out, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sudo", append([]string{"-n", helper}, args...)...)
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	helperErr := cmd.Run()
	detail := strings.TrimSpace(buf.String())
	if detail == "" {
		detail = out
	}
	return detail, helperErr
}

func nvidiaTuneErrText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func runNvidiaSMIDirect(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "nvidia-smi", args...)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	return strings.TrimSpace(out.String()), err
}

func applyNVIDIAClocks(index int, coreMHz, memMHz float64, reset bool) (string, error) {
	idx := strconv.Itoa(index)
	if reset {
		coreOut, coreErr := runNvidiaSMI("-i", idx, "-rgc")
		memOut, memErr := runNvidiaSMI("-i", idx, "-rmc")
		detail := strings.TrimSpace(coreOut + "\n" + memOut)
		if coreErr != nil || memErr != nil {
			return detail, fmt.Errorf("reset clocks incomplete")
		}
		return detail, nil
	}
	var details []string
	if coreMHz > 0 {
		v := strconv.Itoa(int(coreMHz + 0.5))
		out, err := runNvidiaSMI("-i", idx, "-lgc", v+","+v)
		details = append(details, out)
		if err != nil {
			out2, err2 := runNvidiaSMI("-i", idx, "-lgc", v)
			details = append(details, out2)
			if err2 != nil {
				return strings.TrimSpace(strings.Join(details, "\n")), err2
			}
		}
	}
	if memMHz > 0 {
		v := strconv.Itoa(int(memMHz + 0.5))
		out, err := runNvidiaSMI("-i", idx, "-lmc", v+","+v)
		details = append(details, out)
		if err != nil {
			out2, err2 := runNvidiaSMI("-i", idx, "-lmc", v)
			details = append(details, out2)
			if err2 != nil {
				return strings.TrimSpace(strings.Join(details, "\n")), err2
			}
		}
	}
	return strings.TrimSpace(strings.Join(details, "\n")), nil
}

func amdCardDevicePath(index int) string {
	ents, err := os.ReadDir("/sys/class/drm")
	if err != nil {
		return ""
	}
	type card struct {
		num int
		dev string
	}
	var cards []card
	for _, ent := range ents {
		name := ent.Name()
		if !strings.HasPrefix(name, "card") {
			continue
		}
		num, err := strconv.Atoi(strings.TrimPrefix(name, "card"))
		if err != nil {
			continue
		}
		dev := filepath.Join("/sys/class/drm", name, "device")
		driver, err := filepath.EvalSymlinks(filepath.Join(dev, "driver"))
		if err != nil || !strings.EqualFold(filepath.Base(driver), "amdgpu") {
			continue
		}
		cards = append(cards, card{num: num, dev: dev})
	}
	sort.Slice(cards, func(i, j int) bool { return cards[i].num < cards[j].num })
	if index < 0 || index >= len(cards) {
		return ""
	}
	return cards[index].dev
}

func readAMDClocks(index int) gpuClockRow {
	row := gpuClockRow{Index: index}
	dev := amdCardDevicePath(index)
	if dev == "" {
		return row
	}
	raw, err := os.ReadFile(filepath.Join(dev, "pp_dpm_sclk"))
	if err == nil {
		row.CoreMHz, row.CoreMax = parseDPMClockTable(string(raw))
		row.Readable = row.CoreMHz > 0 || row.CoreMax > 0
	}
	raw, err = os.ReadFile(filepath.Join(dev, "pp_dpm_mclk"))
	if err == nil {
		row.MemMHz, row.MemMax = parseDPMClockTable(string(raw))
		row.Readable = row.Readable || row.MemMHz > 0 || row.MemMax > 0
	}
	return row
}

func parseDPMClockTable(raw string) (current, max float64) {
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		star := strings.Contains(line, "*")
		fields := strings.Fields(strings.ReplaceAll(line, "*", ""))
		var mhz float64
		for _, f := range fields {
			f = strings.TrimSuffix(strings.ToLower(f), "mhz")
			if v, err := strconv.ParseFloat(f, 64); err == nil && v > 10 {
				mhz = v
			}
		}
		if mhz > max {
			max = mhz
		}
		if star && mhz > 0 {
			current = mhz
		}
	}
	return current, max
}

func amdHighestDPMLevel(path string) (int, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	bestIdx := -1
	bestMHz := 0.0
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		idxText, rest, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		idx, err := strconv.Atoi(strings.TrimSpace(idxText))
		if err != nil || idx < 0 {
			continue
		}
		mhz := 0.0
		for _, f := range strings.Fields(strings.ReplaceAll(rest, "*", "")) {
			f = strings.TrimSuffix(strings.ToLower(f), "mhz")
			if v, err := strconv.ParseFloat(f, 64); err == nil && v > 10 {
				mhz = v
			}
		}
		if mhz > bestMHz {
			bestMHz = mhz
			bestIdx = idx
		}
	}
	if bestIdx < 0 {
		return 0, fmt.Errorf("AMD clock table %s has no usable level", filepath.Base(path))
	}
	return bestIdx, nil
}

func attachAMDClocks(dev *gpuTuneDevice) {
	if dev == nil {
		return
	}
	row := readAMDClocks(dev.Index)
	dev.CoreClockMHz = row.CoreMHz
	dev.MemClockMHz = row.MemMHz
	dev.CoreClockMaxMHz = row.CoreMax
	dev.MemClockMaxMHz = row.MemMax
	// AMD overdrive indexes and voltage formats differ by GPU family. Showing a
	// clock apply that the driver ignores is worse than leaving clocks read-only.
	dev.CanSetClocks = false
}

func fileExists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && !st.IsDir()
}

func applyAMDClocks(index int, coreMHz, memMHz float64, reset bool) (string, error) {
	_ = coreMHz
	_ = memMHz
	_ = reset
	if amdCardDevicePath(index) == "" {
		return "", fmt.Errorf("AMD GPU %d not found", index)
	}
	return "", fmt.Errorf("AMD clock apply is not available on this driver")
}

func clockPermissionHint(detail string) (code, hint string) {
	lower := strings.ToLower(detail)
	if strings.Contains(lower, "permission") || strings.Contains(lower, "not permitted") || os.Geteuid() != 0 {
		return "insufficient_permissions", "Clock changes need root. HackMe OS runs the node as root. A regular Linux install uses /usr/local/libexec/hackme-nvidia-tune."
	}
	return "gpu_clock_error", "Driver rejected the clock request. Stay within the reported max and reset clocks if the GPU becomes unstable."
}

func (a *app) handleHardwareTuneClocks(w http.ResponseWriter, raw map[string]json.RawMessage) {
	var body struct {
		GPUIndex     int     `json:"gpu_index"`
		CoreClockMHz float64 `json:"core_clock_mhz"`
		MemClockMHz  float64 `json:"mem_clock_mhz"`
		ResetClocks  bool    `json:"reset_clocks"`
	}
	b, _ := json.Marshal(raw)
	if err := json.Unmarshal(b, &body); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	if body.GPUIndex < 0 {
		http.Error(w, "gpu_index must be >= 0", http.StatusBadRequest)
		return
	}
	resp := a.buildHardwareTuneResponse()
	var dev *gpuTuneDevice
	for i := range resp.Devices {
		if resp.Devices[i].Index == body.GPUIndex {
			dev = &resp.Devices[i]
			break
		}
	}
	if dev == nil {
		http.Error(w, "GPU was not found on this computer", http.StatusBadRequest)
		return
	}
	if !body.ResetClocks {
		if body.CoreClockMHz <= 0 && body.MemClockMHz <= 0 {
			http.Error(w, "send core_clock_mhz and/or mem_clock_mhz, or reset_clocks", http.StatusBadRequest)
			return
		}
		if body.CoreClockMHz > 0 {
			if err := clockTargetOK(body.CoreClockMHz, dev.CoreClockMaxMHz); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
		}
		if body.MemClockMHz > 0 {
			if err := clockTargetOK(body.MemClockMHz, dev.MemClockMaxMHz); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
		}
	}
	var detail string
	var err error
	if resp.NvidiaSMI || hostHasNVIDIAGPU() {
		detail, err = applyNVIDIAClocks(body.GPUIndex, body.CoreClockMHz, body.MemClockMHz, body.ResetClocks)
	} else {
		detail, err = applyAMDClocks(body.GPUIndex, body.CoreClockMHz, body.MemClockMHz, body.ResetClocks)
	}
	if err != nil {
		code, hint := clockPermissionHint(detail + " " + err.Error())
		log.Printf("hardware tune: GPU %s clocks: %s: %s", logsafe.ID(strconv.Itoa(body.GPUIndex)), logsafe.Err(err), logsafe.ID(detail))
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"code":   code,
			"error":  err.Error(),
			"detail": detail,
			"hint":   hint,
		})
		return
	}
	after := a.buildHardwareTuneResponse()
	appliedCore, appliedMem := 0.0, 0.0
	for _, d := range after.Devices {
		if d.Index == body.GPUIndex {
			appliedCore = d.CoreClockMHz
			appliedMem = d.MemClockMHz
			break
		}
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":                     true,
		"reset_clocks":           body.ResetClocks,
		"requested_core_mhz":     body.CoreClockMHz,
		"requested_mem_mhz":      body.MemClockMHz,
		"applied_core_clock_mhz": appliedCore,
		"applied_mem_clock_mhz":  appliedMem,
		"detail":                 detail,
		"note":                   "Clocks apply immediately. Reset if the rig becomes unstable.",
	})
}
