package accounts

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/mail"
	"regexp"
	"strings"
	"time"

	"github.com/go-webauthn/webauthn/webauthn"
)

var nicknameRule = regexp.MustCompile("^[A-Za-z0-9_]{3,24}$")

type user struct {
	id, nickname, role string
	email              string
	credentials        []webauthn.Credential
}

func (u user) WebAuthnID() []byte {
	id, _ := base64.RawURLEncoding.DecodeString(u.id)
	return id
}
func (u user) WebAuthnName() string                       { return u.nickname }
func (u user) WebAuthnDisplayName() string                { return u.nickname }
func (u user) WebAuthnCredentials() []webauthn.Credential { return u.credentials }

type session struct {
	id     string
	recent bool
}

type passkeyView struct {
	ID      string    `json:"id"`
	Created time.Time `json:"created"`
}

type sessionView struct {
	ID      string    `json:"id"`
	Created time.Time `json:"created"`
	Expires time.Time `json:"expires"`
	Current bool      `json:"current"`
}

type profile struct {
	AgreementCurrent bool          `json:"agreementCurrent"`
	Nickname         string        `json:"nickname"`
	Role             string        `json:"role"`
	Email            string        `json:"recoveryEmail"`
	Passkeys         []passkeyView `json:"passkeys"`
	Sessions         []sessionView `json:"sessions"`
}

func storedCredentials(ctx context.Context, tx *sql.Tx, owner string) ([]webauthn.Credential, error) {
	rows, err := tx.QueryContext(ctx, `SELECT credential FROM shop_passkeys WHERE account_id=$1`, owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var records []webauthn.Credential
	for rows.Next() {
		var data []byte
		var record webauthn.Credential
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(data, &record); err != nil {
			return nil, err
		}
		records = append(records, record)
	}
	return records, rows.Err()
}

// Every protected mutation locks the same account row, including mutations
// begun by an authenticated WebAuthn finish. Serializable conflicts roll back.
func (s *Service) authenticated(r *http.Request, tx *sql.Tx, lock bool) (user, session, error) {
	var u user
	var current session
	hash := s.cookieHash(r, "session")
	if hash == nil {
		return u, current, unauthorized
	}
	query := `SELECT a.id, a.nickname, a.role, coalesce(a.recovery_email,''), s.id,
		s.verified_at > now() - $2::INTERVAL
		FROM shop_accounts a JOIN shop_sessions s ON a.id=s.account_id
		WHERE s.token_hash=$1 AND s.expires_at > now() AND a.status='active'
		AND a.role IN ('member','moderator','admin')`
	if lock {
		query += " FOR UPDATE OF a"
	}
	err := tx.QueryRowContext(r.Context(), query, hash, recentWindow.String()).Scan(
		&u.id, &u.nickname, &u.role, &u.email, &current.id, &current.recent)
	return u, current, missing(err, unauthorized)
}

func (s *Service) state(_ http.ResponseWriter, r *http.Request) (any, error) {
	result := struct {
		Enabled      bool     `json:"enabled"`
		Registration bool     `json:"registration"`
		Profile      *profile `json:"profile"`
		Agreement    string   `json:"agreement"`
	}{Enabled: s.web != nil, Registration: s.registration, Agreement: agreementVersion}
	if !result.Enabled || s.cookieHash(r, "session") == nil {
		return result, nil
	}

	ctx := r.Context()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	u, current, err := s.authenticated(r, tx, false)
	if errors.Is(err, unauthorized) {
		return result, nil
	}
	if err != nil {
		return nil, err
	}
	p := profile{
		Nickname: u.nickname, Role: u.role, Email: u.email,
		Passkeys: []passkeyView{}, Sessions: []sessionView{},
	}
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM shop_agreements WHERE account_id=$1 AND version=$2)`, u.id, agreementVersion).Scan(&p.AgreementCurrent); err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT id, created_at FROM shop_passkeys WHERE account_id=$1 ORDER BY created_at,id`, u.id)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var key passkeyView
		if err := rows.Scan(&key.ID, &key.Created); err != nil {
			rows.Close()
			return nil, err
		}
		p.Passkeys = append(p.Passkeys, key)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows, err = tx.QueryContext(ctx, `SELECT id, created_at, expires_at FROM shop_sessions
		WHERE account_id=$1 AND expires_at > now() ORDER BY created_at DESC,id`, u.id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var item sessionView
		if err := rows.Scan(&item.ID, &item.Created, &item.Expires); err != nil {
			return nil, err
		}
		item.Current = item.ID == current.id
		p.Sessions = append(p.Sessions, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	result.Profile = &p
	return result, tx.Commit()
}

type mutation func(context.Context, *sql.Tx, user, session) error

func (s *Service) mutate(r *http.Request, recent bool, change mutation) (session, error) {
	ctx := r.Context()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return session{}, err
	}
	defer tx.Rollback()
	u, current, err := s.authenticated(r, tx, true)
	if err != nil {
		return current, err
	}
	if recent && !current.recent {
		return current, recentRequired
	}
	if err := change(ctx, tx, u, current); err != nil {
		return current, err
	}
	return current, tx.Commit()
}

