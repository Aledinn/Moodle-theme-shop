package accounts

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/lib/pq"
	"moodle-theme-shop-backend/internal/themecontract"
)

const abuseWindow = time.Minute

type abusePolicy struct {
	name                              string
	global, peer, account, newAccount int
}

type abuseControls struct {
	now                    func() time.Time
	logoutConcurrent       chan struct{}
	bodyBytes, uploadBytes int64
	key                    []byte
	proxies                []netip.Prefix
	concurrent             chan struct{}
	policies               map[string]abusePolicy
}

var abuseDenied = failure{429, "Too many requests. Try again later."}

type networkRestriction struct{ expires time.Time }

func (networkRestriction) Error() string { return "temporary network restriction" }

var abuseUnavailable = failure{503, "Request protection is temporarily unavailable."}

func (s *Service) ConfigureAbuse() error {
	rawKey := os.Getenv("SHOP_ABUSE_KEY")
	rawProxies := os.Getenv("SHOP_TRUSTED_PROXIES")
	if rawKey == "" && rawProxies == "" {
		if s.production && s.web != nil {
			return errors.New("SHOP_ABUSE_KEY is required for production account routes")
		}
		return nil
	}
	key, err := base64.StdEncoding.DecodeString(rawKey)
	if err != nil || len(key) != 32 {
		return errors.New("SHOP_ABUSE_KEY must be a base64-encoded 32-byte secret")
	}
	c := &abuseControls{key: key, now: time.Now, logoutConcurrent: make(chan struct{}, 4), policies: make(map[string]abusePolicy)}
	if rawProxies != "" {
		for _, value := range strings.Split(rawProxies, ",") {
			prefix, err := netip.ParsePrefix(strings.TrimSpace(value))
			if err != nil || prefix.Bits() == 0 || prefix.Addr().Is4In6() {
				return errors.New("SHOP_TRUSTED_PROXIES must contain explicit IPs in CIDR notation")
			}
			c.proxies = append(c.proxies, prefix.Masked())
		}
	}
	if s.production && s.web != nil && len(c.proxies) == 0 {
		return errors.New("SHOP_TRUSTED_PROXIES is required for production account routes")
	}
	concurrency, err := abuseLimit("SHOP_WRITE_CONCURRENCY", 16)
	if err != nil {
		return err
	}
	c.concurrent = make(chan struct{}, concurrency)
	c.bodyBytes, err = abuseBodyLimit("SHOP_ACCOUNT_BODY_BYTES", 64<<10)
	if err != nil {
		return err
	}
	c.uploadBytes, err = abuseBodyLimit("SHOP_UPLOAD_BODY_BYTES", themecontract.MaxBytes)
	if err != nil {
		return err
	}
	for _, defaults := range []abusePolicy{
		{"register", 180, 12, 0, 0},
		{"login", 600, 40, 20, 10},
		{"login_finish", 600, 40, 0, 0},
		{"auth", 600, 40, 20, 10},
		{"mail", 60, 6, 3, 2},
		{"proof", 300, 20, 10, 5},
		{"upload", 120, 12, 6, 2},
		{"community", 360, 24, 12, 3},
		{"write", 600, 40, 20, 6},
		{"logout", 600, 60, 10, 10},
	} {
		configured := defaults
		for _, bound := range []struct {
			suffix string
			value  *int
		}{
			{"GLOBAL", &configured.global}, {"IP", &configured.peer},
			{"ACCOUNT", &configured.account}, {"NEW_ACCOUNT", &configured.newAccount},
		} {
			if *bound.value == 0 {
				continue
			}
			env := "SHOP_LIMIT_" + strings.ToUpper(configured.name) + "_" + bound.suffix
			value, err := abuseLimit(env, *bound.value)
			if err != nil {
				return err
			}
			*bound.value = value
		}
		c.policies[configured.name] = configured
	}
	s.abuse = c
	return nil
}

func abuseLimit(name string, fallback int) (int, error) {
	value, exists := os.LookupEnv(name)
	if !exists {
		return fallback, nil
	}
	number, err := strconv.Atoi(value)
	if err != nil || number < 1 || number > 10_000 {
		return 0, fmt.Errorf("%s must be between 1 and 10000", name)
	}
	return number, nil
}

