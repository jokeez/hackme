package main

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hackme/internal/workerlock"
)

func TestLiveExternalWorkerpohPIDReadsHeldLock(t *testing.T) {
	if os.Getenv("WORKER_STATUS_PID_HOLDER") == "1" {
		dir := os.Getenv("WORKER_STATUS_PID_DIR")
		wid := os.Getenv("WORKER_STATUS_PID_WID")
		g, err := workerlock.Acquire("workerpoh", wid, dir)
		if err != nil {
			fmt.Fprintf(os.Stderr, "acquire: %v\n", err)
			os.Exit(1)
		}
		defer g.Release()
		fmt.Println("READY")
		time.Sleep(45 * time.Second)
		return
	}

	dir := t.TempDir()
	wid := "status-pid-w"
	cmd := exec.Command(os.Args[0], "-test.run=^TestLiveExternalWorkerpohPIDReadsHeldLock$", "-test.v")
	cmd.Env = append(os.Environ(),
		"WORKER_STATUS_PID_HOLDER=1",
		"WORKER_STATUS_PID_DIR="+dir,
		"WORKER_STATUS_PID_WID="+wid,
	)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()

	ready := make(chan bool, 1)
	go func() {
		buf := make([]byte, 256)
		var acc string
		for {
			n, err := stdout.Read(buf)
			if n > 0 {
				acc += string(buf[:n])
				if strings.Contains(acc, "READY") {
					ready <- true
					return
				}
			}
			if err != nil {
				ready <- false
				return
			}
		}
	}()
	select {
	case ok := <-ready:
		if !ok {
			t.Fatal("holder child exited before READY")
		}
	case <-time.After(15 * time.Second):
		t.Fatal("holder child did not become READY")
	}

	got := liveExternalWorkerpohPID(dir, wid)
	if got != cmd.Process.Pid {
		t.Fatalf("pid=%d want holder %d", got, cmd.Process.Pid)
	}
}

func TestHandleWorkerStatusReportsHeldExternalPID(t *testing.T) {
	if os.Getenv("WORKER_STATUS_PID_HOLDER") == "1" {
		dir := os.Getenv("WORKER_STATUS_PID_DIR")
		wid := os.Getenv("WORKER_STATUS_PID_WID")
		g, err := workerlock.Acquire("workerpoh", wid, dir)
		if err != nil {
			fmt.Fprintf(os.Stderr, "acquire: %v\n", err)
			os.Exit(1)
		}
		defer g.Release()
		fmt.Println("READY")
		time.Sleep(45 * time.Second)
		return
	}

	dir := t.TempDir()
	logDir := filepath.Join(dir, "logs")
	if err := os.MkdirAll(filepath.Join(dir, "scripts", "ops"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "scripts", "ops", "worker_loop.sh"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HACKME_REPO_ROOT", dir)

	wid := "status-w"
	stamp := time.Now().UTC().Format("20060102T150405")
	logPath := filepath.Join(logDir, "workerpoh-"+wid+"-"+stamp+".log")
	if err := os.WriteFile(logPath, []byte("submit ok ghs=7.19 inst_ghs=7.19\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(os.Args[0], "-test.run=^TestHandleWorkerStatusReportsHeldExternalPID$", "-test.v")
	cmd.Env = append(os.Environ(),
		"WORKER_STATUS_PID_HOLDER=1",
		"WORKER_STATUS_PID_DIR="+logDir,
		"WORKER_STATUS_PID_WID="+wid,
	)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()

	ready := make(chan bool, 1)
	go func() {
		buf := make([]byte, 256)
		var acc string
		for {
			n, err := stdout.Read(buf)
			if n > 0 {
				acc += string(buf[:n])
				if strings.Contains(acc, "READY") {
					ready <- true
					return
				}
			}
			if err != nil {
				ready <- false
				return
			}
		}
	}()
	select {
	case ok := <-ready:
		if !ok {
			t.Fatal("holder child exited before READY")
		}
	case <-time.After(15 * time.Second):
		t.Fatal("holder child did not become READY")
	}

	a := &app{
		dataDir:  filepath.Join(dir, "data"),
		workerID: wid,
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/api/worker/status", nil)
	req.RemoteAddr = "127.0.0.1:9"
	req.Host = "127.0.0.1:8080"
	t.Setenv("HACKME_DESKTOP_MODE", "1")
	a.handleWorkerStatus(rec, req)
	if rec.Code != 200 {
		t.Fatalf("status %d %s", rec.Code, rec.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out["running"] != true {
		t.Fatalf("running=%v want true from fresh worker log", out["running"])
	}
	gotPID := int(asUint64(out["pid"]))
	if gotPID != cmd.Process.Pid {
		t.Fatalf("pid=%v want held CUDA/external miner pid %d", out["pid"], cmd.Process.Pid)
	}
	if out["external_worker"] != true {
		t.Fatalf("external_worker=%v want true for autostart miner", out["external_worker"])
	}
}
