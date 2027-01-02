package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func desktopSessionTestReq(method, path string) *http.Request {
	req := httptest.NewRequest(method, "http://127.0.0.1:8080"+path, nil)
	req.RemoteAddr = "127.0.0.1:9"
	req.Host = "127.0.0.1:8080"
	return req
}

func TestDesktopSession_BootstrapExchangeAndForgedHeaders(t *testing.T) {
	t.Setenv("HACKME_DESKTOP_MODE", "1")
	t.Setenv("HACKME_ADMIN_TOKEN", "desktop-secret")
	t.Setenv("HACKME_DESKTOP_EXPOSE_ADMIN_TOKEN", "0")
	resetDesktopSessionForTest()
	initDesktopSession(t.TempDir())

	// Forged browser headers without the cookie must not yield the admin token.
	rec := httptest.NewRecorder()
	req := desktopSessionTestReq(http.MethodPost, "/api/desktop/local-auth")
	req.Header.Set("Origin", "http://127.0.0.1:8080")
	req.Header.Set("Referer", "http://127.0.0.1:8080/")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	handleDesktopLocalAuth(rec, req)
	var body map[string]any
	_ = json.NewDecoder(rec.Body).Decode(&body)
	if body["admin_token"] != nil {
		t.Fatalf("forged headers must not return admin_token, got %#v", body["admin_token"])
	}

	boot := desktopBootstrapForTest()
	if boot == "" {
		t.Fatal("expected bootstrap secret")
	}
	payload, _ := json.Marshal(map[string]string{"bootstrap": boot})
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/desktop/session", bytes.NewReader(payload))
	req.RemoteAddr = "127.0.0.1:9"
	req.Host = "127.0.0.1:8080"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://127.0.0.1:8080")
	handleDesktopSession(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("session exchange: %d %s", rec.Code, rec.Body.String())
	}
	var cookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == desktopSessionCookieName {
			cookie = c
		}
	}
	if cookie == nil || cookie.Value == "" || !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode {
		t.Fatalf("expected HttpOnly SameSite=Strict session cookie, got %#v", cookie)
	}

	// One-time: replaying the same bootstrap must fail.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/desktop/session", bytes.NewReader(payload))
	req.RemoteAddr = "127.0.0.1:9"
	req.Host = "127.0.0.1:8080"
	req.Header.Set("Content-Type", "application/json")
	handleDesktopSession(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("replayed bootstrap want 401, got %d %s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	req = desktopSessionTestReq(http.MethodPost, "/api/desktop/local-auth")
	req.Header.Set("Origin", "http://127.0.0.1:8080")
	req.Header.Set("Referer", "http://127.0.0.1:8080/")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.AddCookie(cookie)
	handleDesktopLocalAuth(rec, req)
	body = map[string]any{}
	_ = json.NewDecoder(rec.Body).Decode(&body)
	if body["admin_token"] != "desktop-secret" {
		t.Fatalf("session cookie must return admin_token, got %#v", body["admin_token"])
	}

	req = desktopSessionTestReq(http.MethodPost, "/api/orders/fund")
	req.Header.Set("Origin", "http://127.0.0.1:8080")
	req.Header.Set("Referer", "http://127.0.0.1:8080/")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	if desktopLoopbackAdminOK(req) {
		t.Fatal("forged headers without session cookie must not authorize Fund Orders")
	}
	req.AddCookie(cookie)
	if !desktopLoopbackAdminOK(req) {
		t.Fatal("session cookie + same-origin document should authorize desktop admin")
	}

	req = desktopSessionTestReq(http.MethodPost, "/api/desktop/session")
	req.RemoteAddr = "203.0.113.9:9"
	if rec = httptest.NewRecorder(); true {
		handleDesktopSession(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("remote session exchange want 404, got %d", rec.Code)
		}
	}
}

func TestDesktopSession_WrongBootstrapRejected(t *testing.T) {
	t.Setenv("HACKME_DESKTOP_MODE", "1")
	resetDesktopSessionForTest()
	initDesktopSession(t.TempDir())
	payload, _ := json.Marshal(map[string]string{"bootstrap": "00"})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/desktop/session", bytes.NewReader(payload))
	req.RemoteAddr = "127.0.0.1:9"
	req.Host = "127.0.0.1:8080"
	req.Header.Set("Content-Type", "application/json")
	handleDesktopSession(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong bootstrap want 401, got %d", rec.Code)
	}
}
