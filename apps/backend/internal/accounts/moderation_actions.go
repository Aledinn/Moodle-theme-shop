package accounts

import (
	"context"
	"database/sql"
	"net/http"
	"strconv"
	"time"
)

type reasonInput struct {
	Reason string `json:"reason"`
}

func requestReason(r *http.Request) (string, error) {
	var input reasonInput
	if err := readJSON(r, &input); err != nil {
		return "", err
	}
	return checkReason(input.Reason)
}

func (s *Service) reportTheme(_ http.ResponseWriter, r *http.Request) (any, error) {
	id, err := moderationID(r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	reason, err := requestReason(r)
	if err != nil {
		return nil, err
	}
	_, err = s.mutate(r, false, func(ctx context.Context, tx *sql.Tx, u user, _ session) error {
		var exists bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM themes WHERE id=$1)`, id).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return notFound
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO shop_theme_reports (theme_id,reporter_id,reason)
			VALUES ($1,$2,$3) ON CONFLICT (theme_id,reporter_id) WHERE resolution IS NULL DO NOTHING`, id, u.id, reason)
		return err
	})
	return nil, err
}

type reportView struct {
	ID      string `json:"id"`
	ThemeID string `json:"themeId"`
	Reason  string `json:"reason"`
}

func (s *Service) listReports(_ http.ResponseWriter, r *http.Request) (any, error) {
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
	rows, err := tx.QueryContext(ctx, `SELECT id::STRING,coalesce(theme_id::STRING,''),reason
		FROM shop_theme_reports WHERE resolution IS NULL AND id>$1 ORDER BY id LIMIT 10`, after)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []reportView{}
	for rows.Next() {
		var item reportView
		if err := rows.Scan(&item.ID, &item.ThemeID, &item.Reason); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (s *Service) resolveReport(_ http.ResponseWriter, r *http.Request) (any, error) {
	id, err := moderationID(r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	var input struct {
		Action string `json:"action"`
		Reason string `json:"reason"`
	}
	if err := readJSON(r, &input); err != nil {
		return nil, err
	}
	reason, err := checkReason(input.Reason)
	if err != nil {
		return nil, err
	}
	if input.Action != "resolve" && input.Action != "unpublish" {
		return nil, badRequest
	}
	_, err = s.mutate(r, true, func(ctx context.Context, tx *sql.Tx, u user, _ session) error {
		if !moderator(u) {
			return forbidden
		}
		var themeID sql.NullInt64
		err := tx.QueryRowContext(ctx, `UPDATE shop_theme_reports SET resolution=$1
			WHERE id=$2 AND resolution IS NULL RETURNING theme_id`, reason, id).Scan(&themeID)
		if err != nil {
			return missing(err, notFound)
		}
		if input.Action == "unpublish" {
			if !themeID.Valid {
				return reviewConflict
			}
			var owner sql.NullString
			err := tx.QueryRowContext(ctx, `SELECT owner_id FROM shop_theme_submissions
				WHERE public_id=$1 FOR UPDATE`, themeID.Int64).Scan(&owner)
			if err != nil && err != sql.ErrNoRows {
				return err
			}
			if owner.Valid && owner.String == u.id {
				return forbidden
			}
			if _, err := tx.ExecContext(ctx, `UPDATE shop_theme_submissions
				SET state='unpublished',public_id=NULL,reason=$2,revision=revision+1,updated_at=now()
				WHERE public_id=$1`, themeID.Int64, reason); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM themes WHERE id=$1`, themeID.Int64); err != nil {
				return err
			}
			if err := moderationAudit(ctx, tx, u.id, "unpublish-reported-theme",
				strconv.FormatInt(themeID.Int64, 10), reason); err != nil {
				return err
			}
		}
		return moderationAudit(ctx, tx, u.id, "resolve-theme-report", r.PathValue("id"), reason)
	})
	return nil, err
}

type restrictionInput struct {
	Action string `json:"action"`
	Role   string `json:"role"`
	Hours  int    `json:"hours"`
	Reason string `json:"reason"`
}

func (s *Service) restrictAccount(_ http.ResponseWriter, r *http.Request) (any, error) {
	var input restrictionInput
	if err := readJSON(r, &input); err != nil {
		return nil, err
	}
	reason, err := checkReason(input.Reason)
	if err != nil {
		return nil, err
	}
	nickname := r.PathValue("nickname")
	if !nicknameRule.MatchString(nickname) || input.Hours < 0 || input.Hours > 24*365 {
		return nil, badRequest
	}
	_, err = s.mutate(r, true, func(ctx context.Context, tx *sql.Tx, u user, _ session) error {
		if !moderator(u) || (input.Action == "role" && u.role != "admin") {
			return forbidden
		}
		var id, role string
		err := tx.QueryRowContext(ctx, `SELECT id,role FROM shop_accounts WHERE nickname_key=lower($1)
			FOR UPDATE`, nickname).Scan(&id, &role)
		if err != nil {
			return missing(err, notFound)
		}
		if id == u.id || role == "admin" || (u.role != "admin" && role != "member") {
			return forbidden
		}
		switch input.Action {
		case "ban":
			var until any
			if input.Hours > 0 {
				until = time.Now().Add(time.Duration(input.Hours) * time.Hour)
			}
			_, err = tx.ExecContext(ctx, `UPDATE shop_accounts SET status='banned',banned_until=$1 WHERE id=$2`, until, id)
		case "unban":
			_, err = tx.ExecContext(ctx, `UPDATE shop_accounts SET status='active',banned_until=NULL WHERE id=$1`, id)
		case "role":
			if input.Role != "member" && input.Role != "moderator" && input.Role != "admin" {
				return badRequest
			}
			_, err = tx.ExecContext(ctx, `UPDATE shop_accounts SET role=$1 WHERE id=$2`, input.Role, id)
		default:
			return badRequest
		}
		if err != nil {
			return err
		}
		for _, query := range []string{
			`DELETE FROM shop_sessions WHERE account_id=$1`,
			`DELETE FROM shop_challenges WHERE account_id=$1`,
			`DELETE FROM shop_recovery_tokens WHERE account_id=$1`,
		} {
			if _, err := tx.ExecContext(ctx, query, id); err != nil {
				return err
			}
		}
		return moderationAudit(ctx, tx, u.id, input.Action, id, reason)
	})
	return nil, err
}
