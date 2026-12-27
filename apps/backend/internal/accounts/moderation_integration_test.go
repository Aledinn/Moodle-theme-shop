package accounts

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"moodle-theme-shop-backend/internal/themes"
)

func moderationDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set TEST_DATABASE_URL to run CockroachDB integration checks")
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Close() })
	var version string
	if err := admin.QueryRowContext(t.Context(), "SELECT version()").Scan(&version); err != nil || !strings.Contains(version, "CockroachDB") {
		t.Fatalf("CockroachDB required: %s (%v)", version, err)
	}
	name := fmt.Sprintf("shop_moderation_test_%d", time.Now().UnixNano())
	if _, err := admin.ExecContext(t.Context(), "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec("DROP DATABASE " + name + " CASCADE"); err != nil {
			t.Error(err)
		}
	})
	u.Path = "/" + name
	db, err := sql.Open("postgres", u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	migrations, err := filepath.Glob("../../migrations/00[1-9]*.sql")
	if err != nil || len(migrations) < 6 {
		t.Fatalf("expected moderation and abuse migrations: %v (%v)", migrations, err)
	}
	for _, migration := range migrations {
		data, err := os.ReadFile(migration)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = db.ExecContext(t.Context(), string(data)); err != nil {
			t.Fatalf("%s: %v", migration, err)
		}
	}
	return db
}

