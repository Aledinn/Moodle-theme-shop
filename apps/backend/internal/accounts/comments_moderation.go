package accounts

import (
	"context"
	"database/sql"
	"net/http"
)

type commentModerationView struct {
	ID       string `json:"id"`
	ThemeID  string `json:"themeId"`
	Revision string `json:"revision"`
	Body     string `json:"body"`
	Reason   string `json:"reason"`
	Current  bool   `json:"current"`
}

func (s *Service) reportComment(_ http.ResponseWriter, r *http.Request) (any, error) {
	id, err := moderationID(r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	var input reviewInput
	if err := readJSON(r, &input); err != nil {
		return nil, err
	}
	reason, err := checkReason(input.Reason)
	if err != nil {
		return nil, err
	}
	_, err = s.mutate(r, false, func(ctx context.Context, tx *sql.Tx, u user, _ session) error {
		var revision, body string
		err := tx.QueryRowContext(ctx, `SELECT revision::STRING,body FROM shop_theme_comments
			WHERE id=$1 AND state='visible'`, id).Scan(&revision, &body)
		if err != nil {
			return missing(err, notFound)
		}
		if revision != input.Revision {
			return reviewConflict
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO shop_comment_reports (comment_id,reporter_id,revision,reason,body)
			VALUES ($1,$2,$3::INT8,$4,$5)
			ON CONFLICT (comment_id,revision,reporter_id) DO NOTHING`,
			id, u.id, revision, reason, body)
		return err
	})
	return nil, err
}

func (s *Service) moderationComments(reports bool) action {
	return func(_ http.ResponseWriter, r *http.Request) (any, error) {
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
		if err != nil {
			return nil, err
		}
		if !moderator(u) {
			return nil, forbidden
		}
		query := `SELECT id::STRING,theme_id::STRING,revision::STRING,body,''::STRING,owner_id IS NOT NULL
			FROM shop_theme_comments WHERE id>$1 AND state='pending' ORDER BY id LIMIT 10`
		if reports {
			query = `SELECT r.id::STRING,c.theme_id::STRING,r.revision::STRING,r.body,r.reason,
				c.revision=r.revision AND c.state='visible'
				FROM shop_comment_reports r JOIN shop_theme_comments c ON c.id=r.comment_id
				WHERE r.id>$1 AND r.resolution IS NULL ORDER BY r.id LIMIT 10`
		}
		rows, err := tx.QueryContext(ctx, query, after)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		items := []commentModerationView{}
		for rows.Next() {
			var item commentModerationView
			if err := rows.Scan(&item.ID, &item.ThemeID, &item.Revision, &item.Body, &item.Reason, &item.Current); err != nil {
				return nil, err
			}
			items = append(items, item)
		}
		return items, rows.Err()
	}
}

func (s *Service) reviewComment(_ http.ResponseWriter, r *http.Request) (any, error) {
	id, err := moderationID(r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	var input reviewInput
	if err := readJSON(r, &input); err != nil {
		return nil, err
	}
	reason, err := checkReason(input.Reason)
	if err != nil {
		return nil, err
	}
	next := "hidden"
	switch input.Action {
	case "approve":
		next = "visible"
	case "hide":
	default:
		return nil, badRequest
	}
	_, err = s.mutate(r, true, func(ctx context.Context, tx *sql.Tx, u user, _ session) error {
		if !moderator(u) {
			return forbidden
		}
		var updated string
		err := tx.QueryRowContext(ctx, `UPDATE shop_theme_comments SET state=$1,revision=revision+1
			WHERE id=$2 AND revision::STRING=$3 AND state='pending' AND owner_id IS DISTINCT FROM $4
			AND ($1<>'visible' OR owner_id IS NOT NULL)
			RETURNING id::STRING`, next, id, input.Revision, u.id).Scan(&updated)
		if err != nil {
			return missing(err, reviewConflict)
		}
		return moderationAudit(ctx, tx, u.id, input.Action+"-comment", updated, reason)
	})
	return nil, err
}

func (s *Service) resolveCommentReport(_ http.ResponseWriter, r *http.Request) (any, error) {
	id, err := moderationID(r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	var input reviewInput
	if err := readJSON(r, &input); err != nil {
		return nil, err
	}
	reason, err := checkReason(input.Reason)
	if err != nil {
		return nil, err
	}
	if input.Action != "resolve" && input.Action != "hide" {
		return nil, badRequest
	}
	_, err = s.mutate(r, true, func(ctx context.Context, tx *sql.Tx, u user, _ session) error {
		if !moderator(u) {
			return forbidden
		}
		var comment, reportRevision, currentRevision, state string
		var owner sql.NullString
		err := tx.QueryRowContext(ctx, `SELECT c.id::STRING,r.revision::STRING,c.revision::STRING,c.state,c.owner_id
			FROM shop_comment_reports r JOIN shop_theme_comments c ON c.id=r.comment_id
			WHERE r.id=$1 AND r.resolution IS NULL FOR UPDATE`, id).
			Scan(&comment, &reportRevision, &currentRevision, &state, &owner)
		if err != nil {
			return missing(err, notFound)
		}
		if owner.Valid && owner.String == u.id {
			return forbidden
		}
		if input.Action == "hide" {
			if currentRevision != reportRevision || state != "visible" {
				return reviewConflict
			}
			if _, err := tx.ExecContext(ctx, `UPDATE shop_theme_comments
				SET state='hidden',revision=revision+1 WHERE id=$1::INT8`, comment); err != nil {
				return err
			}
			if err := moderationAudit(ctx, tx, u.id, "hide-comment", comment, reason); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE shop_comment_reports SET resolution=$1 WHERE id=$2`, reason, id); err != nil {
			return err
		}
		return moderationAudit(ctx, tx, u.id, "resolve-comment-report", r.PathValue("id"), reason)
	})
	return nil, err
}
