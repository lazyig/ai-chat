package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestMiddlewareRejectsDuplicateHeader(t *testing.T) {
	h := Middleware(Options{Header: "X-Auth-Request-Email", AllowedEmails: []string{"me@example.com"}})(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	req := httptest.NewRequest("GET", "/api/me", nil)
	req.Header.Add("X-Auth-Request-Email", "me@example.com")
	req.Header.Add("x-auth-request-email", "attacker@example.com")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("code = %d, want 401", rec.Code)
	}
}

func TestMiddleware(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(EmailFromContext(r.Context())))
	})
	tests := []struct {
		name     string
		opts     Options
		header   string
		value    string
		wantCode int
		wantBody string
	}{
		{"allowed exact", Options{Header: "X-Auth-Request-Email", AllowedEmails: []string{"me@example.com"}}, "X-Auth-Request-Email", "me@example.com", 200, "me@example.com"},
		{"allowed case-insensitive", Options{Header: "X-Auth-Request-Email", AllowedEmails: []string{"Me@Example.com"}}, "X-Auth-Request-Email", " ME@example.COM ", 200, "me@example.com"},
		{"not allowed", Options{Header: "X-Auth-Request-Email", AllowedEmails: []string{"me@example.com"}}, "X-Auth-Request-Email", "other@example.com", 403, ""},
		{"missing header", Options{Header: "X-Auth-Request-Email", AllowedEmails: []string{"me@example.com"}}, "", "", 401, ""},
		{"custom header", Options{Header: "X-Forwarded-Email", AllowedEmails: []string{"me@example.com"}}, "X-Forwarded-Email", "me@example.com", 200, "me@example.com"},
		{"custom header ignores default", Options{Header: "X-Forwarded-Email", AllowedEmails: []string{"me@example.com"}}, "X-Auth-Request-Email", "me@example.com", 401, ""},
		{"empty allow-list denies", Options{Header: "X-Auth-Request-Email"}, "X-Auth-Request-Email", "me@example.com", 403, ""},
		{"disabled no header", Options{Header: "X-Auth-Request-Email", Disabled: true}, "", "", 200, DevEmail},
		{"disabled with header", Options{Header: "X-Auth-Request-Email", Disabled: true}, "X-Auth-Request-Email", "Someone@x.io", 200, "someone@x.io"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := Middleware(tt.opts)(ok)
			req := httptest.NewRequest("GET", "/api/me", nil)
			if tt.header != "" {
				req.Header.Set(tt.header, tt.value)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != tt.wantCode {
				t.Fatalf("code = %d, want %d", rec.Code, tt.wantCode)
			}
			if tt.wantCode == 200 && rec.Body.String() != tt.wantBody {
				t.Fatalf("body = %q, want %q", rec.Body.String(), tt.wantBody)
			}
		})
	}
}
