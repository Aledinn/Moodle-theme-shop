package accounts

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"time"

	"moodle-theme-shop-backend/internal/themecontract"

	"github.com/lib/pq"
)

const apiPrefix = "/api/account"

type failure struct {
	status  int
	message string
}

func (f failure) Error() string { return f.message }

var (
	badRequest     = failure{400, "Invalid request."}
	unauthorized   = failure{401, "Sign in with an active account to continue."}
	invalidPasskey = failure{401, "Passkey verification failed. Start again."}
	recentRequired = failure{403, "Confirm your identity with a passkey first."}
	notFound       = failure{404, "Item not found."}
	nicknameTaken  = failure{409, "That nickname is already in use."}
)

type action func(http.ResponseWriter, *http.Request) (any, error)

func (s *Service) Handler(catalog http.Handler) http.Handler {
	mux := http.NewServeMux()
	s.route(mux, "GET", "/state", s.state)
	for _, purpose := range []string{"register", "login", "add", "verify"} {
		s.route(mux, "POST", "/"+purpose+"/begin", s.begin(purpose))
		s.route(mux, "POST", "/"+purpose+"/finish", s.finish(purpose))
	}
	s.route(mux, "POST", "/agreements", s.acceptAgreement)
	s.route(mux, "POST", "/logout", s.logout)
	s.route(mux, "PATCH", "/nickname", s.changeNickname)
	s.route(mux, "PUT", "/recovery-email", s.changeEmail)
	s.route(mux, "POST", "/recovery-email/verify", s.verifyEmail)
	s.route(mux, "POST", "/recovery-codes", s.changeRecoveryCodes)
	s.route(mux, "DELETE", "/recovery-codes", s.changeRecoveryCodes)
	s.route(mux, "POST", "/recover/email", s.requestRecoveryEmail)
	s.route(mux, "POST", "/recover/begin", s.beginRecovery)
	s.route(mux, "POST", "/recover/finish", s.finishRecovery)
	s.route(mux, "DELETE", "/passkeys/{id}", s.removePasskey)
	s.route(mux, "DELETE", "/sessions/{id}", s.revokeSession)
	s.route(mux, "DELETE", "/settings", s.deleteAccount)
	if s.web != nil {
		s.engagementRoutes(mux)
	}
	if s.web != nil && !s.production {
		s.moderationRoutes(mux)
		if s.abuse != nil {
			s.commentRoutes(mux)
		}
	}
	if s.web != nil && s.abuse != nil {
		s.route(mux, "PUT", "/moderation/network-restrictions", s.restrictNetwork)
	}
	mux.Handle(apiPrefix+"/", http.NotFoundHandler())
	if s.production || s.web != nil {
		mux.HandleFunc("POST /themes", func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "Theme submissions are disabled.", http.StatusForbidden)
		})
	}
	mux.Handle("/", catalog)
	return mux
}

func (s *Service) route(mux *http.ServeMux, method, path string, run action) {
	mux.HandleFunc(method+" "+apiPrefix+path, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Type", "application/json")
		var result any
		var err error
		switch {
		case method != "GET" && s.web == nil:
			err = notFound
		case method != "GET" && !s.sameOrigin(r):
			err = failure{403, "Request must come from the shop."}
		default:
			limit := int64(64 << 10)
			if s.abuse != nil {
				limit = s.abuse.bodyBytes
			}
			if path == "/submissions" || path == "/submissions/{id}" {
				limit = themecontract.MaxBytes
				if s.abuse != nil {
					limit = s.abuse.uploadBytes
				}
			}
			if method != "GET" && r.ContentLength > limit {
				err = failure{413, "Request body exceeds the allowed size."}
				break
			}
			r.Body = http.MaxBytesReader(w, r.Body, limit)
			if method == "GET" {
				result, err = run(w, r)
			} else {
				result, err = s.protectWrite(w, r, path, run)
			}
		}
		if err != nil {
			var f failure
			if !errors.As(err, &f) {
				f = failure{500, "Account service is temporarily unavailable."}
				var dbErr *pq.Error
				if errors.As(err, &dbErr) && dbErr.Code == "40001" {
					f = failure{409, "Account changed during this request. Try again."}
				} else {
					// SQL and WebAuthn errors can contain private values.
					slog.Error("account operation failed", "operation", path)
				}
			}
			w.WriteHeader(f.status)
			result = map[string]string{"error": f.message}
		} else if result == nil {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		_ = json.NewEncoder(w).Encode(result)
	})
}

func (s *Service) sameOrigin(r *http.Request) bool {
	origins := r.Header.Values("Origin")
	return len(origins) == 1 && origins[0] == s.origin
}

func readJSON(r *http.Request, target any) error {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		return badRequest
	}
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if d.Decode(target) != nil || d.Decode(new(any)) != io.EOF {
		return badRequest
	}
	return nil
}

func randomID(size int) string {
	return base64.RawURLEncoding.EncodeToString(randomBytes(size))
}

func randomBytes(size int) []byte {
	value := make([]byte, size)
	rand.Read(value)
	return value
}

func tokenHash(token string) []byte {
	hash := sha256.Sum256([]byte(token))
	return hash[:]
}

func (s *Service) cookieName(name string) string {
	if s.secure {
		return "__Host-shop-" + name
	}
	return "shop-" + name
}

func (s *Service) setCookie(w http.ResponseWriter, name, value string, life time.Duration) {
	maxAge := int(life.Seconds())
	if life == 0 {
		maxAge = -1
	}
	if name == "session" && life > 0 && s.abuse != nil {
		value += "." + base64.RawURLEncoding.EncodeToString(s.abuse.digest("issued-session", value))
	}
	http.SetCookie(w, &http.Cookie{
		Name: s.cookieName(name), Value: value, Path: "/", MaxAge: maxAge,
		HttpOnly: true, Secure: s.secure, SameSite: http.SameSiteStrictMode,
	})
}

func (s *Service) cookieHash(r *http.Request, name string) []byte {
	cookie, err := r.Cookie(s.cookieName(name))
	if err != nil {
		return nil
	}
	value := cookie.Value
	if name == "session" && len(value) != 43 {
		issued := s.issuedSession(r)
		if issued == "" {
			return nil
		}
		value = issued
	}
	if len(value) != 43 {
		return nil
	}
	return tokenHash(value)
}

func missing(err error, replacement error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return replacement
	}
	return err
}

func unique(err error, constraint string, replacement error) error {
	var dbErr *pq.Error
	if errors.As(err, &dbErr) && dbErr.Code == "23505" && (constraint == "" || dbErr.Constraint == constraint) {
		return replacement
	}
	return err
}
