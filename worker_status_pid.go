package main

import (
	"os"
	"strconv"
	"strings"

	"hackme/internal/workerlock"
)

// liveExternalWorkerpohPID reports the OS pid of a desktop/autostart workerpoh
// that is not a child of this node. worker/status used to leave pid 0 in that
// case even while the miner process was running.
func liveExternalWorkerpohPID(logRoot, workerID string) int {
	workerID = strings.TrimSpace(workerID)
	logRoot = strings.TrimSpace(logRoot)
	if workerID == "" || logRoot == "" {
		return 0
	}
	if !workerlock.Held("workerpoh", workerID, logRoot) {
		return 0
	}
	pid, err := workerlock.ReadPID("workerpoh", workerID, logRoot)
	if err != nil || pid <= 1 {
		return 0
	}
	if !workerStatusPIDAlive(pid) {
		return 0
	}
	return pid
}

func workerStatusPIDAlive(pid int) bool {
	if pid <= 1 {
		return false
	}
	_, err := os.Stat("/proc/" + strconv.Itoa(pid))
	return err == nil
}
