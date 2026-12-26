package accounts

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
)

type ceremony struct {
	user      user
	session   session
	data      webauthn.SessionData
	agreement string
}

func (s *Service) begin(purpose string) action {
	return func(w http.ResponseWriter, r *http.Request) (any, error) {
		if purpose == "register" && !s.registration {
			return nil, notFound
		}
		ctx := r.Context()
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return nil, err
		}
		defer tx.Rollback()

		var pending ceremony
		if purpose == "register" || purpose == "login" {
			var input struct {
				Nickname  string `json:"nickname"`
				Agreement string `json:"agreement"`
				Accepted  bool   `json:"accepted"`
			}
			if err := readJSON(r, &input); err != nil {
				return nil, err
			}
			if !nicknameRule.MatchString(input.Nickname) {
				return nil, failure{400, "Use 3–24 ASCII letters, digits or underscores."}
			}
			if purpose == "register" {
				if !input.Accepted || input.Agreement != agreementVersion {
					return nil, agreementRequired
				}
				pending.agreement = input.Agreement
				var taken bool
				err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM shop_accounts WHERE nickname_key=$1)`,
					strings.ToLower(input.Nickname)).Scan(&taken)
				if err != nil {
					return nil, err
				}
				if taken {
					return nil, nicknameTaken
				}
				pending.user = user{id: randomID(64), nickname: input.Nickname}
			} else {
				err = tx.QueryRowContext(ctx, `SELECT id, nickname FROM shop_accounts
					WHERE nickname_key=$1 AND (status='active' OR banned_until <= now()) FOR UPDATE`, strings.ToLower(input.Nickname)).
					Scan(&pending.user.id, &pending.user.nickname)
				if err != nil {
					return nil, missing(err, invalidPasskey)
				}
			}
		} else {
			pending.user, pending.session, err = s.authenticated(r, tx, true)
			if err != nil {
				return nil, err
			}
			if purpose == "add" && !pending.session.recent {
				return nil, recentRequired
			}
		}
		if purpose != "register" {
			pending.user.credentials, err = storedCredentials(ctx, tx, pending.user.id)
			if err != nil {
				return nil, err
			}
		}
		var options any
		var data *webauthn.SessionData
		if purpose == "register" || purpose == "add" {
			options, data, err = s.web.BeginRegistration(pending.user,
				webauthn.WithExclusions(webauthn.Credentials(pending.user.credentials).CredentialDescriptors()))
		} else {
			options, data, err = s.web.BeginLogin(pending.user)
		}
		if err != nil {
			return nil, err
		}
		saved, err := json.Marshal(data)
		if err != nil {
			return nil, err
		}
		token := randomID(32)
		var sessionID *string
		if pending.session.id != "" {
			sessionID = &pending.session.id
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO shop_challenges
			(token_hash, purpose, account_id, nickname, session_id, ceremony, expires_at, agreement_version)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`, tokenHash(token), purpose, pending.user.id,
			pending.user.nickname, sessionID, saved, data.Expires, pending.agreement); err != nil {
			return nil, err
		}
		if err := tx.Commit(); err != nil {
			return nil, err
		}
		s.setCookie(w, purpose, token, challengeLifetime)
		return options, nil
	}
}

// Consume outside the business transaction so that a failed verification or
// conflicting update cannot resurrect a challenge. The token is browser-bound
// by an HttpOnly cookie and protected ceremonies also require the same session.
func (s *Service) consume(r *http.Request, purpose string) (ceremony, error) {
	var pending ceremony
	hash := s.cookieHash(r, purpose)
	if hash == nil {
		return pending, invalidPasskey
	}
	var saved []byte
	err := s.db.QueryRowContext(r.Context(), `DELETE FROM shop_challenges
		WHERE token_hash=$1 AND purpose=$2 AND expires_at > now()
		RETURNING account_id, nickname, coalesce(session_id,''), ceremony, agreement_version`, hash, purpose).
		Scan(&pending.user.id, &pending.user.nickname, &pending.session.id, &saved, &pending.agreement)
	if err != nil {
		return pending, missing(err, invalidPasskey)
	}
	return pending, json.Unmarshal(saved, &pending.data)
}

