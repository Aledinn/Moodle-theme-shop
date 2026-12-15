package themes

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/cenkalti/backoff/v4"
	"github.com/lib/pq"
)

func RoachDb(ctx context.Context) (*sql.DB, error) {
	connector, err := databaseConnector()
	if err != nil {
		return nil, err
	}
	db := sql.OpenDB(connector)
	operation := func() error { return db.PingContext(ctx) }
	if err := backoff.Retry(operation, backoff.WithContext(backoff.NewExponentialBackOff(), ctx)); err != nil {
		db.Close()
		// Driver failures can contain server messages, connection details or values.
		return nil, errors.New("database connection failed; check connectivity and database credentials")
	}
	return db, nil
}

func databaseConnector() (*pq.Connector, error) {
	switch os.Getenv("SHOP_PROFILE") {
	case "", "local":
		// Keep the development profile's existing environment and driver defaults.
		connector, err := pq.NewConnector("sslmode=disable connect_timeout=5")
		if err != nil {
			return nil, errors.New("invalid local database configuration")
		}
		return connector, nil
	case "production":
		cfg, err := productionDatabaseConfig()
		if err != nil {
			return nil, err
		}
		return pq.NewConnectorConfig(cfg)
	default:
		return nil, errors.New("SHOP_PROFILE must be local or production")
	}
}

func productionDatabaseConfig() (pq.Config, error) {
	cfg := pq.Config{
		Host: os.Getenv("PGHOST"), Database: os.Getenv("PGDATABASE"), User: os.Getenv("PGUSER"),
		ConnectTimeout: 5 * time.Second, SSLMode: pq.SSLModeVerifyFull, SSLInline: true, SSLSNI: true,
	}
	if cfg.Host == "" || strings.ContainsAny(cfg.Host, "/@, \t\r\n") || cfg.Database == "" || cfg.User != "shop_app" {
		return pq.Config{}, errors.New("production requires a TCP PGHOST, PGDATABASE and PGUSER=shop_app")
	}
	port, err := strconv.ParseUint(os.Getenv("PGPORT"), 10, 16)
	if err != nil || port == 0 {
		return pq.Config{}, errors.New("production requires a valid TCP PGPORT")
	}
	cfg.Port = uint16(port)
	if os.Getenv("PGSSLMODE") != "verify-full" {
		return pq.Config{}, errors.New("production requires PGSSLMODE=verify-full")
	}
	materials := []struct {
		name string
		pem  *string
	}{
		{"PGSSLROOTCERT", &cfg.SSLRootCert}, {"PGSSLCERT", &cfg.SSLCert}, {"PGSSLKEY", &cfg.SSLKey},
	}
	for _, material := range materials {
		pem, err := os.ReadFile(os.Getenv(material.name))
		if err != nil || len(pem) == 0 {
			return pq.Config{}, fmt.Errorf("production requires a readable %s file", material.name)
		}
		*material.pem = string(pem)
	}
	if !x509.NewCertPool().AppendCertsFromPEM([]byte(cfg.SSLRootCert)) {
		return pq.Config{}, errors.New("production database CA has no valid certificates")
	}
	if _, err := tls.X509KeyPair([]byte(cfg.SSLCert), []byte(cfg.SSLKey)); err != nil {
		return pq.Config{}, errors.New("production database client certificate or key is invalid")
	}
	return cfg, nil
}
