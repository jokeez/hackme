package main

import (
	"log"
	"net/http"
	"strings"
)

// writeFuzzPublicError quotes diagnostic fields onto one log line and returns a constant client reason.
func writeFuzzPublicError(w http.ResponseWriter, status int, kind, reason string, err error) {
	if err != nil {
		log.Printf("coordinator kind=%q error=%q", kind, err.Error())
	}
	if strings.TrimSpace(reason) == "" {
		reason = kind + " failed"
	}
	http.Error(w, reason, status)
}

// fuzzSubmitPublicReason maps submit failures to a short client reason.
// SQL and wrapped internals stay off the worker response.
func fuzzSubmitPublicReason(err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	switch {
	case strings.Contains(msg, "lease expired"):
		return "work item lease expired"
	case strings.Contains(msg, "another worker"):
		return "work item leased by another worker"
	case strings.Contains(msg, "not leased"):
		return "work item not leased"
	case strings.Contains(msg, "mismatch"):
		return "submit payload mismatch"
	case strings.Contains(msg, "worker_id required"):
		return "worker_id required"
	default:
		return "submit failed"
	}
}
