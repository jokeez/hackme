package main

import (
	"errors"
	"net/url"
	"testing"
)

func TestTelegramErrForLogDropsRequestURL(t *testing.T) {
	ue := &url.Error{Op: "Get", URL: "https://api.telegram.org/bot123456:SECRET/getUpdates", Err: errors.New("dial tcp: connection refused")}
	got := telegramErrForLog(ue)
	if got == nil || got.Error() != "dial tcp: connection refused" {
		t.Fatalf("got %v", got)
	}
	if errors.Is(got, ue) {
		t.Fatal("logged error still wraps the request URL")
	}
}
