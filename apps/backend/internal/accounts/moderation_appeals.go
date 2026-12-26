package accounts

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
)

type appealView struct {
	ID             string          `json:"id"`
	SubmissionID   string          `json:"submissionId"`
	Reason         string          `json:"reason"`
	DecisionReason string          `json:"decisionReason"`
	Evidence       json.RawMessage `json:"evidence"`
}

func (s *Service) appealSubmission(_ http.ResponseWriter, r *http.Request) (any, error) {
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
		var revision string
		err := tx.QueryRowContext(ctx, `SELECT revision::STRING FROM shop_theme_submissions
			WHERE id=$1 AND owner_id=$2 AND state IN ('rejected','unpublished') FOR UPDATE`, id, u.id).
			Scan(&revision)
		if err != nil {
			return missing(err, notFound)
		}
		if revision != input.Revision {
			return reviewConflict
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO shop_moderation_appeals (submission_id,revision,reason,decision_reason,decision_content)
			SELECT id,revision,$2,reason,decision_content FROM shop_theme_submissions
			WHERE id=$1 ON CONFLICT (submission_id,revision) DO NOTHING`, id, reason)
		return err
	})
	return nil, err
}

func (s *Service) listAppeals(_ http.ResponseWriter, r *http.Request) (any, error) {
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
	rows, err := tx.QueryContext(ctx, `SELECT id::STRING,submission_id::STRING,reason,decision_reason,decision_content
		FROM shop_moderation_appeals WHERE id>$1 AND resolution IS NULL ORDER BY id LIMIT 10`, after)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []appealView{}
	for rows.Next() {
		var item appealView
		if err := rows.Scan(&item.ID, &item.SubmissionID, &item.Reason, &item.DecisionReason, &item.Evidence); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (s *Service) resolveAppeal(_ http.ResponseWriter, r *http.Request) (any, error) {
	id, err := moderationID(r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	reason, err := requestReason(r)
	if err != nil {
		return nil, err
	}
	_, err = s.mutate(r, true, func(ctx context.Context, tx *sql.Tx, u user, _ session) error {
		if !moderator(u) {
			return forbidden
		}
		var updated string
		err := tx.QueryRowContext(ctx, `UPDATE shop_moderation_appeals AS a SET resolution=$1
			FROM shop_theme_submissions AS s WHERE a.id=$2 AND a.resolution IS NULL
			AND s.id=a.submission_id AND s.owner_id IS DISTINCT FROM $3 RETURNING a.id::STRING`,
			reason, id, u.id).Scan(&updated)
		if err != nil {
			return missing(err, notFound)
		}
		return moderationAudit(ctx, tx, u.id, "resolve-appeal", updated, reason)
	})
	return nil, err
}

func supersedeSubmissionAppeal(ctx context.Context, tx *sql.Tx, id int64) error {
	_, err := tx.ExecContext(ctx, `UPDATE shop_moderation_appeals
		SET resolution='Superseded by unpublication. You can request review of the new decision.'
		WHERE submission_id=$1 AND resolution IS NULL`, id)
	return err
}

func supersedePublishedAppeal(ctx context.Context, tx *sql.Tx, publicID int64) error {
	var submissionID int64
	err := tx.QueryRowContext(ctx, `SELECT id FROM shop_theme_submissions
		WHERE public_id=$1 FOR UPDATE`, publicID).Scan(&submissionID)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	return supersedeSubmissionAppeal(ctx, tx, submissionID)
}
