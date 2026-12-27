package lanpool

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

const (
	// MaxWorkerIDLen matches the coordinator claim/submit worker_id limit.
	MaxWorkerIDLen = 128
	// MaxRigNameLen caps the display name stored beside a heartbeat.
	MaxRigNameLen = 128
	// MaxRigs caps how many distinct heartbeats the registry keeps.
	// Live pools sit far below this; the cap stops an unbounded id flood.
	MaxRigs = 4096
)

// ValidWorkerID accepts the same ids claim and submit already require.
func ValidWorkerID(id string) bool {
	if id == "" || len(id) > MaxWorkerIDLen {
		return false
	}
	for _, c := range id {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_', c == '.':
		default:
			return false
		}
	}
	return true
}

// ValidRigName allows an empty name (the registry then stores the worker id).
// A provided name is capped and must not contain control characters.
func ValidRigName(name string) bool {
	if name == "" {
		return true
	}
	if len(name) > MaxRigNameLen || !utf8.ValidString(name) {
		return false
	}
	for _, c := range name {
		if c < 0x20 || c == 0x7f {
			return false
		}
	}
	return true
}

func checkPushWorkIdentity(b PushWorkBody) (id, name string, err error) {
	id = strings.TrimSpace(b.WorkerID)
	if id == "" {
		return "", "", fmt.Errorf("worker_id required")
	}
	if !ValidWorkerID(id) {
		return "", "", fmt.Errorf("invalid worker_id")
	}
	name = strings.TrimSpace(b.Name)
	if !ValidRigName(name) {
		return "", "", fmt.Errorf("invalid name")
	}
	if name == "" {
		name = id
	}
	return id, name, nil
}