func abuseBodyLimit(name string, maximum int64) (int64, error) {
	raw, exists := os.LookupEnv(name)
	if !exists {
		return maximum, nil
	}
	limit, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || limit < 1024 || limit > maximum {
		return 0, fmt.Errorf("%s must be between 1024 and %d", name, maximum)
	}
	return limit, nil
}

func abuseClass(path string) string {
	switch path {
	case "/logout":
		return "logout"
	case "/register/begin", "/register/finish":
		return "register"
	case "/login/begin":
		return "login"
	case "/login/finish":
		return "login_finish"
	case "/verify/begin", "/verify/finish", "/add/begin", "/add/finish":
		return "auth"
	case "/recover/email", "/recovery-email":
		return "mail"
	case "/recover/begin", "/recover/finish", "/recovery-email/verify", "/recovery-codes":
		return "proof"
	case "/submissions", "/submissions/{id}":
		return "upload"
	case "/themes/{id}/like", "/themes/{id}/save", "/themes/{id}/report", "/submissions/{id}/appeal", "/themes/{id}/comments", "/comments/{id}", "/comments/{id}/report":
		return "community"
	default:
		return "write"
	}
}

func (c *abuseControls) clientAddress(r *http.Request) (netip.Addr, error) {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return netip.Addr{}, err
	}
	peer, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Addr{}, err
	}
	peer = peer.WithZone("").Unmap()
	for _, prefix := range c.proxies {
		if !prefix.Contains(peer) {
			continue
		}
		values := r.Header.Values("X-Shop-Client-IP")
		if len(values) != 1 {
			return netip.Addr{}, errors.New("expected exactly one trusted client address")
		}
		client, err := netip.ParseAddr(values[0])
		if err != nil || client.Zone() != "" {
			return netip.Addr{}, errors.New("invalid trusted client address")
		}
		return client.Unmap(), nil
	}
	return peer, nil
}

func (c *abuseControls) digest(kind, subject string) []byte {
	mac := hmac.New(sha256.New, c.key)
	mac.Write([]byte(kind))
	mac.Write([]byte{0})
	mac.Write([]byte(subject))
	return mac.Sum(nil)
}

func (s *Service) issuedSession(r *http.Request) string {
	if s.abuse == nil {
		return ""
	}
	cookie, err := r.Cookie(s.cookieName("session"))
	if err != nil {
		return ""
	}
	value, encoded, ok := strings.Cut(cookie.Value, ".")
	if !ok || len(value) != 43 || len(encoded) != 43 {
		return ""
	}
	tag, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil || !hmac.Equal(tag, s.abuse.digest("issued-session", value)) {
		return ""
	}
	return value
}

func (s *Service) protectWrite(w http.ResponseWriter, r *http.Request, path string, run action) (any, error) {
	c := s.abuse
	if c == nil {
		return run(w, r)
	}
	policy := c.policies[abuseClass(path)]
	concurrent := c.concurrent
	if policy.name == "logout" {
		if s.cookieHash(r, "session") == nil {
			return run(w, r)
		}
		concurrent = c.logoutConcurrent
	}
	select {
	case concurrent <- struct{}{}:
		defer func() { <-concurrent }()
	default:
		w.Header().Set("Retry-After", "1")
		return nil, abuseDenied
	}
	peer, err := c.clientAddress(r)
	if err != nil {
		return nil, abuseUnavailable
	}
	target, err := s.abuseTarget(r, path)
	if err != nil {
		return nil, err
	}
	now := c.now()
	bucket := now.Truncate(abuseWindow)
	for attempt := 0; attempt < 4; attempt++ {
		err = s.chargeAbuse(r, policy, peer, bucket, target)
		var dbErr *pq.Error
		if !errors.As(err, &dbErr) || dbErr.Code != "40001" || r.Context().Err() != nil {
			break
		}
	}
	if err != nil {
		var restriction networkRestriction
		if errors.As(err, &restriction) {
			retry := int(restriction.expires.Sub(now).Seconds()) + 1
			w.Header().Set("Retry-After", strconv.Itoa(max(1, retry)))
			return nil, failure{429, "Writes from this network are temporarily restricted."}
		}
		if errors.Is(err, abuseDenied) {
			retry := int(bucket.Add(abuseWindow).Sub(now).Seconds()) + 1
			w.Header().Set("Retry-After", strconv.Itoa(max(1, retry)))
			return nil, abuseDenied
		}
		return nil, abuseUnavailable
	}
	return run(w, r)
}

