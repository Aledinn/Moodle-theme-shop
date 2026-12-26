package accounts

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"

	"moodle-theme-shop-backend/internal/themecontract"
	"moodle-theme-shop-backend/internal/themes"
)

var forbidden = failure{403, "You do not have permission for this action."}
var reviewConflict = failure{409, "The submission changed. Reload before reviewing it."}

func (s *Service) moderationRoutes(mux *http.ServeMux) {
	s.route(mux, "GET", "/submissions", s.listSubmissions(false))
	s.route(mux, "GET", "/moderation/submissions", s.listSubmissions(true))
	s.route(mux, "GET", "/moderation/reports", s.listReports)
	s.route(mux, "GET", "/moderation/appeals", s.listAppeals)
	s.route(mux, "POST", "/submissions/{id}/appeal", s.appealSubmission)
	s.route(mux, "POST", "/moderation/appeals/{id}", s.resolveAppeal)
	s.route(mux, "POST", "/submissions", s.submitTheme(false))
	s.route(mux, "PUT", "/submissions/{id}", s.submitTheme(true))
	s.route(mux, "POST", "/moderation/submissions/{id}", s.reviewTheme)
	s.route(mux, "POST", "/themes/{id}/report", s.reportTheme)
	s.route(mux, "POST", "/moderation/reports/{id}", s.resolveReport)
	s.route(mux, "POST", "/moderation/accounts/{nickname}", s.restrictAccount)
}

func moderator(u user) bool { return u.role == "moderator" || u.role == "admin" }

func (s *Service) submitTheme(edit bool) action {
	return func(w http.ResponseWriter, r *http.Request) (any, error) {
		mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || mediaType != "application/json" {
			return nil, badRequest
		}
		data, err := io.ReadAll(r.Body)
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return nil, failure{413, "Theme exceeds 256 KiB."}
		}
		if err != nil {
			return nil, badRequest
		}
		if err := themecontract.ValidatePortable(data); err != nil {
			return nil, failure{400, "Invalid theme: " + err.Error()}
		}
		var theme themes.Theme
		if err := json.Unmarshal(data, &theme); err != nil {
			return nil, badRequest
		}
		data, err = themes.EncodePortable(theme)
		if err != nil {
			return nil, failure{400, "The canonical theme exceeds portable download limits."}
		}
		var id string
		_, err = s.mutate(r, false, func(ctx context.Context, tx *sql.Tx, u user, _ session) error {
			var agreed bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM shop_agreements
				WHERE account_id=$1 AND version=$2)`, u.id, agreementVersion).Scan(&agreed); err != nil {
				return err
			}
			if !agreed {
				return failure{403, "Accept the current shop agreements first."}
			}
			if edit {
				key, err := moderationID(r.PathValue("id"))
				if err != nil {
					return err
				}
				var openAppeal bool
				err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM shop_moderation_appeals
					WHERE submission_id=$1 AND resolution IS NULL)
					FROM shop_theme_submissions WHERE id=$1 AND owner_id=$2 FOR UPDATE`, key, u.id).
					Scan(&openAppeal)
				if err != nil {
					return missing(err, notFound)
				}
				if openAppeal {
					return failure{409, "Wait for the appeal decision before uploading a replacement."}
				}
				err = tx.QueryRowContext(ctx, `UPDATE shop_theme_submissions
					SET candidate=$1::JSONB, revision=revision+1, state='pending', reason='', updated_at=now()
					WHERE id=$2 AND owner_id=$3 RETURNING id::STRING`, string(data), key, u.id).Scan(&id)
				return missing(err, notFound)
			}
			return tx.QueryRowContext(ctx, `INSERT INTO shop_theme_submissions (owner_id,candidate)
				VALUES ($1,$2::JSONB) RETURNING id::STRING`, u.id, string(data)).Scan(&id)
		})
		return map[string]string{"id": id}, err
	}
}

type submissionView struct {
	ID               string          `json:"id"`
	Revision         string          `json:"revision"`
	State            string          `json:"state"`
	PublicID         string          `json:"publicId"`
	Reason           string          `json:"reason"`
	CanApprove       bool            `json:"canApprove"`
	CanAppeal        bool            `json:"canAppeal"`
	AppealStatus     string          `json:"appealStatus"`
	AppealResolution string          `json:"appealResolution"`
	Candidate        json.RawMessage `json:"candidate"`
}

func moderationID(value string) (int64, error) {
	id, err := strconv.ParseInt(value, 10, 64)
	if err != nil || id < 1 || strconv.FormatInt(id, 10) != value {
		return 0, badRequest
	}
	return id, nil
}

func moderationCursor(r *http.Request) (int64, error) {
	value := r.URL.Query().Get("after")
	if value == "" {
		return 0, nil
	}
	return moderationID(value)
}

