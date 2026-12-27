package accounts

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"moodle-theme-shop-backend/internal/themes"
)

func TestThemeComments(t *testing.T) {
	db := moderationDB(t)
	s, err := New(db, "http://localhost:5173", false, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("SHOP_ABUSE_KEY", base64.StdEncoding.EncodeToString(make([]byte, 32)))
	t.Setenv("SHOP_LIMIT_COMMUNITY_NEW_ACCOUNT", "100")
	t.Setenv("SHOP_LIMIT_COMMUNITY_ACCOUNT", "100")
	t.Setenv("SHOP_LIMIT_COMMUNITY_IP", "100")
	if err := s.ConfigureAbuse(); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), `INSERT INTO themes (id,name,site,author,description,version)
		VALUES (0,'Curated','moodle.example.org','fixture','','1')`); err != nil {
		t.Fatal(err)
	}
	seed := func(name, role string) string {
		t.Helper()
		token := randomID(32)
		if _, err := db.ExecContext(t.Context(), "INSERT INTO shop_accounts (id,nickname,role) VALUES ($1,$1,$2)", name, role); err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(t.Context(), `INSERT INTO shop_sessions (id,account_id,token_hash,expires_at)
			VALUES ($1,$1,$2,now()+INTERVAL '1 hour')`, name, tokenHash(token)); err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(t.Context(), "INSERT INTO shop_agreements (account_id,version) VALUES ($1,$2)", name, agreementVersion); err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		s.setCookie(w, "session", token, time.Hour)
		return w.Result().Cookies()[0].Value
	}
	owner, other, staff := seed("commenter", "member"), seed("reader", "member"), seed("reviewer", "moderator")
	router := s.Handler(themes.NewRouter(themes.NewCockroachStore(db)))
	request := func(method, path, token, body string, status int) string {
		t.Helper()
		r := httptest.NewRequest(method, "/api/account/"+path, strings.NewReader(body))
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
	const collection = "themes/0/comments"
	type page struct {
		Items []commentView `json:"items"`
		Next  *string       `json:"nextCursor"`
	}
	load := func(path, token string) page {
		t.Helper()
		var result page
		if err := json.Unmarshal([]byte(request("GET", path, token, "", 200)), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	const original = `{"body":"<b>literal markup</b>","requestKey":"00000000-0000-0000-0000-000000000001"}`
	request("POST", collection, "", original, 401)
	if _, err := db.ExecContext(t.Context(), "DELETE FROM shop_agreements WHERE account_id='commenter'"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), `INSERT INTO shop_agreements (account_id,version)
		VALUES ('commenter','2026-12-21-draft1')`); err != nil {
		t.Fatal(err)
	}
	request("POST", collection, owner, original, 403)
	request("POST", "agreements", owner, fmt.Sprintf(`{"agreement":%q,"accepted":true}`, agreementVersion), 204)
	request("POST", collection, owner, original, 204)
	request("POST", collection, owner, original, 204)
	if got := load(collection, ""); len(got.Items) != 0 {
		t.Fatalf("public API exposed pending comments: %+v", got)
	}
	got := load(collection, owner)
	if len(got.Items) != 1 || got.Items[0].State != "pending" || got.Items[0].Body != "<b>literal markup</b>" {
		t.Fatalf("pending comment was duplicated or changed: %+v", got)
	}
	id := got.Items[0].ID
	request("PUT", "comments/"+id, other, `{"body":"Someone else's edit","revision":"1"}`, 404)
	request("POST", "moderation/comments/"+id, staff, `{"action":"approve","reason":"Checked","revision":"1"}`, 204)
	if got := load(collection, ""); len(got.Items) != 1 || got.Items[0].Nickname != "commenter" {
		t.Fatalf("approval did not publish the comment: %+v", got)
	}
	request("POST", "comments/"+id+"/report", other, `{"reason":"Please review","revision":"2"}`, 204)
	request("POST", "comments/"+id+"/report", other, `{"reason":"Duplicate","revision":"2"}`, 204)
	var reports []commentModerationView
	if err := json.Unmarshal([]byte(request("GET", "moderation/comment-reports", staff, "", 200)), &reports); err != nil ||
		len(reports) != 1 || !reports[0].Current {
		t.Fatalf("expected one current report: %+v (%v)", reports, err)
	}
	request("POST", "moderation/comment-reports/"+reports[0].ID, staff, `{"action":"resolve","reason":"Reviewed"}`, 204)
	request("POST", "comments/"+id+"/report", other, `{"reason":"Retry after dismissal","revision":"2"}`, 204)
	if result := request("GET", "moderation/comment-reports", staff, "", 200); strings.TrimSpace(result) != "[]" {
		t.Fatalf("late retry reopened a resolved report: %s", result)
	}
	request("POST", "comments/"+id+"/report", staff, `{"reason":"Separate report","revision":"2"}`, 204)
	if err := json.Unmarshal([]byte(request("GET", "moderation/comment-reports", staff, "", 200)), &reports); err != nil || len(reports) != 1 {
		t.Fatalf("expected separate report: %v (%v)", reports, err)
	}
	request("POST", "moderation/comment-reports/"+reports[0].ID, staff, `{"action":"hide","reason":"Removed"}`, 204)
	if got := load(collection, ""); len(got.Items) != 0 {
		t.Fatalf("public API exposed hidden comments: %+v", got)
	}

	if _, err := db.ExecContext(t.Context(), "UPDATE shop_accounts SET created_at=now()-INTERVAL '2 days' WHERE id='commenter'"); err != nil {
		t.Fatal(err)
	}
	for i := 2; i <= 12; i++ {
		request("POST", collection, owner, fmt.Sprintf(`{"body":"Comment %d","requestKey":"00000000-0000-0000-0000-%012d"}`, i, i), 204)
	}
	first := load(collection, "")
	if len(first.Items) != 10 || first.Next == nil {
		t.Fatalf("expected a full page and cursor: %+v", first)
	}
	last := load(collection+"?after="+*first.Next, "")
	if len(last.Items) != 1 || last.Next != nil {
		t.Fatalf("expected final page: %+v", last)
	}
	reported := first.Items[0]
	request("POST", "comments/"+reported.ID+"/report", other, `{"reason":"Review the content","revision":"1"}`, 204)
	request("PUT", "comments/"+reported.ID, owner, `{"body":"Reported then edited","revision":"1"}`, 204)
	if strings.Contains(request("GET", collection, "", "", 200), "Reported then edited") ||
		!strings.Contains(request("GET", "moderation/comments", staff, "", 200), "Reported then edited") {
		t.Fatal("editing an actively reported comment bypassed the moderation queue")
	}
	edit := last.Items[0]
	request("PUT", "comments/"+edit.ID, owner, `{"body":"Edited","revision":"1"}`, 204)
	last = load(collection+"?after="+*first.Next, "")
	if last.Items[0].Edited == nil || last.Items[0].Body != "Edited" {
		t.Fatalf("updated comment lacks edit information: %+v", last)
	}
	if _, err := db.ExecContext(t.Context(), "DELETE FROM shop_agreements WHERE account_id='commenter'"); err != nil {
		t.Fatal(err)
	}
	request("PUT", "comments/"+edit.ID, owner, `{"body":"Unaccepted edit","revision":"2"}`, 403)
	request("DELETE", "comments/"+edit.ID, owner, "", 204)
	request("DELETE", "comments/"+edit.ID, owner, "", 204)
	if _, err := db.ExecContext(t.Context(), "UPDATE shop_accounts SET status='banned' WHERE id='commenter'"); err != nil {
		t.Fatal(err)
	}
	request("POST", collection, owner, original, 401)
	orphan := seed("orphaned", "member")
	request("POST", collection, orphan, `{"body":"Private pending comment","requestKey":"00000000-0000-0000-0000-000000000022"}`, 204)
	var pending []commentModerationView
	if err := json.Unmarshal([]byte(request("GET", "moderation/comments", staff, "", 200)), &pending); err != nil || len(pending) != 2 {
		t.Fatalf("expected two pending comments: %+v (%v)", pending, err)
	}
	request("DELETE", "settings", orphan, "", 204)
	request("POST", "moderation/comments/"+pending[1].ID, staff, `{"action":"approve","reason":"Review","revision":"1"}`, 409)
	if strings.Contains(request("GET", collection, "", "", 200), "Private pending comment") {
		t.Fatal("account deletion exposed an ownerless pending comment")
	}
	if _, err := db.ExecContext(t.Context(), "DELETE FROM themes WHERE id=0"); err != nil {
		t.Fatal(err)
	}
	request("GET", collection, "", "", 404)
	request("POST", collection, other, original, 404)
}
