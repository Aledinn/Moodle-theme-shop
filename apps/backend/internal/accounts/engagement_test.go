package accounts

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"moodle-theme-shop-backend/internal/themes"
)

func TestThemeEngagement(t *testing.T) {
	db := moderationDB(t)
	s, err := New(db, "http://localhost:5173", false, true)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i <= 20; i++ {
		if _, err := db.ExecContext(t.Context(), `INSERT INTO themes (id,name,site,author,description,version)
			VALUES ($1,$2,'moodle.example.org','fixture','','1')`, i, fmt.Sprintf("Theme %d", i)); err != nil {
			t.Fatal(err)
		}
	}
	seed := func(name string) string {
		t.Helper()
		token := randomID(32)
		if _, err := db.ExecContext(t.Context(), "INSERT INTO shop_accounts (id,nickname) VALUES ($1,$1)", name); err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(t.Context(), `INSERT INTO shop_sessions (id,account_id,token_hash,expires_at)
			VALUES ($1,$1,$2,now()+INTERVAL '1 hour')`, name, tokenHash(token)); err != nil {
			t.Fatal(err)
		}
		return token
	}
	owner, other := seed("collector"), seed("visitor")
	router := s.Handler(themes.NewRouter(themes.NewCockroachStore(db)))
	send := func(method, path, token, origin string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "/api/account/"+path, nil)
		r.Header.Set("Origin", origin)
		if token != "" {
			r.AddCookie(&http.Cookie{Name: "shop-session", Value: token})
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		return w
	}
	request := func(method, path, token string, want int) *httptest.ResponseRecorder {
		t.Helper()
		w := send(method, path, token, s.origin)
		if w.Code != want {
			t.Fatalf("%s %s: got %d, want %d: %s", method, path, w.Code, want, w.Body)
		}
		return w
	}
	request("PUT", "themes/0/like", "", 401)
	if w := send("PUT", "themes/0/save", owner, "http://localhost:9999"); w.Code != 403 {
		t.Fatalf("cross-origin save status %d", w.Code)
	}
	type savedPage struct {
		Items []themes.ThemeSummary `json:"items"`
		Next  *string               `json:"nextCursor"`
	}
	saved := func(path, token string) savedPage {
		t.Helper()
		var result savedPage
		if err := json.Unmarshal(request("GET", path, token, 200).Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	status := func(token string) engagementView {
		t.Helper()
		var result engagementView
		if err := json.Unmarshal(request("GET", "themes/0/engagement", token, 200).Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	done := make(chan int, 2)
	for range 2 {
		go func() { done <- send("PUT", "themes/0/like", owner, s.origin).Code }()
	}
	for range 2 {
		if code := <-done; code != 200 && code != 409 {
			t.Fatalf("concurrent like returned %d", code)
		}
	}
	for i := 0; i <= 20; i++ {
		request("PUT", fmt.Sprintf("themes/%d/save", i), owner, 200)
	}
	request("PUT", "themes/0/save", owner, 200)
	if got := status(owner); got != (engagementView{Likes: 1, Liked: true, Saved: true, SignedIn: true}) {
		t.Fatalf("incorrect owner state: %+v", got)
	}
	if got := status(""); got != (engagementView{Likes: 1}) {
		t.Fatalf("public state leaked private info: %+v", got)
	}
	first := saved("saved-themes", owner)
	if len(first.Items) != 20 || first.Items[0].Id != "0" || first.Next == nil {
		t.Fatalf("first page incorrect: %+v", first)
	}
	next := saved("saved-themes?after="+*first.Next, owner)
	if len(next.Items) != 1 || next.Items[0].Id != "20" || next.Next != nil {
		t.Fatalf("next page incorrect: %+v", next)
	}
	if got := saved("saved-themes?accountId=collector", other); len(got.Items) != 0 {
		t.Fatalf("another account's saved collection leaked: %+v", got)
	}
	if _, err := db.ExecContext(t.Context(), "UPDATE shop_accounts SET status='banned' WHERE id='collector'"); err != nil {
		t.Fatal(err)
	}
	request("DELETE", "themes/0/like", owner, 401)
	request("GET", "saved-themes", owner, 401)
	if _, err := db.ExecContext(t.Context(), "DELETE FROM themes WHERE id=0"); err != nil {
		t.Fatal(err)
	}
	request("GET", "themes/0/engagement", "", 404)
	request("PUT", "themes/0/save", other, 404)
	var remaining int
	if err := db.QueryRowContext(t.Context(), `SELECT (SELECT count(*) FROM shop_saved_themes WHERE theme_id=0)
		+ (SELECT count(*) FROM shop_theme_likes WHERE theme_id=0)`).Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("removed theme interactions remain: %d (%v)", remaining, err)
	}
}