func (s *Service) listSubmissions(staff bool) action {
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
		if staff && !moderator(u) {
			return nil, forbidden
		}
		// Return small pages because each validated portable document can be 256 KiB.
		rows, err := tx.QueryContext(ctx, `SELECT s.id::STRING,s.revision::STRING,s.state,
			coalesce(s.public_id::STRING,''),s.reason,s.candidate,
			CASE WHEN a.id IS NULL THEN '' WHEN a.resolution IS NULL THEN 'open' ELSE 'resolved' END,
			coalesce(a.resolution,''), s.state='pending' AND s.owner_id IS NOT NULL, s.state IN ('rejected','unpublished') AND
			(a.id IS NULL OR (a.resolution IS NOT NULL AND a.revision != s.revision)) FROM shop_theme_submissions s
			LEFT JOIN LATERAL (
				SELECT id,revision,resolution FROM shop_moderation_appeals WHERE submission_id=s.id
				ORDER BY (resolution IS NULL) DESC, revision DESC LIMIT 1
			) a ON true
			WHERE s.id>$1 AND ($2 OR s.owner_id=$3)
			AND (s.owner_id IS NOT NULL OR s.public_id IS NOT NULL OR s.state<>'pending')
			ORDER BY s.id LIMIT 10`, after, staff, u.id)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		items := []submissionView{}
		for rows.Next() {
			var item submissionView
			if err := rows.Scan(&item.ID, &item.Revision, &item.State, &item.PublicID, &item.Reason, &item.Candidate, &item.AppealStatus, &item.AppealResolution, &item.CanApprove, &item.CanAppeal); err != nil {
				return nil, err
			}
			items = append(items, item)
		}
		return items, rows.Err()
	}
}

type reviewInput struct {
	Action   string `json:"action"`
	Revision string `json:"revision"`
	Reason   string `json:"reason"`
}

func checkReason(value string) (string, error) {
	reason := strings.TrimSpace(value)
	if reason == "" || len(reason) > 1000 || strings.ContainsRune(reason, 0) {
		return "", failure{400, "Enter a reason of at most 1,000 bytes."}
	}
	return reason, nil
}

func moderationAudit(ctx context.Context, tx *sql.Tx, actor, action, target, reason string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO shop_moderation_audit (actor_id, action, target, reason)
		VALUES ($1,$2,$3,$4)`, actor, action, target, reason)
	return err
}

func (s *Service) reviewTheme(_ http.ResponseWriter, r *http.Request) (any, error) {
	var input reviewInput
	if err := readJSON(r, &input); err != nil {
		return nil, err
	}
	reason, err := checkReason(input.Reason)
	if err != nil {
		return nil, err
	}
	id, err := moderationID(r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	_, err = s.mutate(r, true, func(ctx context.Context, tx *sql.Tx, u user, _ session) error {
		if !moderator(u) {
			return forbidden
		}
		var revision, state string
		var candidate []byte
		var decisionContent any
		var publicID sql.NullInt64
		var owner sql.NullString
		err := tx.QueryRowContext(ctx, `SELECT revision::STRING,state,candidate,public_id,owner_id
			FROM shop_theme_submissions WHERE id=$1 FOR UPDATE`, id).
			Scan(&revision, &state, &candidate, &publicID, &owner)
		if err != nil {
			return missing(err, notFound)
		}
		if owner.Valid && owner.String == u.id {
			return forbidden
		}
		if revision != input.Revision {
			return reviewConflict
		}
		switch input.Action {
		case "approve":
			if state != "pending" || !owner.Valid {
				return reviewConflict
			}
			publicID, err = publishCandidate(ctx, tx, candidate, publicID)
			state = "approved"
		case "reject":
			if state != "pending" {
				return reviewConflict
			}
			state = "rejected"
			decisionContent = string(candidate)
		case "unpublish":
			if !publicID.Valid {
				return reviewConflict
			}
			if err := supersedeSubmissionAppeal(ctx, tx, id); err != nil {
				return err
			}
			var snapshot string
			if err := tx.QueryRowContext(ctx, `SELECT `+catalogEvidence+` FROM themes WHERE id=$1`, publicID.Int64).Scan(&snapshot); err != nil {
				return err
			}
			decisionContent = snapshot
			_, err = tx.ExecContext(ctx, `DELETE FROM themes WHERE id=$1`, publicID.Int64)
			publicID = sql.NullInt64{}
			state = "unpublished"
		default:
			return badRequest
		}
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE shop_theme_submissions SET state=$1,public_id=$2,
			reason=$3,decision_content=$4::JSONB,revision=revision+1,updated_at=now() WHERE id=$5`,
			state, publicID, reason, decisionContent, id); err != nil {
			return err
		}
		return moderationAudit(ctx, tx, u.id, input.Action, r.PathValue("id"), reason)
	})
	return nil, err
}

func publishCandidate(ctx context.Context, tx *sql.Tx, candidate []byte, publicID sql.NullInt64) (sql.NullInt64, error) {
	var theme themes.Theme
	if err := json.Unmarshal(candidate, &theme); err != nil {
		return publicID, err
	}
	if _, err := themes.EncodePortable(theme); err != nil {
		return publicID, failure{400, "The candidate cannot be downloaded as a portable theme."}
	}
	args := []any{theme.Name, theme.Site, theme.Author, theme.Description, theme.Version, theme.Rules}
	if publicID.Valid {
		_, err := tx.ExecContext(ctx, `UPDATE themes SET name=$1,site=$2,author=$3,description=$4,
			version=$5,rules=$6::JSONB,publication_revision=publication_revision+1 WHERE id=$7`, append(args, publicID.Int64)...)
		return publicID, err
	}
	err := tx.QueryRowContext(ctx, `INSERT INTO themes (name,site,author,description,version,rules)
		VALUES ($1,$2,$3,$4,$5,$6::JSONB) RETURNING id`, args...).Scan(&publicID)
	return publicID, err
}
