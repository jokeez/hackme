#!/usr/bin/env python3
"""Exercise calibration output with a fake builder/benchmark; never use a GPU."""
import os
from pathlib import Path
import subprocess
import tempfile
import unittest

SCRIPT = Path(__file__).resolve().parents[1] / "ops" / "opencl_poh_calibrate.sh"

BENCH = r'''#!/usr/bin/env bash
npt="${HACKME_OPENCL_NPT:-32}"
loc="${HACKME_OPENCL_LOCAL:-64}"
# Emulate Polaris' effective config, not just the requested environment.
if (( npt > 2 && loc == 0 )); then loc=64; fi
if [[ "${HACKME_OPENCL_BUILD_OPTS:-}" == *maxrregcount=32* ]]; then
  printf 'gpupoh ocl: driver rejected build opts\n'
fi
printf 'backend=opencl label="GPU #0 [OpenCL] launch_npt=%s launch_local=%s"\n' "$npt" "$loc"
printf 'MEDIAN_GHS=6.100 spread=2.0%%\n'
'''


class CalibrationLabels(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        with tempfile.TemporaryDirectory(prefix="ocl-calibration-labels-") as tmp:
            root = Path(tmp)
            bench = root / "fake-bench"
            bench.write_text(BENCH)
            bench.chmod(0o755)
            # The real script builds in a fresh mktemp directory. Copy the mock
            # to precisely its -o target instead of invoking any compiler/device.
            go = root / "go"
            go.write_text('''#!/usr/bin/env bash
set -eu
while (( $# )); do
  if [[ "$1" == -o ]]; then cp "$MOCK_BENCH" "$2"; exit 0; fi
  shift
done
exit 1
''')
            go.chmod(0o755)
            smi = root / "nvidia-smi"
            smi.write_text("#!/bin/sh\nexit 1\n")
            smi.chmod(0o755)
            env = dict(os.environ, PATH=f"{root}:{os.environ['PATH']}",
                       MOCK_BENCH=str(bench), TMPDIR=tmp)
            cls.output = subprocess.run(
                ["bash", str(SCRIPT)], env=env, text=True,
                capture_output=True, check=True, timeout=30,
            ).stdout

    def row(self, label):
        return next(line for line in self.output.splitlines() if line.startswith(label))

    def test_safety_override_is_visible(self):
        for npt in (8, 32):
            self.assertIn(f"effective: launch_npt={npt} launch_local=64",
                          self.row(f"nonces/thread={npt} local=0"))

    def test_baseline_still_reports_driver_picked(self):
        self.assertIn("effective: launch_npt=2 launch_local=0",
                      self.row("nonces/thread=2 local=0"))

    def test_driver_fallback_warning_is_preserved(self):
        self.assertIn("REJECTED by driver", self.row("opt-level=3 maxrregcount=32"))


if __name__ == "__main__":
    unittest.main()
