package accounts

import (
	"context"
	"database/sql"
	"net/http"
	"net/netip"
)

func (s *Service) restrictNetwork(_ http.ResponseWriter, r *http.Request) (any, error) {
	var input struct {
		Address string `json:"address"`
		Hours   int    `json:"hours"`
	}
	if err := readJSON(r, &input); err != nil {
		return nil, err
	}
	address, err := netip.ParseAddr(input.Address)
	if err != nil || address.Zone() != "" || address.IsUnspecified() || address.IsMulticast() ||
		input.Hours < 0 || input.Hours > 48 {
		return nil, badRequest
	}
	peer, err := s.abuse.clientAddress(r)
	if err != nil {
		return nil, abuseUnavailable
	}
	if input.Hours > 0 && address.Unmap() == peer {
		return nil, failure{409, "Use a separate network to restrict this address."}
	}
	_, err = s.mutate(r, true, func(ctx context.Context, tx *sql.Tx, u user, _ session) error {
		if !moderator(u) {
			return forbidden
		}
		subject := s.abuse.digest("restriction", address.Unmap().String())
		action := "remove-network-restriction"
		if input.Hours == 0 {
			_, err = tx.ExecContext(ctx, `DELETE FROM shop_ip_restrictions WHERE subject=$1`, subject)
		} else {
			action = "set-network-restriction"
			_, err = tx.ExecContext(ctx, `INSERT INTO shop_ip_restrictions (subject,expires_at)
				VALUES ($1,now()+$2*INTERVAL '1 hour') ON CONFLICT (subject)
				DO UPDATE SET expires_at=excluded.expires_at`, subject, input.Hours)
		}
		if err != nil {
			return err
		}
		// Avoid persisting the address or a stable pseudonym in the audit trail.
		return moderationAudit(ctx, tx, u.id, action, "network", "Temporary write restriction")
	})
	return nil, err
}
