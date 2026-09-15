package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAdminPUTMissingConfig(t *testing.T) {
	deadPortEnv(t)
	t.Setenv("ADMIN_KEY", "test-key")
	p := newProxy()

	req := httptest.NewRequest(http.MethodPut, "/v1/admin/config", strings.NewReader(`{"persist":true}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer test-key")
	rec := httptest.NewRecorder()
	p.handleAdmin(rec, req)

	code := rec.Code
	if code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", code)
	}
}

func TestAdminPUTInvalidJSON(t *testing.T) {
	deadPortEnv(t)
	t.Setenv("ADMIN_KEY", "test-key")
	p := newProxy()

	req := httptest.NewRequest(http.MethodPut, "/v1/admin/config", strings.NewReader(`{oops`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer test-key")
	rec := httptest.NewRecorder()
	p.handleAdmin(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
}

func TestAdminDisabledWithoutKey(t *testing.T) {
	deadPortEnv(t)
	t.Setenv("ADMIN_KEY", "")
	p := newProxy()

	req := httptest.NewRequest(http.MethodGet, "/v1/admin/config", nil)
	rec := httptest.NewRecorder()
	p.handleAdmin(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
}

func TestAdminAdminKey(t *testing.T) {
	deadPortEnv(t)
	t.Setenv("ADMIN_KEY", "sekret")
	p := newProxy()

	req := httptest.NewRequest(http.MethodGet, "/v1/admin/config", nil)
	rec := httptest.NewRecorder()
	p.handleAdmin(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("no token: status = %d, want 401", rec.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "/v1/admin/config", nil)
	req.Header.Set("Authorization", "Bearer sekret")
	rec = httptest.NewRecorder()
	p.handleAdmin(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("with token: status = %d, want 200", rec.Code)
	}
}