type abuseTarget struct {
	kind     string
	key      []byte
	nickname string
}

func (s *Service) abuseTarget(r *http.Request, path string) (abuseTarget, error) {
	switch path {
	case "/login/begin":
		data, err := io.ReadAll(r.Body)
		if err != nil {
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				return abuseTarget{}, failure{413, "Request body exceeds the allowed size."}
			}
			return abuseTarget{}, badRequest
		}
		r.Body = io.NopCloser(bytes.NewReader(data))
		var input nicknameInput
		if json.Unmarshal(data, &input) != nil || !nicknameRule.MatchString(input.Nickname) {
			return abuseTarget{}, nil
		}
		return abuseTarget{kind: "nickname", nickname: strings.ToLower(input.Nickname)}, nil
	case "/login/finish":
		// A finish consumes a browser-bound, single-use challenge. Charge
		// the peer/global budgets without allowing public traffic to use up
		// the target's passkey-verification or session-operation allowance.
		return abuseTarget{}, nil
	default:
		return abuseTarget{kind: "session", key: s.cookieHash(r, "session")}, nil
	}
}

func (t abuseTarget) identify(r *http.Request, tx *sql.Tx) (string, bool, error) {
	const fresh = `a.created_at>now()-INTERVAL '24 hours'`
	var row *sql.Row
	switch {

	case t.kind == "session" && t.key != nil:
		row = tx.QueryRowContext(r.Context(), `SELECT a.id,`+fresh+` FROM shop_sessions s
			JOIN shop_accounts a ON a.id=s.account_id
			WHERE s.token_hash=$1 AND s.expires_at>now()`, t.key)
	default:
		return "", false, nil
	}
	var id string
	var newAccount bool
	err := row.Scan(&id, &newAccount)
	if errors.Is(err, sql.ErrNoRows) {
		if t.kind == "nickname" {
			return "unknown:" + t.nickname, true, nil
		}
		return "", false, nil
	}
	return id, newAccount, err
}

func (s *Service) chargeAbuse(r *http.Request, policy abusePolicy, peer netip.Addr, bucket time.Time, target abuseTarget) error {
	ctx := r.Context()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	charge := func(scope string, subject []byte, limit int) error {
		var hits int
		err := tx.QueryRowContext(ctx, `INSERT INTO shop_abuse_counters (scope,subject,bucket,hits,expires_at)
			VALUES ($1,$2,$3,1,$4)
			ON CONFLICT (scope,subject,bucket) DO UPDATE SET hits=shop_abuse_counters.hits+1
			WHERE shop_abuse_counters.hits<$5 RETURNING hits`, policy.name+":"+scope, subject,
			bucket.Unix(), bucket.Add(abuseWindow), limit).Scan(&hits)
		return missing(err, abuseDenied)
	}
	if err := charge("global", []byte{0}, policy.global); err != nil {
		return err
	}
	// Include the bucket in address counter identifiers to prevent linkage
	// across time windows. Restrictions use a distinct, expiring identifier.
	ip := peer.String()
	if policy.name != "logout" {
		var expiry time.Time
		err := tx.QueryRowContext(ctx, `SELECT expires_at FROM shop_ip_restrictions
			WHERE subject=$1 AND expires_at>now()`, s.abuse.digest("restriction", ip)).Scan(&expiry)
		if err == nil {
			return networkRestriction{expires: expiry}
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	windowIP := s.abuse.digest("ip:"+strconv.FormatInt(bucket.Unix(), 10), ip)
	if err := charge("ip", windowIP, policy.peer); err != nil {
		return err
	}
	if target.kind == "nickname" {
		// Avoid a hard, globally exhaustible budget on a public nickname.
		// Accounts may still start login from an independent network.
		identity := s.abuse.digest("login-target:"+strconv.FormatInt(bucket.Unix(), 10)+":"+ip, target.nickname)
		if err := charge("target", identity, policy.newAccount); err != nil {
			return err
		}
	}
	if policy.account != 0 {
		accountID, newAccount, err := target.identify(r, tx)
		if err != nil {
			return err
		}
		if accountID != "" {
			limit := policy.account
			if newAccount {
				limit = min(limit, policy.newAccount)
			}
			if err := charge("account", s.abuse.digest("account:"+strconv.FormatInt(bucket.Unix(), 10), accountID), limit); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}
