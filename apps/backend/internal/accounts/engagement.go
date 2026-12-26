package accounts

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"

	"moodle-theme-shop-backend/internal/themes"
)

type engagementView struct {
	Likes    int64 `json:"likes"`
	Liked    bool  `json:"liked"`
	Saved    bool  `json:"saved"`
	SignedIn bool  `json:"signedIn"`
}

func (s *Service) engagementRoutes(mux *http.ServeMux) {
	s.route(mux, "GET", "/themes/{id}/engagement", s.themeEngagement)
	s.route(mux, "GET", "/saved-themes", s.savedThemes)
	for _, method := range []string{"PUT", "DELETE"} {
		s.route(mux, method, "/themes/{id}/like", s.changeEngagement(true, method == "PUT"))
		s.route(mux, method, "/themes/{id}/save", s.changeEngagement(false, method == "PUT"))
	}
}

func readEngagement(ctx context.Context, tx *sql.Tx, id int64, account string) (engagementView, error) {
	out := engagementView{SignedIn: account != ""}
	err := tx.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM shop_theme_likes WHERE theme_id=t.id),
		EXISTS (SELECT 1 FROM shop_theme_likes WHERE theme_id=t.id AND account_id=$2),
		EXISTS (SELECT 1 FROM shop_saved_themes WHERE theme_id=t.id AND account_id=$2)
		FROM themes t WHERE t.id=$1`, id, account).Scan(&out.Likes, &out.Liked, &out.Saved)
	return out, missing(err, notFound)
}

func (s *Service) themeEngagement(_ http.ResponseWriter, r *http.Request) (any, error) {
	id, err := engagementThemeID(r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	tx, err := s.db.BeginTx(r.Context(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	u, _, err := s.authenticated(r, tx, false)
	if err != nil && !errors.Is(err, unauthorized) {
		return nil, err
	}
	return readEngagement(r.Context(), tx, id, u.id)
}

func (s *Service) changeEngagement(like, add bool) action {
	return func(_ http.ResponseWriter, r *http.Request) (any, error) {
		id, err := engagementThemeID(r.PathValue("id"))
		if err != nil {
			return nil, err
		}
		var out engagementView
		_, err = s.mutate(r, false, func(ctx context.Context, tx *sql.Tx, u user, _ session) error {
			var exists bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM themes WHERE id=$1)`, id).Scan(&exists); err != nil {
				return err
			}
			if !exists {
				return notFound
			}
			var query string
			switch {
			case like && add:
				query = `INSERT INTO shop_theme_likes (theme_id,account_id) VALUES ($1,$2) ON CONFLICT DO NOTHING`
			case like:
				query = `DELETE FROM shop_theme_likes WHERE theme_id=$1 AND account_id=$2`
			case add:
				query = `INSERT INTO shop_saved_themes (theme_id,account_id) VALUES ($1,$2) ON CONFLICT DO NOTHING`
			default:
				query = `DELETE FROM shop_saved_themes WHERE theme_id=$1 AND account_id=$2`
			}
			if _, err := tx.ExecContext(ctx, query, id, u.id); err != nil {
				return err
			}
			out, err = readEngagement(ctx, tx, id, u.id)
			return err
		})
		return out, err
	}
}

func (s *Service) savedThemes(_ http.ResponseWriter, r *http.Request) (any, error) {
	after := int64(-1)
	if cursor := r.URL.Query().Get("after"); cursor != "" {
		id, err := engagementThemeID(cursor)
		if err != nil {
			return nil, err
		}
		after = id
	}
	ctx := r.Context()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	u, _, err := s.authenticated(r, tx, false)
	if err != nil {
		return nil, err
	}
	const pageSize = 20
	rows, err := tx.QueryContext(ctx, `SELECT t.id,t.name,t.site,t.author,t.description,t.version
		FROM shop_saved_themes s JOIN themes t ON t.id=s.theme_id
		WHERE s.account_id=$1 AND s.theme_id>$2 ORDER BY s.theme_id LIMIT $3`, u.id, after, pageSize+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := struct {
		Items []themes.ThemeSummary `json:"items"`
		Next  *string               `json:"nextCursor"`
	}{Items: []themes.ThemeSummary{}}
	for rows.Next() {
		var item themes.ThemeSummary
		if err := rows.Scan(&item.Id, &item.Name, &item.Site, &item.Author, &item.Description, &item.Version); err != nil {
			return nil, err
		}
		result.Items = append(result.Items, item)
	}
	if len(result.Items) > pageSize {
		result.Items = result.Items[:pageSize]
		text := result.Items[pageSize-1].Id
		result.Next = &text
	}
	return result, rows.Err()
}

func engagementThemeID(value string) (int64, error) {
	id, err := strconv.ParseInt(value, 10, 64)
	if err != nil || id < 0 || strconv.FormatInt(id, 10) != value {
		return 0, badRequest
	}
	return id, nil
}
