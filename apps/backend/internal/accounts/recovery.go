package accounts

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/mail"
	"strings"
	"time"

	"github.com/go-webauthn/webauthn/webauthn"
)

const emailTokenLifetime = 20 * time.Minute
const codeCount = 10

var invalidRecovery = failure{401, "Recovery could not be verified. Check your nickname and code, or start again."}
var recoveryLimited = failure{429, "Too many recovery requests. Try again later."}

type recoveryInput struct {
	Nickname string `json:"nickname"`
	Proof    string `json:"proof"`
	Method   string `json:"method"`
}

type rateCounter interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

const recoveryRateWindow = 10 * time.Minute

func countRecovery(ctx context.Context, db rateCounter, scope, key string, cap int, now time.Time) error {
	bucket := now.Truncate(recoveryRateWindow)
	expiry := bucket.Add(recoveryRateWindow)
	var hits int
	err := db.QueryRowContext(ctx, `INSERT INTO shop_recovery_limits
		(scope, subject, bucket, hits, expires_at) VALUES ($1,$2,$3,1,$4)
		ON CONFLICT (scope, subject, bucket) DO UPDATE SET hits=shop_recovery_limits.hits+1
		WHERE shop_recovery_limits.hits < $5 RETURNING hits`,
		scope, tokenHash(key), bucket.Unix(), expiry, cap).Scan(&hits)
	return missing(err, recoveryLimited)
}

func (s *Service) limitRecovery(w http.ResponseWriter, r *http.Request, scope, nickname string) error {
	globalLimit, peerLimit, nicknameLimit := 600, 60, 10
	if scope == "mail" {
		globalLimit, peerLimit, nicknameLimit = 120, 20, 3
	}
	ctx := r.Context()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now()

	// Charge the global bucket first to bound scoped rows. Roll back earlier
	// charges if any scope rejects the request.
	err = countRecovery(ctx, tx, scope, "global", globalLimit, now)
	if err == nil && !s.recoveryBehindProxy {
		peer, _, _ := net.SplitHostPort(r.RemoteAddr)
		err = countRecovery(ctx, tx, scope, "peer:"+peer, peerLimit, now)
	}
	if err == nil && nickname != "" {
		err = countRecovery(ctx, tx, scope, "nickname:"+nickname, nicknameLimit, now)
	}
	if errors.Is(err, recoveryLimited) {
		w.Header().Set("Retry-After", "600")
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

func countRecoverySetting(ctx context.Context, w http.ResponseWriter, tx *sql.Tx, scope, subject string, limit int) error {
	err := countRecovery(ctx, tx, scope, subject, limit, time.Now())
	if errors.Is(err, recoveryLimited) {
		w.Header().Set("Retry-After", "600")
	}
	return err
}

func (s *Service) changeRecoveryCodes(w http.ResponseWriter, r *http.Request) (any, error) {
	var codes []string
	_, err := s.mutate(r, true, func(ctx context.Context, tx *sql.Tx, u user, _ session) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM shop_recovery_codes WHERE account_id=$1`, u.id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM shop_recovery_tokens WHERE account_id=$1 AND purpose='enroll'`, u.id); err != nil {
			return err
		}
		if r.Method == http.MethodDelete {
			return nil
		}
		if err := countRecoverySetting(ctx, w, tx, "code-generation", u.id, 10); err != nil {
			return err
		}
		for range codeCount {
			code := randomID(24)
			if _, err := tx.ExecContext(ctx, `INSERT INTO shop_recovery_codes (account_id,token_hash) VALUES ($1,$2)`, u.id, tokenHash(code)); err != nil {
				return err
			}
			codes = append(codes, code)
		}
		return nil
	})
	if err != nil || codes == nil {
		return nil, err
	}
	return map[string][]string{"codes": codes}, nil
}