type nicknameInput struct {
	Nickname string `json:"nickname"`
}

func (s *Service) changeNickname(_ http.ResponseWriter, r *http.Request) (any, error) {
	var input nicknameInput
	if err := readJSON(r, &input); err != nil {
		return nil, err
	}
	if !nicknameRule.MatchString(input.Nickname) {
		return nil, failure{400, "Use 3–24 ASCII letters, digits or underscores."}
	}
	_, err := s.mutate(r, false, func(ctx context.Context, tx *sql.Tx, u user, _ session) error {
		_, err := tx.ExecContext(ctx, `UPDATE shop_accounts SET nickname=$1 WHERE id=$2`, input.Nickname, u.id)
		return unique(err, "shop_accounts_nickname_key_key", nicknameTaken)
	})
	return nil, err
}

func (s *Service) changeEmail(_ http.ResponseWriter, r *http.Request) (any, error) {
	var input struct {
		Email *string `json:"email"`
	}
	if err := readJSON(r, &input); err != nil {
		return nil, err
	}
	if input.Email == nil {
		return nil, badRequest
	}
	email := strings.TrimSpace(*input.Email)
	if email != "" {
		address, err := mail.ParseAddress(email)
		if len(email) > 254 || err != nil || address.Address != email || !strings.Contains(email, "@") {
			return nil, failure{400, "Enter a valid email address."}
		}
	}
	_, err := s.mutate(r, true, func(ctx context.Context, tx *sql.Tx, u user, _ session) error {
		_, err := tx.ExecContext(ctx, `UPDATE shop_accounts SET recovery_email=nullif($1,'') WHERE id=$2`, email, u.id)
		return err
	})
	return nil, err
}

func (s *Service) removePasskey(_ http.ResponseWriter, r *http.Request) (any, error) {
	_, err := s.mutate(r, true, func(ctx context.Context, tx *sql.Tx, u user, _ session) error {
		var id string
		err := tx.QueryRowContext(ctx, `DELETE FROM shop_passkeys WHERE account_id=$1 AND id=$2 RETURNING id`,
			u.id, r.PathValue("id")).Scan(&id)
		if err != nil {
			return missing(err, notFound)
		}
		var remaining bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM shop_passkeys WHERE account_id=$1)`, u.id).Scan(&remaining)
		if err == nil && !remaining {
			return failure{409, "Keep at least one passkey on your account."}
		}
		return err
	})
	return nil, err
}

func (s *Service) revokeSession(w http.ResponseWriter, r *http.Request) (any, error) {
	id := r.PathValue("id")
	current, err := s.mutate(r, false, func(ctx context.Context, tx *sql.Tx, u user, _ session) error {
		var removed string
		err := tx.QueryRowContext(ctx, `DELETE FROM shop_sessions WHERE account_id=$1 AND id=$2 RETURNING id`, u.id, id).Scan(&removed)
		return missing(err, notFound)
	})
	if err == nil && current.id == id {
		s.setCookie(w, "session", "", 0)
	}
	return nil, err
}

func (s *Service) logout(w http.ResponseWriter, r *http.Request) (any, error) {
	if hash := s.cookieHash(r, "session"); hash != nil {
		// Sign-out works even after a ban or expiry.
		if _, err := s.db.ExecContext(r.Context(), `DELETE FROM shop_sessions WHERE token_hash=$1`, hash); err != nil {
			return nil, err
		}
	}
	s.setCookie(w, "session", "", 0)
	return nil, nil
}

func (s *Service) deleteAccount(w http.ResponseWriter, r *http.Request) (any, error) {
	_, err := s.mutate(r, true, func(ctx context.Context, tx *sql.Tx, u user, _ session) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM shop_challenges WHERE account_id=$1`, u.id); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM shop_accounts WHERE id=$1`, u.id)
		return err
	})
	if err == nil {
		s.setCookie(w, "session", "", 0)
	}
	return nil, err
}
