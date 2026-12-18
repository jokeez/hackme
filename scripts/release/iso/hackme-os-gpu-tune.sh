#!/usr/bin/env bash
# HackMe OS — GPU performance mode (AMD amdgpu sysfs, NVIDIA persistence).
set -euo pipefail

STATE_DIR="/run/hackme-os"
mkdir -p "$STATE_DIR"
LOG="${STATE_DIR}/gpu-tune.log"
exec >>"$LOG" 2>&1
echo "[hackme-os-gpu] $(date -u +%Y-%m-%dT%H:%M:%SZ)"

# --- AMD (Polaris / RDNA via amdgpu) ---
shopt -s nullglob
for card in /sys/class/drm/card*/device; do
  [[ -d "$card" ]] || continue
  echo "[hackme-os-gpu] AMD card: $card"
  if [[ -f "${card}/power_dpm_force_performance_level" ]]; then
    echo high >"${card}/power_dpm_force_performance_level" 2>/dev/null || \
      echo performance >"${card}/power_dpm_force_performance_level" 2>/dev/null || true
  fi
  if [[ -f "${card}/power_dpm_state" ]]; then
    echo performance >"${card}/power_dpm_state" 2>/dev/null || true
  fi
  # Compute profile (kernel 5.11+)
  if [[ -f "${card}/pp_power_profile_mode" ]]; then
    # mode 1 = compute on many Polaris/RDNA boards
    echo 1 >"${card}/pp_power_profile_mode" 2>/dev/null || true
  fi
  # Fan: auto
  if [[ -f "${card}/pwm1_enable" ]]; then
    echo 2 >"${card}/pwm1_enable" 2>/dev/null || true
  fi
  # Direct OC is applied from the dashboard Hardware tune tab, not blindly at boot.
  if [[ -f "${card}/pp_od_clk_voltage" ]]; then
    echo "[hackme-os-gpu] AMD clocks ready for dashboard apply"
  fi
done

# --- NVIDIA ---
# nvidia-smi can hang when the driver is installed and no NVIDIA GPU is present.
# Boot tuning must finish so the dashboard node can start.
if command -v nvidia-smi >/dev/null 2>&1; then
  timeout 8 nvidia-smi -pm 1 2>/dev/null || true
  # Leave stock power and clocks. Hardware tune applies limits and locks directly.
  timeout 8 nvidia-smi --query-gpu=index,name,clocks.current.graphics,clocks.current.memory,power.limit --format=csv,noheader 2>/dev/null || true
  echo "[hackme-os-gpu] nvidia persistence on; clocks left at driver defaults"
fi

# OpenCL ICD sanity
if command -v clinfo >/dev/null 2>&1; then
  timeout 8 clinfo -l 2>/dev/null | head -20 >"${STATE_DIR}/opencl-ls.txt" || true
fi
lspci 2>/dev/null | grep -iE 'vga|3d|display' >"${STATE_DIR}/pci-gpu.txt" || true

echo "[hackme-os-gpu] done"