func (s *Service) changeEmail(w http.ResponseWriter, r *http.Request) (any, error) {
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
		if len(email) > 254 || err != nil || address.Address != email || strings.ContainsAny(email, "\r\n") {
			return nil, failure{400, "Enter a valid email address."}
		}
		if s.mail == nil {
			return nil, failure{503, "Recovery email delivery is unavailable."}
		}
	}
	proof := randomID(32)
	_, err := s.mutate(r, true, func(ctx context.Context, tx *sql.Tx, u user, _ session) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM shop_recovery_tokens WHERE account_id=$1 AND ($2='' OR purpose='verify')`, u.id, email); err != nil {
			return err
		}
		if email == "" {
			_, err := tx.ExecContext(ctx, `UPDATE shop_accounts SET recovery_email=NULL, verified_recovery_email=NULL WHERE id=$1`, u.id)
			return err
		}
		for _, subject := range []string{"account:" + u.id, "address:" + strings.ToLower(email)} {
			if err := countRecoverySetting(ctx, w, tx, "verification-mail", subject, 3); err != nil {
				return err
			}
		}
		return insertRecoveryToken(ctx, tx, u.id, "verify", proof, email, nil, emailTokenLifetime)
	})
	if err == nil && email != "" && !s.mail.enqueue(mailJob{address: email, purpose: "verify", proof: proof}) {
		return nil, failure{503, "Recovery email delivery is busy. Try again later."}
	}
	return nil, err
}

func insertRecoveryToken(ctx context.Context, tx *sql.Tx, account, purpose, proof string, address any, ceremony []byte, lifetime time.Duration) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO shop_recovery_tokens (token_hash,account_id,purpose,address,ceremony,expires_at)
		VALUES ($1,$2,$3,$4,$5,now()+$6::INTERVAL)`, tokenHash(proof), account, purpose, address, ceremony, lifetime.String())
	return err
}

func (s *Service) verifyEmail(w http.ResponseWriter, r *http.Request) (any, error) {
	var input struct {
		Proof string `json:"proof"`
	}
	if err := readJSON(r, &input); err != nil {
		return nil, err
	}
	var rejected bool
	_, err := s.mutate(r, true, func(ctx context.Context, tx *sql.Tx, u user, _ session) error {
		if err := countRecoverySetting(ctx, w, tx, "verification-attempt", u.id, 10); err != nil {
			return err
		}
		var email string
		err := tx.QueryRowContext(ctx, `DELETE FROM shop_recovery_tokens
			WHERE account_id=$1 AND token_hash=$2 AND purpose='verify' AND expires_at>now() RETURNING address`,
			u.id, tokenHash(input.Proof)).Scan(&email)
		if errors.Is(err, sql.ErrNoRows) {
			rejected = true
			return nil
		}
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM shop_recovery_tokens WHERE account_id=$1`, u.id); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE shop_accounts SET recovery_email=NULL,verified_recovery_email=$1 WHERE id=$2`, email, u.id)
		return err
	})
	if err == nil && rejected {
		return nil, invalidRecovery
	}
	return nil, err
}

func (s *Service) requestRecoveryEmail(w http.ResponseWriter, r *http.Request) (any, error) {
	var input nicknameInput
	if err := readJSON(r, &input); err != nil {
		return nil, err
	}
	if !nicknameRule.MatchString(input.Nickname) {
		return nil, badRequest
	}
	key := strings.ToLower(input.Nickname)
	if err := s.limitRecovery(w, r, "mail", key); err != nil {
		return nil, err
	}
	if s.mail != nil {
		// All valid requests use the same path. Lookup and delivery happen
		// behind a bounded queue and cannot influence the public response.
		s.mail.enqueue(mailJob{nickname: key})
	}
	return nil, nil
}

func (s *Service) issueEmailRecovery(ctx context.Context, nickname string) (mailJob, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return mailJob{}, err
	}
	defer tx.Rollback()
	var id string
	job := mailJob{purpose: "email", proof: randomID(32)}
	err = tx.QueryRowContext(ctx, `SELECT id,verified_recovery_email FROM shop_accounts WHERE nickname_key=$1
		AND (status='active' OR banned_until <= now()) AND verified_recovery_email IS NOT NULL FOR UPDATE`, nickname).Scan(&id, &job.address)
	if err != nil {
		return mailJob{}, missing(err, nil)
	}
	if err := insertRecoveryToken(ctx, tx, id, job.purpose, job.proof, nil, nil, emailTokenLifetime); err != nil {
		return mailJob{}, err
	}
	return job, tx.Commit()
}

