package accounts

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOriginConfiguration(t *testing.T) {
	for _, test := range []struct {
		origin       string
		production   bool
		registration bool
		valid        bool
	}{
		{"", true, false, true},
		{"http://localhost:8098", false, true, true},
		{"https://shop.example.org:8443", true, false, true},
		{"https://shop.example.org", true, true, false},
		{"https://shop.example.org", false, true, false},
		{"http://localhost:8098", true, false, false},
		{"http://127.0.0.1:8098", false, true, false},
		{"https://shop.example.org/", true, false, false},
		{"https://shop.example.org:443", true, false, false},
		{"http://localhost:0", false, true, false},
		{"https://shop.example.org?ignored", true, false, false},
		{"https://shop.example.org@foreign.example.org", true, false, false},
	} {
		s, err := New(nil, test.origin, test.production, test.registration)
		if (err == nil) != test.valid {
			t.Errorf("origin %q, production=%t, registration=%t: %v", test.origin, test.production, test.registration, err)
		}
		if err == nil && test.origin != "" && s.web.Config.RPOrigins[0] != test.origin {
			t.Errorf("unexpected RP origin %q", s.web.Config.RPOrigins[0])
		}
	}
}

func TestProductionRegistrationAndSessionCookie(t *testing.T) {
	const origin = "https://shop.example.org:8443"
	s, err := New(nil, origin, true, false)
	if err != nil {
		t.Fatal(err)
	}
	if s.web.Config.RPID != "shop.example.org" {
		t.Fatal("configured origin port became part of the RP ID")
	}

	w := httptest.NewRecorder()
	s.setCookie(w, "session", randomID(32), sessionLifetime)
	cookie := w.Result().Cookies()[0]
	if cookie.Name != "__Host-shop-session" || cookie.Path != "/" ||
		!cookie.Secure || !cookie.HttpOnly || cookie.Domain != "" ||
		cookie.SameSite != http.SameSiteStrictMode {
		t.Fatalf("unexpected cookie attributes: %s", cookie.Name)
	}

	handler := s.Handler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	for _, test := range []struct {
		path   string
		origin string
		status int
	}{
		{"/api/account/register/begin", origin, http.StatusNotFound},
		{"/api/account/register/finish", origin, http.StatusNotFound},
		{"/api/account/login/begin", "https://shop.example.org", http.StatusForbidden},
		{"/api/account/logout", "", http.StatusForbidden},
		{"/themes", origin, http.StatusForbidden},
	} {
		req := httptest.NewRequest(http.MethodPost, test.path, strings.NewReader("{}"))
		req.Header.Set("Origin", test.origin)
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if res.Code != test.status {
			t.Errorf("%s: got %d, want %d", test.path, res.Code, test.status)
		}
	}
}