func (s *Service) finish(purpose string) action {
	return func(w http.ResponseWriter, r *http.Request) (any, error) {
		if purpose == "register" && !s.registration {
			return nil, notFound
		}
		pending, err := s.consume(r, purpose)
		if err != nil {
			return nil, err
		}
		if purpose == "register" && pending.agreement != agreementVersion {
			return nil, agreementRequired
		}
		var raw json.RawMessage
		if err := readJSON(r, &raw); err != nil {
			return nil, err
		}

		ctx := r.Context()
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return nil, err
		}
		defer tx.Rollback()
		u := pending.user
		switch purpose {
		case "add", "verify":
			var current session
			u, current, err = s.authenticated(r, tx, true)
			if err != nil {
				return nil, err
			}
			if u.id != pending.user.id || current.id != pending.session.id {
				return nil, invalidPasskey
			}
			if purpose == "add" && !current.recent {
				return nil, recentRequired
			}
		case "login":
			err = tx.QueryRowContext(ctx, `SELECT nickname FROM shop_accounts
				WHERE id=$1 AND (status='active' OR banned_until <= now()) AND role IN ('member','moderator','admin') FOR UPDATE`, u.id).Scan(&u.nickname)
			if err != nil {
				return nil, missing(err, invalidPasskey)
			}
		}
		if purpose != "register" {
			u.credentials, err = storedCredentials(ctx, tx, u.id)
			if err != nil {
				return nil, err
			}
		}

		if purpose == "register" || purpose == "add" {
			err = s.saveRegistration(ctx, tx, u, pending.data, raw, purpose == "register")
		} else {
			err = s.saveAssertion(ctx, tx, u, pending.data, raw)
		}
		if err != nil {
			return nil, err
		}

		if purpose == "register" {
			if err := recordAgreement(ctx, tx, u.id); err != nil {
				return nil, err
			}
		}
		var token string
		switch purpose {
		case "login", "register":
			token = randomID(32)
			_, err = tx.ExecContext(ctx, `INSERT INTO shop_sessions (id, token_hash, account_id, expires_at)
				VALUES ($1,$2,$3,now()+$4::INTERVAL)`, randomID(16), tokenHash(token), u.id, sessionLifetime.String())
		case "verify":
			// Refreshing privileges also rotates the browser credential.
			token = randomID(32)
			_, err = tx.ExecContext(ctx, `UPDATE shop_sessions SET token_hash=$1, verified_at=now(),
				expires_at=now()+$2::INTERVAL WHERE id=$3`, tokenHash(token), sessionLifetime.String(), pending.session.id)
		}
		if err != nil {
			return nil, err
		}
		if err := tx.Commit(); err != nil {
			return nil, err
		}
		if token != "" {
			s.setCookie(w, "session", token, sessionLifetime)
		}
		return nil, nil
	}
}

func (s *Service) saveRegistration(ctx context.Context, tx *sql.Tx, u user, data webauthn.SessionData, raw []byte, newAccount bool) error {
	parsed, err := protocol.ParseCredentialCreationResponseBytes(raw)
	if err != nil {
		return invalidPasskey
	}
	if parsed.Response.CollectedClientData.Origin != s.origin {
		return invalidPasskey
	}
	key, err := s.web.CreateCredential(u, data, parsed)
	if err != nil {
		return invalidPasskey
	}
	if newAccount {
		_, err := tx.ExecContext(ctx, `INSERT INTO shop_accounts (id,nickname) VALUES ($1,$2)`, u.id, u.nickname)
		if err != nil {
			return unique(err, "shop_accounts_nickname_key_key", nicknameTaken)
		}
	}
	saved, err := json.Marshal(key)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO shop_passkeys (id,account_id,credential) VALUES ($1,$2,$3)`,
		base64.RawURLEncoding.EncodeToString(key.ID), u.id, saved)
	return unique(err, "shop_passkeys_pkey", failure{409, "That passkey is already registered."})
}

func (s *Service) saveAssertion(ctx context.Context, tx *sql.Tx, u user, data webauthn.SessionData, raw []byte) error {
	parsed, err := protocol.ParseCredentialRequestResponseBytes(raw)
	if err != nil {
		return invalidPasskey
	}
	if parsed.Response.CollectedClientData.Origin != s.origin {
		return invalidPasskey
	}
	key, err := s.web.ValidateLogin(u, data, parsed)
	if err != nil || key.Authenticator.CloneWarning {
		return invalidPasskey
	}
	saved, err := json.Marshal(key)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE shop_passkeys SET credential=$1 WHERE id=$2 AND account_id=$3`,
		saved, base64.RawURLEncoding.EncodeToString(key.ID), u.id)
	return err
}
