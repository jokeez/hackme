package main

import (
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"
)

// Hub public GETs use a per-IP per-second allowRate (typically 20 public / 240 loopback).
const (
	coordPublicGETPerSec         = 20
	coordPublicGETLoopbackPerSec = 240
	coordPublicGETMaxKeys        = 4096
)

type coordRateSlot struct {
	sec   int64
	count int
}

var (
	coordPublicGETMu   sync.Mutex
	coordPublicGETHits = map[string]coordRateSlot{}
	coordPublicGETBan  = map[string]int64{}
)

func resetCoordPublicGETLimiter() {
	coordPublicGETMu.Lock()
	defer coordPublicGETMu.Unlock()
	coordPublicGETHits = map[string]coordRateSlot{}
	coordPublicGETBan = map[string]int64{}
}

func coordIPLoopback(raw string) bool {
	host := strings.TrimSpace(raw)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	ip, err := netip.ParseAddr(host)
	if err != nil || !ip.IsValid() {
		return false
	}
	if ip.Is4In6() {
		ip = ip.Unmap()
	}
	return ip.IsLoopback()
}

func coordPeerLoopback(r *http.Request) bool {
	if r == nil {
		return false
	}
	return coordIPLoopback(r.RemoteAddr)
}

func coordPublicGETLimit(r *http.Request) int {
	// Production coordinator binds loopback behind nginx :18083/:443, so RemoteAddr
	// is always 127.0.0.1. The 240 loopback budget is only for a true loopback
	// client. A proxied public IP must use the 20 req/s public cap.
	if coordIPLoopback(clientIPKey(r)) {
		return coordPublicGETLoopbackPerSec
	}
	if clientIPKey(r) == "" && coordPeerLoopback(r) {
		return coordPublicGETLoopbackPerSec
	}
	return coordPublicGETPerSec
}

func allowCoordRate(key string, limitPerSec int) bool {
	if limitPerSec <= 0 {
		return true
	}
	now := time.Now().Unix()
	coordPublicGETMu.Lock()
	defer coordPublicGETMu.Unlock()
	if until, banned := coordPublicGETBan[key]; banned {
		if until > now {
			return false
		}
		delete(coordPublicGETBan, key)
	}
	if len(coordPublicGETHits) >= coordPublicGETMaxKeys {
		for k, v := range coordPublicGETHits {
			if now-v.sec > 2 {
				delete(coordPublicGETHits, k)
			}
		}
		for k, until := range coordPublicGETBan {
			if until <= now {
				delete(coordPublicGETBan, k)
			}
		}
		if len(coordPublicGETHits) >= coordPublicGETMaxKeys {
			return false
		}
	}
	slot := coordPublicGETHits[key]
	if slot.sec != now {
		slot.sec = now
		slot.count = 0
	}
	slot.count++
	coordPublicGETHits[key] = slot
	if slot.count > limitPerSec*3 {
		coordPublicGETBan[key] = now + 15
	}
	return slot.count <= limitPerSec
}

// allowCoordPublicGET applies the hub-style per-IP limiter to coordinator public GETs.
func allowCoordPublicGET(w http.ResponseWriter, r *http.Request) bool {
	ip := clientIPKey(r)
	if ip == "" {
		ip = "unknown"
	}
	if allowCoordRate("public_get:"+ip, coordPublicGETLimit(r)) {
		return true
	}
	w.Header().Set("Retry-After", "1")
	http.Error(w, "rate limited", http.StatusTooManyRequests)
	return false
}
