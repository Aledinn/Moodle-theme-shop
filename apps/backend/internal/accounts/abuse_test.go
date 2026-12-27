package accounts

import (
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestAbuseTrustsOnlyConfiguredProxies(t *testing.T) {
	s := &Service{}
	t.Setenv("SHOP_ABUSE_KEY", base64.StdEncoding.EncodeToString(make([]byte, 32)))
	t.Setenv("SHOP_TRUSTED_PROXIES", "192.0.2.10/32")
	if err := s.ConfigureAbuse(); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		peer, header, want string
	}{
		{"192.0.2.20:9000", "198.51.100.10", "192.0.2.20"},
		{"192.0.2.10:9000", "198.51.100.10", "198.51.100.10"},
		{"192.0.2.10:9000", "198.51.100.10, 198.51.100.20", ""},
		{"192.0.2.10:9000", "", ""},
	} {
		r := httptest.NewRequest("POST", "/", nil)
		r.RemoteAddr = test.peer
		r.Header.Set("X-Forwarded-For", "203.0.113.10")
		if test.header != "" {
			r.Header.Set("X-Shop-Client-IP", test.header)
		}
		ip, err := s.abuse.clientAddress(r)
		if test.want == "" {
			if err == nil {
				t.Fatalf("accepted malformed proxy input: %#v", test)
			}
		} else if err != nil || ip.String() != test.want {
			t.Fatalf("address got %s (%v), want %s", ip, err, test.want)
		}
	}
}

func TestAbuseBudgetsAcrossReplicas(t *testing.T) {
	db := moderationDB(t)
	t.Setenv("SHOP_ABUSE_KEY", base64.StdEncoding.EncodeToString(make([]byte, 32)))
	t.Setenv("SHOP_LIMIT_LOGIN_GLOBAL", "4")
	t.Setenv("SHOP_LIMIT_LOGIN_IP", "2")
	t.Setenv("SHOP_LIMIT_LOGIN_NEW_ACCOUNT", "1")
	t.Setenv("SHOP_LIMIT_WRITE_NEW_ACCOUNT", "1")
	token := randomID(32)
	for _, statement := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO shop_accounts (id,nickname) VALUES ('new','new_account')`, nil},
		{`INSERT INTO shop_sessions (id,account_id,token_hash,expires_at) VALUES ('session','new',$1,now()+INTERVAL '1 hour')`, []any{tokenHash(token)}},
	} {
		if _, err := db.ExecContext(t.Context(), statement.sql, statement.args...); err != nil {
			t.Fatal(err)
		}
	}
	clock := time.Now().Truncate(time.Minute).Add(15 * time.Second)
	var instances [2]*Service
	for i := range instances {
		s, err := New(db, "http://localhost:5173", false, true)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.ConfigureAbuse(); err != nil {
			t.Fatal(err)
		}
		s.abuse.now = func() time.Time { return clock }
		instances[i] = s
	}

	allow := func(replica int, path, peer, spoof, cookie string, want int, body ...string) {
		t.Helper()
		r := httptest.NewRequest("POST", path, strings.NewReader(strings.Join(body, "")))
		r.RemoteAddr = peer
		r.Header.Set("X-Shop-Client-IP", spoof)
		r.Header.Set("X-Forwarded-For", spoof)
		if cookie != "" {
			r.AddCookie(&http.Cookie{Name: "shop-session", Value: cookie})
		}
		w := httptest.NewRecorder()
		s := instances[replica]
		_, err := s.protectWrite(w, r, path, func(_ http.ResponseWriter, _ *http.Request) (any, error) {
			return nil, nil
		})
		if want == 429 {
			var denied failure
			if !errors.As(err, &denied) || denied.status != 429 || w.Header().Get("Retry-After") == "" {
				t.Fatalf("expected bounded 429, got %v, headers %v", err, w.Header())
			}
		} else if err != nil {
			t.Fatalf("expected request to proceed, got %v", err)
		}
	}
	cookieWriter := httptest.NewRecorder()
	instances[0].setCookie(cookieWriter, "session", token, time.Hour)
	signedCookie := cookieWriter.Result().Cookies()[0].Value
	allow(0, "/login/begin", "192.0.2.1:8000", "198.51.100.12", "", 200)
	allow(1, "/login/begin", "192.0.2.1:9000", "198.51.100.13", "", 200)
	allow(1, "/login/begin", "192.0.2.1:8000", "198.51.100.14", "", 429)
	allow(0, "/login/begin", "192.0.2.2:8000", "", "", 200)
	allow(1, "/login/begin", "192.0.2.3:8000", "", "", 200)
	allow(0, "/login/begin", "192.0.2.4:8000", "", "", 429)
	allow(0, "/nickname", "192.0.2.1:8000", "", signedCookie, 200)
	allow(1, "/nickname", "192.0.2.2:8000", "", signedCookie, 429)
	clock = clock.Add(time.Minute)
	allow(0, "/login/begin", "192.0.2.1:8000", "", "", 200, `{"nickname":"NEW_ACCOUNT"}`)
	allow(1, "/login/begin", "192.0.2.1:8000", "", "", 429, `{"nickname":"new_account"}`)
	allow(1, "/login/begin", "192.0.2.2:8000", "", "", 200, `{"nickname":"new_account"}`)
	allow(1, "/verify/begin", "192.0.2.2:8000", "", signedCookie, 200)
	allow(0, "/add/begin", "192.0.2.2:8000", "", signedCookie, 200)
	allow(1, "/login/finish", "192.0.2.2:8000", "", "", 200)
	allow(1, "/recover/email", "192.0.2.1:8000", "", "", 200)
	allow(0, "/recover/begin", "192.0.2.1:8000", "", "", 200)

	key := instances[0].abuse.digest("restriction", "192.0.2.2")
	if _, err := db.ExecContext(t.Context(), `INSERT INTO shop_ip_restrictions (subject,expires_at)
		VALUES ($1,now()+INTERVAL '1 hour')`, key); err != nil {
		t.Fatal(err)
	}
	allow(0, "/submissions", "192.0.2.2:8000", "198.51.100.10", "", 429)
	// Unissued or pre-enable cookies cannot debit the sign-out budget or
	// represent a session once the shared controls are enabled.
	for range 3 {
		allow(0, "/logout", "192.0.2.2:8000", randomID(32), token, 200)
	}
	unsigned := httptest.NewRequest("GET", "/", nil)
	unsigned.AddCookie(&http.Cookie{Name: "shop-session", Value: token})
	if instances[0].cookieHash(unsigned, "session") != nil {
		t.Fatal("enabled abuse controls accepted a pre-enable unsigned cookie")
	}
	allow(1, "/logout", "192.0.2.2:8000", "", signedCookie, 200)
	if _, err := db.ExecContext(t.Context(), "UPDATE shop_ip_restrictions SET expires_at=now()-INTERVAL '1 second'"); err != nil {
		t.Fatal(err)
	}
	allow(1, "/submissions", "192.0.2.2:8000", "", "", 200)
	r := httptest.NewRequest("GET", "/api/account/state", strings.NewReader(""))
	r.RemoteAddr = "192.0.2.1:8000"
	w := httptest.NewRecorder()
	instances[0].Handler(http.NotFoundHandler()).ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatalf("ordinary reads share the write budget: status %d", w.Code)
	}
}
