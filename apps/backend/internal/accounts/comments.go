package accounts

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

var commentRequestKey = regexp.MustCompile(`^[a-f0-9]{8}(?:-[a-f0-9]{4}){3}-[a-f0-9]{12}$`)

type commentInput struct {
	Body       string `json:"body"`
	RequestKey string `json:"requestKey"`
	Revision   string `json:"revision"`
}

type commentView struct {
	ID       string     `json:"id"`
	Revision string     `json:"revision"`
	Nickname string     `json:"nickname"`
	Body     string     `json:"body"`
	State    string     `json:"state"`
	Own      bool       `json:"own"`
	Created  time.Time  `json:"created"`
	Edited   *time.Time `json:"edited"`
}

func (s *Service) commentRoutes(mux *http.ServeMux) {
	s.route(mux, "GET", "/themes/{id}/comments", s.themeComments)
	s.route(mux, "POST", "/themes/{id}/comments", s.addComment)
	s.route(mux, "PUT", "/comments/{id}", s.changeComment(false))
	s.route(mux, "DELETE", "/comments/{id}", s.changeComment(true))
	s.route(mux, "POST", "/comments/{id}/report", s.reportComment)
	s.route(mux, "GET", "/moderation/comments", s.moderationComments(false))
	s.route(mux, "GET", "/moderation/comment-reports", s.moderationComments(true))
	s.route(mux, "POST", "/moderation/comments/{id}", s.reviewComment)
	s.route(mux, "POST", "/moderation/comment-reports/{id}", s.resolveCommentReport)
}

func commentBody(value string) (string, error) {
	body := strings.TrimSpace(value)
	if body == "" || utf8.RuneCountInString(body) > 2000 || strings.ContainsRune(body, 0) {
		return "", failure{400, "Enter a plain-text comment of up to 2,000 characters."}
	}
	return body, nil
}

func (s *Service) themeComments(_ http.ResponseWriter, r *http.Request) (any, error) {
	id, err := engagementThemeID(r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	after, err := moderationCursor(r)
	if err != nil {
		return nil, err
	}
	ctx := r.Context()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	u, _, err := s.authenticated(r, tx, false)
	if err != nil && !errors.Is(err, unauthorized) {
		return nil, err
	}
	var exists bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM themes WHERE id=$1)`, id).Scan(&exists); err != nil {
		return nil, err
	}
	if !exists {
		return nil, notFound
	}
	var canPost bool
	if u.id != "" {
		canPost, err = currentAgreement(ctx, tx, u.id)
		if err != nil {
			return nil, err
		}
	}
	const pageSize = 10
	rows, err := tx.QueryContext(ctx, `SELECT c.id::STRING,c.revision::STRING,coalesce(a.nickname,'Deleted account'),
		c.body,c.state,coalesce(c.owner_id=$2,false),c.created_at,c.edited_at
		FROM shop_theme_comments c LEFT JOIN shop_accounts a ON a.id=c.owner_id
		WHERE c.theme_id=$1 AND c.id>$3 AND (c.state='visible' OR (c.state='pending' AND c.owner_id=$2))
		ORDER BY c.id LIMIT $4`, id, u.id, after, pageSize+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := struct {
		Items    []commentView `json:"items"`
		Next     *string       `json:"nextCursor"`
		SignedIn bool          `json:"signedIn"`
		CanPost  bool          `json:"canPost"`
	}{Items: []commentView{}, SignedIn: u.id != "", CanPost: canPost}
	for rows.Next() {
		var item commentView
		if err := rows.Scan(&item.ID, &item.Revision, &item.Nickname, &item.Body, &item.State,
			&item.Own, &item.Created, &item.Edited); err != nil {
			return nil, err
		}
		result.Items = append(result.Items, item)
	}
	if len(result.Items) > pageSize {
		result.Items = result.Items[:pageSize]
		next := result.Items[pageSize-1].ID
		result.Next = &next
	}
	return result, rows.Err()
}

func commentPublication(ctx context.Context, tx *sql.Tx, owner string) (string, error) {
	var state string
	err := tx.QueryRowContext(ctx, `SELECT CASE WHEN created_at > now()-INTERVAL '24 hours'
		THEN 'pending' ELSE 'visible' END FROM shop_accounts WHERE id=$1`, owner).Scan(&state)
	return state, err
}

func (s *Service) addComment(_ http.ResponseWriter, r *http.Request) (any, error) {
	id, err := engagementThemeID(r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	var input commentInput
	if err := readJSON(r, &input); err != nil {
		return nil, err
	}
	body, err := commentBody(input.Body)
	if err != nil {
		return nil, err
	}
	if !commentRequestKey.MatchString(input.RequestKey) {
		return nil, badRequest
	}
	_, err = s.mutate(r, false, func(ctx context.Context, tx *sql.Tx, u user, _ session) error {
		if err := requireCurrentAgreement(ctx, tx, u.id); err != nil {
			return err
		}
		state, err := commentPublication(ctx, tx, u.id)
		if err != nil {
			return err
		}
		var exists bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM themes WHERE id=$1)`, id).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return notFound
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO shop_theme_comments
			(theme_id,owner_id,request_key,body,state) VALUES ($1,$2,$3::UUID,$4,$5)
			ON CONFLICT (owner_id,request_key) DO NOTHING`, id, u.id, input.RequestKey, body, state)
		return err
	})
	return nil, err
}

func (s *Service) changeComment(remove bool) action {
	return func(_ http.ResponseWriter, r *http.Request) (any, error) {
		id, err := moderationID(r.PathValue("id"))
		if err != nil {
			return nil, err
		}
		var body string
		var input commentInput
		if !remove {
			if err := readJSON(r, &input); err != nil {
				return nil, err
			}
			body, err = commentBody(input.Body)
			if err != nil {
				return nil, err
			}
		}
		_, err = s.mutate(r, false, func(ctx context.Context, tx *sql.Tx, u user, _ session) error {
			var state, previous, revision string
			err := tx.QueryRowContext(ctx, `SELECT state,body,revision::STRING FROM shop_theme_comments
				WHERE id=$1 AND owner_id=$2 FOR UPDATE`, id, u.id).Scan(&state, &previous, &revision)
			if err != nil {
				return missing(err, notFound)
			}
			if remove {
				if state == "deleted" {
					return nil
				}
				_, err := tx.ExecContext(ctx, `UPDATE shop_theme_comments SET state='deleted',body='',
					revision=revision+1,edited_at=now() WHERE id=$1`, id)
				return err
			}
			if err := requireCurrentAgreement(ctx, tx, u.id); err != nil {
				return err
			}
			if state != "visible" && state != "pending" {
				return notFound
			}
			if previous == body {
				return nil
			}
			if revision != input.Revision {
				return reviewConflict
			}
			next, err := commentPublication(ctx, tx, u.id)
			if err != nil {
				return err
			}
			if state == "pending" {
				next = "pending"
			} else if next == "visible" {
				var reported bool
				if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM shop_comment_reports
					WHERE comment_id=$1 AND revision::STRING=$2 AND resolution IS NULL)`, id, revision).
					Scan(&reported); err != nil {
					return err
				}
				if reported {
					next = "pending"
				}
			}
			_, err = tx.ExecContext(ctx, `UPDATE shop_theme_comments SET state=$2,body=$3,
				revision=revision+1,edited_at=now() WHERE id=$1`, id, next, body)
			return err
		})
		return nil, err
	}
}