func TestModerationWorkflow(t *testing.T) {
	db := moderationDB(t)
	s, err := New(db, "http://localhost:5173", false, true)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.CheckReady(t.Context()); err != nil {
		t.Fatal(err)
	}
	router := s.Handler(themes.NewRouter(themes.NewCockroachStore(db)))
	seed := func(nickname, role string, fresh bool) string {
		t.Helper()
		token := randomID(32)
		verified := time.Now().Add(-time.Hour)
		if fresh {
			verified = time.Now()
		}
		for _, statement := range []struct {
			sql  string
			args []any
		}{
			{`INSERT INTO shop_accounts (id,nickname,role) VALUES ($1,$1,$2)`, []any{nickname, role}},
			{`INSERT INTO shop_agreements (account_id,version) VALUES ($1,$2)`, []any{nickname, agreementVersion}},
			{`INSERT INTO shop_sessions (id,account_id,token_hash,verified_at,expires_at)
				VALUES ($1,$1,$2,$3,now()+INTERVAL '1 hour')`, []any{nickname, tokenHash(token), verified}},
		} {
			if _, err := db.ExecContext(t.Context(), statement.sql, statement.args...); err != nil {
				t.Fatal(err)
			}
		}
		return token
	}
	author := seed("author", "member", true)
	other := seed("other", "member", true)
	stale := seed("stale", "moderator", false)
	staff := seed("staff", "moderator", true)
	request := func(method, path, token, body string, status int) string {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", s.origin)
		if token != "" {
			r.AddCookie(&http.Cookie{Name: "shop-session", Value: token})
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s %s: got %d, want %d: %s", method, path, w.Code, status, w.Body)
		}
		return w.Body.String()
	}
	fixture, err := os.ReadFile("../../../../contracts/theme/fixtures/valid/no-rules.json")
	if err != nil {
		t.Fatal(err)
	}
	const submissions = "/api/account/submissions"
	const review = "/api/account/moderation/submissions"
	request("POST", "/themes", "", string(fixture), 403)
	request("POST", submissions, "", string(fixture), 401)
	var created struct{ ID string }
	if err := json.Unmarshal([]byte(request("POST", submissions, author, string(fixture), 200)), &created); err != nil || created.ID == "" {
		t.Fatalf("invalid submitted ID %q: %v", created.ID, err)
	}
	private := submissions + "/" + created.ID
	decision := review + "/" + created.ID
	request("PUT", private, other, string(fixture), 404)
	request("GET", "/api/themes/"+created.ID+"/download", "", "", 404)
	request("GET", review, other, "", 403)
	request("POST", decision, stale, `{"action":"approve","revision":"1","reason":"Checked"}`, 403)
	request("POST", decision, staff, `{"action":"approve","revision":"1","reason":"Checked"}`, 204)
	var items []submissionView
	if err := json.Unmarshal([]byte(request("GET", submissions, author, "", 200)), &items); err != nil || len(items) != 1 || items[0].PublicID == "" {
		t.Fatalf("missing public projection: %v (%v)", items, err)
	}
	publicID := items[0].PublicID
	download := "/api/themes/" + publicID + "/download"
	before := request("GET", download, "", "", 200)
	request("PUT", private, author, string(fixture), 200)
	request("POST", decision, staff, `{"action":"approve","revision":"1","reason":"Stale"}`, 409)
	request("POST", decision, staff, `{"action":"reject","revision":"3","reason":"Needs revision"}`, 204)
	request("POST", private+"/appeal", other, `{"revision":"4","reason":"Not mine"}`, 404)
	request("POST", private+"/appeal", author, `{"revision":"4","reason":"Please reconsider"}`, 204)
	request("PUT", private, author, string(fixture), 409)
	var appeals []appealView
	if err := json.Unmarshal([]byte(request("GET", "/api/account/moderation/appeals", staff, "", 200)), &appeals); err != nil || len(appeals) != 1 {
		t.Fatalf("expected one appeal: %v (%v)", appeals, err)
	}
	request("POST", "/api/account/moderation/appeals/"+appeals[0].ID, staff, `{"reason":"Rejection upheld"}`, 204)
	if !strings.Contains(request("GET", submissions, author, "", 200), "Rejection upheld") {
		t.Fatal("submitter did not receive appeal decision")
	}
	if after := request("GET", download, "", "", 200); after != before {
		t.Fatal("rejected draft changed public download")
	}
	report := "/api/account/themes/" + publicID + "/report"
	request("POST", report, other, `{"revision":"1","reason":"Review this theme"}`, 204)
	request("POST", report, other, `{"revision":"1","reason":"Duplicate"}`, 204)
	var reports []reportView
	if err := json.Unmarshal([]byte(request("GET", "/api/account/moderation/reports", staff, "", 200)), &reports); err != nil || len(reports) != 1 {
		t.Fatalf("expected one report: %v (%v)", reports, err)
	}
	if _, err := db.ExecContext(t.Context(), "UPDATE shop_accounts SET role='moderator' WHERE id='author'"); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"resolve", "unpublish"} {
		request("POST", "/api/account/moderation/reports/"+reports[0].ID, author,
			fmt.Sprintf(`{"action":%q,"reason":"Own report"}`, action), 403)
	}
	if _, err := db.ExecContext(t.Context(), "UPDATE shop_accounts SET role='member' WHERE id='author'"); err != nil {
		t.Fatal(err)
	}
	request("POST", "/api/account/moderation/reports/"+reports[0].ID, staff, `{"action":"resolve","reason":"Reviewed"}`, 204)
	request("POST", report, other, `{"revision":"1","reason":"A new concern"}`, 204)
	request("PUT", private, author, string(fixture), 200)
	if !strings.Contains(request("GET", submissions, author, "", 200), "Rejection upheld") {
		t.Fatal("resubmitting hid previous appeal decision")
	}
	request("POST", decision, staff, `{"action":"approve","revision":"5","reason":"Replacement reviewed"}`, 204)
	request("POST", report, other, `{"revision":"1","reason":"Details page was stale"}`, 409)
	request("POST", report, other, `{"revision":"2","reason":"Concern about replacement"}`, 204)
	if err := json.Unmarshal([]byte(request("GET", "/api/account/moderation/reports", staff, "", 200)), &reports); err != nil || len(reports) != 2 || reports[0].Current || !reports[1].Current {
		t.Fatalf("expected old and current reports: %v (%v)", reports, err)
	}
	request("POST", "/api/account/moderation/reports/"+reports[0].ID, staff,
		`{"action":"unpublish","reason":"Historical report"}`, 409)
	var nextCandidate map[string]any
	if err := json.Unmarshal(fixture, &nextCandidate); err != nil {
		t.Fatal(err)
	}
	nextCandidate["name"] = "Unreviewed replacement"
	draftJSON, err := json.Marshal(nextCandidate)
	if err != nil {
		t.Fatal(err)
	}
	request("PUT", private, author, string(draftJSON), 200)
	request("POST", decision, staff, `{"action":"reject","revision":"7","reason":"Replacement rejected"}`, 204)
	request("POST", private+"/appeal", author, `{"revision":"8","reason":"Review rejected replacement"}`, 204)
	request("POST", decision, staff, `{"action":"unpublish","revision":"8","reason":"Removed"}`, 204)
	if !strings.Contains(request("GET", submissions, author, "", 200), "Superseded by unpublication") {
		t.Fatal("unpublishing did not supersede the appeal of the earlier decision")
	}
	request("POST", private+"/appeal", author, `{"revision":"9","reason":"Review unpublication"}`, 204)
	if err := json.Unmarshal([]byte(request("GET", "/api/account/moderation/appeals", staff, "", 200)), &appeals); err != nil ||
		len(appeals) != 1 || appeals[0].DecisionReason != "Removed" ||
		strings.Contains(string(appeals[0].Evidence), "Unreviewed replacement") ||
		!strings.Contains(string(appeals[0].Evidence), "rules") {
		t.Fatalf("appeal evidence does not reflect the removed revision: %v (%v)", appeals, err)
	}
	if err := json.Unmarshal([]byte(request("GET", "/api/account/moderation/reports", staff, "", 200)), &reports); err != nil ||
		len(reports) != 2 || reports[0].Current || reports[0].ThemeID != "" || !strings.Contains(string(reports[0].Evidence), "rules") {
		t.Fatalf("removed theme report lost its evidence: %v (%v)", reports, err)
	}
	request("GET", download, "", "", 404)
	request("GET", "/themes/"+publicID, "", "", 404)
	request("POST", "/api/account/moderation/accounts/author", staff, `{"action":"ban","hours":1,"reason":"Repeated violations"}`, 204)
	request("PUT", private, author, string(fixture), 401)
	request("POST", "/api/account/moderation/accounts/author", staff, `{"action":"unban","reason":"Appeal granted"}`, 204)
	request("PUT", private, author, string(fixture), 401)
	if _, err := db.ExecContext(t.Context(), "DELETE FROM shop_accounts WHERE id='author'"); err != nil {
		t.Fatal(err)
	}
	var audited int
	if err := db.QueryRowContext(t.Context(), `SELECT count(*) FROM shop_moderation_audit
		WHERE target='account' AND target_account_id IS NULL`).Scan(&audited); err != nil || audited != 2 {
		t.Fatalf("account deletion did not clear audit target references: %d (%v)", audited, err)
	}
}
