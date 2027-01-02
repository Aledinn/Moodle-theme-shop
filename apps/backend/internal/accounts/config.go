package accounts

import (
	"context"
	"database/sql"
	"errors"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
)

const challengeLifetime = 3 * time.Minute
const sessionLifetime = 30 * 24 * time.Hour
const recentWindow = 5 * time.Minute

type Service struct {
	abuse               *abuseControls
	db                  *sql.DB
	mail                *recoveryMailer
	web                 *webauthn.WebAuthn
	origin              string
	secure              bool
	registration        bool
	publicCommunity     bool
	production          bool
	recoveryBehindProxy bool
}

// An empty origin disables account flows while allowing the catalog to run.
func New(db *sql.DB, origin string, production, localRegistration bool) (*Service, error) {
	s := &Service{db: db, origin: origin, production: production}
	if origin == "" && !localRegistration {
		return s, nil
	}
	u, err := url.Parse(origin)
	if err != nil || u.Hostname() == "" || u.User != nil ||
		origin != u.Scheme+"://"+u.Host || strings.ToLower(u.Host) != u.Host {
		return nil, errors.New("SHOP_PUBLIC_ORIGIN must be a canonical origin")
	}
	host := u.Hostname()
	s.secure = u.Scheme == "https"
	if !s.secure && (production || u.Scheme != "http" || host != "localhost") {
		return nil, errors.New("SHOP_PUBLIC_ORIGIN requires HTTPS outside local loopback development")
	}
	if production && (net.ParseIP(host) != nil || !strings.Contains(host, ".") || strings.HasSuffix(host, ".")) {
		return nil, errors.New("production SHOP_PUBLIC_ORIGIN requires a DNS hostname")
	}
	if port := u.Port(); port != "" {
		number, err := strconv.ParseUint(port, 10, 16)
		if err != nil || number == 0 || strconv.FormatUint(number, 10) != port {
			return nil, errors.New("SHOP_PUBLIC_ORIGIN requires a valid, canonical port")
		}
	} else if strings.HasSuffix(u.Host, ":") {
		return nil, errors.New("SHOP_PUBLIC_ORIGIN requires a port number after the colon")
	}
	if (s.secure && u.Port() == "443") || (!s.secure && u.Port() == "80") {
		return nil, errors.New("SHOP_PUBLIC_ORIGIN must omit the default port")
	}
	if localRegistration && (production || host != "localhost") {
		return nil, errors.New("SHOP_LOCAL_REGISTRATION is limited to localhost development until public abuse protections are implemented")
	}
	s.registration = localRegistration
	s.web, err = webauthn.New(&webauthn.Config{
		RPID:          host,
		RPDisplayName: "Moodle Theme Shop",
		RPOrigins:     []string{origin},
		AuthenticatorSelection: protocol.AuthenticatorSelection{
			ResidentKey:      protocol.ResidentKeyRequirementRequired,
			UserVerification: protocol.VerificationRequired,
		},
		Timeouts: webauthn.TimeoutsConfig{
			Registration: webauthn.TimeoutConfig{Enforce: true, Timeout: challengeLifetime},
			Login:        webauthn.TimeoutConfig{Enforce: true, Timeout: challengeLifetime},
		},
	})
	return s, err
}

// ConfigurePublicCommunity enables production writes only for an explicitly
// approved agreement revision and a configured, abuse-protected HTTPS origin.
func (s *Service) ConfigurePublicCommunity(approvedAgreement string) error {
	if approvedAgreement == "" {
		return nil
	}
	if !s.production || s.web == nil || s.abuse == nil || len(s.abuse.proxies) == 0 {
		return errors.New("public community requires production account and trusted proxy configuration")
	}
	if approvedAgreement != agreementVersion || strings.Contains(agreementVersion, "-draft") {
		return errors.New("public community requires approval of the current non-draft agreement")
	}
	s.publicCommunity = true
	s.registration = true
	return nil
}

func (s *Service) submissionsEnabled() bool {
	return s.web != nil && (!s.production || s.publicCommunity)
}

// UseRecoveryProxyMode tells the recovery limiter that the connection peer is
// the shared ingress. The backend still applies shared and nickname limits.
func (s *Service) UseRecoveryProxyMode(enabled bool) {
	s.recoveryBehindProxy = enabled
}

func (s *Service) CheckReady(ctx context.Context) error {
	if s.web == nil {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `SELECT a.id, a.nickname, a.role, a.status, a.banned_until, sub.candidate, report.reason, evidence.content, appeal.reason, likes.theme_id, saved.theme_id, comments.theme_id, comment_reports.comment_id, a.recovery_email, a.verified_recovery_email, rc.token_hash, rt.ceremony, rl.hits,
		p.credential, s.token_hash, s.expires_at, c.ceremony, c.agreement_version, g.version
		FROM shop_accounts a
		LEFT JOIN shop_passkeys p ON p.account_id=a.id
		LEFT JOIN shop_sessions s ON s.account_id=a.id
		LEFT JOIN shop_challenges c ON c.account_id=a.id
        LEFT JOIN shop_agreements g ON g.account_id=a.id
        LEFT JOIN shop_recovery_codes rc ON rc.account_id=a.id
        LEFT JOIN shop_recovery_tokens rt ON rt.account_id=a.id
        LEFT JOIN shop_recovery_limits rl ON false
        LEFT JOIN shop_theme_submissions sub ON false
        LEFT JOIN shop_theme_reports report ON false
        LEFT JOIN shop_theme_report_evidence evidence ON false
        LEFT JOIN shop_moderation_appeals appeal ON false
        LEFT JOIN shop_theme_likes likes ON false
        LEFT JOIN shop_saved_themes saved ON false
        LEFT JOIN shop_theme_comments comments ON false
        LEFT JOIN shop_comment_reports comment_reports ON false LIMIT 0`)
	if err != nil || s.abuse == nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `SELECT created_at FROM shop_accounts LIMIT 0`)
	if err == nil {
		_, err = s.db.ExecContext(ctx, `SELECT c.hits, r.expires_at FROM shop_abuse_counters c LEFT JOIN shop_ip_restrictions r ON false LIMIT 0`)
	}
	return err
}