func (s *Service) beginRecovery(w http.ResponseWriter, r *http.Request) (any, error) {
	var input recoveryInput
	if err := readJSON(r, &input); err != nil {
		return nil, err
	}
	if !nicknameRule.MatchString(input.Nickname) || (input.Method != "code" && input.Method != "email") {
		return nil, invalidRecovery
	}
	key := strings.ToLower(input.Nickname)
	if err := s.limitRecovery(w, r, "attempt", key); err != nil {
		return nil, err
	}
	ctx := r.Context()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var u user
	match := `JOIN shop_recovery_codes t ON a.id=t.account_id`
	consume := `DELETE FROM shop_recovery_codes WHERE account_id=$1 AND token_hash=$2 RETURNING token_hash`
	if input.Method == "email" {
		match = `JOIN shop_recovery_tokens t ON a.id=t.account_id AND t.purpose='email' AND t.expires_at>now()`
		consume = `DELETE FROM shop_recovery_tokens WHERE account_id=$1 AND token_hash=$2
			AND purpose='email' AND expires_at>now() RETURNING token_hash`
	}
	hash := tokenHash(strings.TrimSpace(input.Proof))
	err = tx.QueryRowContext(ctx, `SELECT a.id,a.nickname FROM shop_accounts a `+match+
		` WHERE a.nickname_key=$1 AND t.token_hash=$2 AND (a.status='active' OR a.banned_until <= now()) FOR UPDATE OF a`,
		key, hash).Scan(&u.id, &u.nickname)
	if err != nil {
		return nil, missing(err, invalidRecovery)
	}
	var consumed []byte
	if err := tx.QueryRowContext(ctx, consume, u.id, hash).Scan(&consumed); err != nil {
		return nil, missing(err, invalidRecovery)
	}
	u.credentials, err = storedCredentials(ctx, tx, u.id)
	if err != nil {
		return nil, err
	}
	options, data, err := s.web.BeginRegistration(u,
		webauthn.WithExclusions(webauthn.Credentials(u.credentials).CredentialDescriptors()))
	if err != nil {
		return nil, err
	}
	saved, err := json.Marshal(data)
	if err != nil {
		return nil, err
	}
	browserToken := randomID(32)
	if err := insertRecoveryToken(ctx, tx, u.id, "enroll", browserToken, nil, saved, challengeLifetime); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	s.setCookie(w, "recover", browserToken, challengeLifetime)
	return options, nil
}

func (s *Service) finishRecovery(w http.ResponseWriter, r *http.Request) (any, error) {
	hash := s.cookieHash(r, "recover")
	if hash == nil {
		return nil, invalidRecovery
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
	var u user
	err = tx.QueryRowContext(ctx, `SELECT a.id,a.nickname FROM shop_accounts a JOIN shop_recovery_tokens t
		ON a.id=t.account_id WHERE t.token_hash=$1 AND t.purpose='enroll' AND t.expires_at>now()
		AND (a.status='active' OR a.banned_until <= now()) FOR UPDATE OF a`, hash).Scan(&u.id, &u.nickname)
	if err != nil {
		return nil, missing(err, invalidRecovery)
	}
	if err := countRecoverySetting(ctx, w, tx, "enrollment-finish", u.id, 10); err != nil {
		return nil, err
	}
	var saved []byte
	err = tx.QueryRowContext(ctx, `DELETE FROM shop_recovery_tokens WHERE token_hash=$1 AND account_id=$2
		AND purpose='enroll' AND expires_at>now() RETURNING ceremony`, hash, u.id).Scan(&saved)
	if err != nil {
		return nil, missing(err, invalidRecovery)
	}
	var data webauthn.SessionData
	if err := json.Unmarshal(saved, &data); err != nil {
		return nil, err
	}
	old, err := storedCredentials(ctx, tx, u.id)
	if err != nil {
		return nil, err
	}
	if err := s.saveRegistration(ctx, tx, u, data, raw, false); err != nil {
		if errors.Is(err, invalidPasskey) {
			// A rejected authenticator response spends the browser challenge,
			// as in the other WebAuthn ceremonies.
			if commitErr := tx.Commit(); commitErr != nil {
				return nil, commitErr
			}
			s.setCookie(w, "recover", "", 0)
		}
		return nil, err
	}
	for _, key := range old {
		if _, err := tx.ExecContext(ctx, `DELETE FROM shop_passkeys WHERE account_id=$1 AND id=$2`,
			u.id, base64.RawURLEncoding.EncodeToString(key.ID)); err != nil {
			return nil, err
		}
	}
	for _, query := range []string{
		`DELETE FROM shop_challenges WHERE account_id=$1`,
		`DELETE FROM shop_sessions WHERE account_id=$1`,
		`DELETE FROM shop_recovery_codes WHERE account_id=$1`,
		`DELETE FROM shop_recovery_tokens WHERE account_id=$1`,
	} {
		if _, err := tx.ExecContext(ctx, query, u.id); err != nil {
			return nil, err
		}
	}
	token := randomID(32)
	_, err = tx.ExecContext(ctx, `INSERT INTO shop_sessions (id,token_hash,account_id,expires_at)
		VALUES ($1,$2,$3,now()+$4::INTERVAL)`, randomID(16), tokenHash(token), u.id, sessionLifetime.String())
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	s.setCookie(w, "recover", "", 0)
	s.setCookie(w, "session", token, sessionLifetime)
	return nil, nil
}
