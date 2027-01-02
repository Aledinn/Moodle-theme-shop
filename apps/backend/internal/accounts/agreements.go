package accounts

import (
	"context"
	"database/sql"
	"net/http"
)

// Change this identifier whenever the required documents materially change.
const agreementVersion = "2027-01-01-draft3"

var agreementRequired = failure{400, "Read and accept the current Terms of Use and Content Rules before continuing."}

func recordAgreement(ctx context.Context, tx *sql.Tx, accountID string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO shop_agreements (account_id, version) VALUES ($1,$2) ON CONFLICT DO NOTHING`, accountID, agreementVersion)
	return err
}

func currentAgreement(ctx context.Context, tx *sql.Tx, accountID string) (bool, error) {
	var current bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM shop_agreements
		WHERE account_id=$1 AND version=$2)`, accountID, agreementVersion).Scan(&current)
	return current, err
}

func requireCurrentAgreement(ctx context.Context, tx *sql.Tx, accountID string) error {
	current, err := currentAgreement(ctx, tx, accountID)
	if err != nil {
		return err
	}
	if !current {
		return failure{403, "Accept the current shop agreements first."}
	}
	return nil
}

func (s *Service) acceptAgreement(_ http.ResponseWriter, r *http.Request) (any, error) {
	var input struct {
		Agreement string `json:"agreement"`
		Accepted  bool   `json:"accepted"`
	}
	if err := readJSON(r, &input); err != nil {
		return nil, err
	}
	if !input.Accepted || input.Agreement != agreementVersion {
		return nil, agreementRequired
	}
	_, err := s.mutate(r, false, func(ctx context.Context, tx *sql.Tx, u user, _ session) error {
		return recordAgreement(ctx, tx, u.id)
	})
	return nil, err
}
