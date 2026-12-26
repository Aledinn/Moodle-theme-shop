package accounts

import (
	"context"
	"database/sql"
	"encoding/json"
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

const catalogEvidence = `jsonb_build_object('name',name,'site',site,'author',author,
	'description',description,'version',version,'rules',rules)`

func (s *Service) reportTheme(_ http.ResponseWriter, r *http.Request) (any, error) {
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
	expected, err := moderationID(input.Revision)
	if err != nil {
		return nil, err
	}
	_, err = s.mutate(r, false, func(ctx context.Context, tx *sql.Tx, u user, _ session) error {
		var revision int64
		var owner sql.NullString
		if err := tx.QueryRowContext(ctx, `SELECT t.publication_revision,s.owner_id FROM themes t
			LEFT JOIN shop_theme_submissions s ON s.public_id=t.id WHERE t.id=$1`, id).Scan(&revision, &owner); err != nil {
			return missing(err, notFound)
		}
		if revision != expected {
			return failure{409, "This theme changed. Reload the details before reporting it."}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO shop_theme_report_evidence (theme_key,publication_revision,content)
			SELECT id,publication_revision,`+catalogEvidence+`
			FROM themes WHERE id=$1 AND publication_revision=$2 ON CONFLICT DO NOTHING`, id, revision); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO shop_theme_reports
			(theme_id,reporter_id,reason,publication_revision,owner_id,evidence_theme_key)
			VALUES ($1,$2,$3,$4,$5,$1) ON CONFLICT (theme_id,publication_revision,reporter_id) WHERE resolution IS NULL DO NOTHING`,
			id, u.id, reason, revision, owner)
		return err
	})
	return nil, err
}

type reportView struct {
	ID       string          `json:"id"`
	ThemeID  string          `json:"themeId"`
	Reason   string          `json:"reason"`
	Current  bool            `json:"current"`
	Evidence json.RawMessage `json:"evidence"`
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
	rows, err := tx.QueryContext(ctx, `SELECT r.id::STRING,coalesce(r.theme_id::STRING,''),r.reason,
		coalesce(t.publication_revision=r.publication_revision,false), e.content
		FROM shop_theme_reports r LEFT JOIN themes t ON t.id=r.theme_id
		JOIN shop_theme_report_evidence e ON e.theme_key=r.evidence_theme_key AND e.publication_revision=r.publication_revision
		WHERE r.resolution IS NULL AND r.id>$1 ORDER BY r.id LIMIT 10`, after)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []reportView{}
	for rows.Next() {
		var item reportView
		if err := rows.Scan(&item.ID, &item.ThemeID, &item.Reason, &item.Current, &item.Evidence); err != nil {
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
		var revision int64
		var owner sql.NullString
		err := tx.QueryRowContext(ctx, `SELECT theme_id,publication_revision,owner_id FROM shop_theme_reports
			WHERE id=$1 AND resolution IS NULL FOR UPDATE`, id).Scan(&themeID, &revision, &owner)
		if err != nil {
			return missing(err, notFound)
		}
		if owner.Valid && owner.String == u.id {
			return forbidden
		}
		if _, err := tx.ExecContext(ctx, `UPDATE shop_theme_reports SET resolution=$1 WHERE id=$2`, reason, id); err != nil {
			return err
		}
		if input.Action == "unpublish" {
			if !themeID.Valid {
				return reviewConflict
			}
			if err := supersedePublishedAppeal(ctx, tx, themeID.Int64); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE shop_theme_submissions
				SET state='unpublished',public_id=NULL,reason=$2,revision=revision+1,updated_at=now(),
					decision_content=(SELECT content FROM shop_theme_report_evidence WHERE theme_key=$1 AND publication_revision=$3)
				WHERE public_id=$1`, themeID.Int64, reason, revision); err != nil {
				return err
			}
			var deleted int64
			if err := tx.QueryRowContext(ctx, `DELETE FROM themes WHERE id=$1 AND publication_revision=$2 RETURNING id`,
				themeID.Int64, revision).Scan(&deleted); err != nil {
				return missing(err, reviewConflict)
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
		_, err = tx.ExecContext(ctx, `INSERT INTO shop_moderation_audit
			(actor_id,action,target,target_account_id,reason) VALUES ($1,$2,'account',$3,$4)`, u.id, input.Action, id, reason)
		return err
	})
	return nil, err
}
