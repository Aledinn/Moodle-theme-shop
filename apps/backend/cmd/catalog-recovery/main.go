package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/lib/pq"
)

const (
	release     = "v25.4.17"
	format      = "moodle-shop-catalog-v1"
	maxArtifact = 32 << 20
)

var clusterIDPattern = regexp.MustCompile("^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$")

type theme struct {
	ID          string          `json:"id"`
	Name        string          `json:"name"`
	Site        string          `json:"site"`
	Author      string          `json:"author"`
	Description string          `json:"description"`
	Version     string          `json:"version"`
	Rules       json.RawMessage `json:"rules"`
}

type catalog struct {
	Format    string    `json:"format"`
	Release   string    `json:"release"`
	ClusterID string    `json:"clusterId"`
	Timestamp time.Time `json:"timestamp"`
	Themes    []theme   `json:"themes"`
}

type artifact struct {
	SHA256  string          `json:"sha256"`
	Catalog json.RawMessage `json:"catalog"`
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: catalog-recovery backup|restore --file PATH [--source-cluster-id UUID] [--target-cluster-id UUID] [--timeout 2m]")
	}
	action := args[0]
	flags := flag.NewFlagSet(action, flag.ContinueOnError)
	path := flags.String("file", "", "operator-local backup artifact path")
	sourceID := flags.String("source-cluster-id", "", "expected CockroachDB cluster ID for backup")
	targetID := flags.String("target-cluster-id", "", "required CockroachDB cluster ID for restore")
	timeout := flags.Duration("timeout", 2*time.Minute, "SQL operation deadline (maximum 10 minutes)")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if *path == "" || flags.NArg() != 0 || *timeout <= 0 || *timeout > 10*time.Minute {
		return errors.New("specify --file and a timeout greater than zero and at most 10m")
	}
	started := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()

	var snapshot catalog
	switch action {
	case "backup":
		if *targetID != "" {
			return errors.New("--target-cluster-id applies only to restore")
		}
		if *sourceID != "" && !clusterIDPattern.MatchString(*sourceID) {
			return errors.New("--source-cluster-id must be a CockroachDB cluster UUID")
		}
		if _, err := os.Lstat(*path); !errors.Is(err, os.ErrNotExist) {
			return errors.New("backup destination already exists or could not be checked")
		}
		db, err := connect(ctx, "SHOP_BACKUP_SOURCE_DSN")
		if err != nil {
			return err
		}
		defer db.Close()
		snapshot, err = backup(ctx, db, *sourceID)
		if err != nil {
			return errors.Join(err, ctx.Err())
		}
		if err := publish(*path, snapshot); err != nil {
			return err
		}
	case "restore":
		if *sourceID != "" {
			return errors.New("--source-cluster-id applies only to backup")
		}
		if !clusterIDPattern.MatchString(*targetID) {
			return errors.New("restore requires an explicit --target-cluster-id UUID")
		}
		var err error
		snapshot, err = readArtifact(*path)
		if err != nil {
			return err
		}
		if snapshot.ClusterID == *targetID {
			return errors.New("restore target is the backup source cluster")
		}
		db, err := connect(ctx, "SHOP_BACKUP_TARGET_DSN")
		if err != nil {
			return err
		}
		defer db.Close()
		if err := restore(ctx, db, snapshot, *targetID); err != nil {
			return errors.Join(err, ctx.Err())
		}
	default:
		return errors.New("choose backup or restore")
	}
	fmt.Printf("%s complete: themes=%d snapshot=%s elapsed=%s\n",
		action, len(snapshot.Themes), snapshot.Timestamp.UTC().Format(time.RFC3339Nano), time.Since(started).Round(time.Millisecond))
	return nil
}

func connect(ctx context.Context, variable string) (*sql.DB, error) {
	dsn := os.Getenv(variable)
	if dsn == "" {
		return nil, fmt.Errorf("set %s to the explicit CockroachDB connection for mydb", variable)
	}
	connector, err := pq.NewConnector(dsn)
	if err != nil {
		return nil, fmt.Errorf("invalid %s connection settings", variable)
	}
	connector.Dialer(operationDialer{operation: ctx})
	return sql.OpenDB(connector), nil
}

type operationDialer struct {
	operation context.Context
}

func (d operationDialer) Dial(network, address string) (net.Conn, error) {
	return d.DialContext(d.operation, network, address)
}

func (d operationDialer) DialTimeout(network, address string, timeout time.Duration) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(d.operation, timeout)
	defer cancel()
	return d.DialContext(ctx, network, address)
}

func (d operationDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	deadline, _ := d.operation.Deadline()
	dialer := net.Dialer{Deadline: deadline}
	conn, err := dialer.DialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}
	// lib/pq uses a separate timeout for startup and a best-effort SQL cancel.
	// Closing the socket bounds both startup and query I/O by the operation deadline.
	context.AfterFunc(d.operation, func() { _ = conn.Close() })
	return conn, nil
}

// Limit failure output to the operation and SQLSTATE. Driver messages can contain
// connection details or values from the backup.
func sqlError(operation string, err error) error {
	var pqErr *pq.Error
	if errors.As(err, &pqErr) {
		return fmt.Errorf("%s failed (SQLSTATE %s)", operation, pqErr.Code)
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return fmt.Errorf("%s: %w", operation, err)
	}
	return fmt.Errorf("%s failed; check the SQL connection and database availability", operation)
}

func identity(ctx context.Context, tx *sql.Tx) (catalog, error) {
	var snapshot catalog
	var version, database string
	err := tx.QueryRowContext(ctx, "SELECT version(), current_database(), crdb_internal.cluster_id()::STRING, now()").
		Scan(&version, &database, &snapshot.ClusterID, &snapshot.Timestamp)
	if err != nil {
		return snapshot, sqlError("read database identity", err)
	}
	if database != "mydb" || !strings.HasPrefix(version, "CockroachDB CCL "+release+" ") {
		return snapshot, fmt.Errorf("expected CockroachDB %s and database mydb", release)
	}
	snapshot.Format = format
	snapshot.Release = release
	return snapshot, nil
}

func backup(ctx context.Context, db *sql.DB, expectedSource string) (catalog, error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable, ReadOnly: true})
	if err != nil {
		return catalog{}, sqlError("begin read-only backup", err)
	}
	defer tx.Rollback()
	snapshot, err := identity(ctx, tx)
	if err != nil {
		return snapshot, err
	}
	if expectedSource != "" && snapshot.ClusterID != expectedSource {
		return snapshot, errors.New("backup source does not match --source-cluster-id")
	}
	rows, err := tx.QueryContext(ctx, `SELECT id::STRING, name, site, author, description, version, rules
		FROM public.themes ORDER BY id`)
	if err != nil {
		return snapshot, sqlError("query catalog", err)
	}
	defer rows.Close()
	snapshot.Themes = []theme{}
	size := 0
	for rows.Next() {
		var row theme
		if err := rows.Scan(&row.ID, &row.Name, &row.Site, &row.Author, &row.Description, &row.Version, &row.Rules); err != nil {
			return snapshot, sqlError("read catalog row", err)
		}
		data, err := json.Marshal(row)
		if err != nil {
			return snapshot, errors.New("catalog contains a row that cannot be encoded")
		}
		size += len(data) + 1
		if size > maxArtifact {
			return snapshot, errors.New("catalog exceeds the 32 MiB backup limit")
		}
		snapshot.Themes = append(snapshot.Themes, row)
	}
	if err := rows.Err(); err != nil {
		return snapshot, sqlError("read catalog rows", err)
	}
	if err := tx.Commit(); err != nil {
		return snapshot, sqlError("finish backup snapshot", err)
	}
	return snapshot, nil
}

func publish(path string, snapshot catalog) error {
	payload, err := json.Marshal(snapshot)
	if err != nil {
		return err
	}
	digest := sha256.Sum256(payload)
	data, err := json.Marshal(artifact{SHA256: hex.EncodeToString(digest[:]), Catalog: payload})
	if err != nil {
		return err
	}
	if len(data) > maxArtifact {
		return errors.New("catalog exceeds the 32 MiB backup limit")
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".catalog-backup-*")
	if err != nil {
		return fmt.Errorf("create temporary backup in destination directory: %w", err)
	}
	defer os.Remove(file.Name())
	_, writeErr := file.Write(data)
	syncErr := file.Sync()
	if err := errors.Join(writeErr, syncErr, file.Close()); err != nil {
		return fmt.Errorf("write backup: %w", err)
	}
	// A hard link publishes the complete file without replacing an existing backup,
	// including when two operators race for the same name.
	if err := os.Link(file.Name(), path); err != nil {
		return fmt.Errorf("publish new backup: %w", err)
	}
	return nil
}

func readArtifact(path string) (catalog, error) {
	var snapshot catalog
	info, err := os.Stat(path)
	if err != nil {
		return snapshot, fmt.Errorf("open backup: %w", err)
	}
	if !info.Mode().IsRegular() || info.Size() > maxArtifact {
		return snapshot, errors.New("backup must be a regular file no larger than 32 MiB")
	}
	file, err := os.Open(path)
	if err != nil {
		return snapshot, fmt.Errorf("open backup: %w", err)
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxArtifact+1))
	if err != nil {
		return snapshot, fmt.Errorf("read backup: %w", err)
	}
	var saved artifact
	if len(data) > maxArtifact || json.Unmarshal(data, &saved) != nil {
		return snapshot, errors.New("corrupt backup: invalid artifact encoding or size")
	}
	digest := sha256.Sum256(saved.Catalog)
	if saved.SHA256 != hex.EncodeToString(digest[:]) {
		return snapshot, errors.New("corrupt backup: SHA-256 mismatch")
	}
	decoder := json.NewDecoder(bytes.NewReader(saved.Catalog))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&snapshot); err != nil {
		return snapshot, errors.New("corrupt backup: invalid catalog")
	}
	if snapshot.Format != format || snapshot.Release != release || snapshot.Timestamp.IsZero() ||
		!clusterIDPattern.MatchString(snapshot.ClusterID) || snapshot.Themes == nil {
		return snapshot, errors.New("backup is missing metadata or uses an unsupported format or release")
	}
	return snapshot, nil
}

func restore(ctx context.Context, db *sql.DB, snapshot catalog, targetID string) error {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return sqlError("begin restore", err)
	}
	defer tx.Rollback()
	target, err := identity(ctx, tx)
	if err != nil {
		return err
	}
	if target.ClusterID != targetID || target.ClusterID == snapshot.ClusterID {
		return errors.New("connected cluster does not match the confirmed disposable restore target")
	}
	var populated bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM public.themes)").Scan(&populated); err != nil {
		return sqlError("check target schema", err)
	}
	if populated {
		return errors.New("restore target already contains themes")
	}
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO public.themes (id, name, site, author, description, version, rules)
		VALUES ($1::INT8, $2, $3, $4, $5, $6, $7::JSONB)`)
	if err != nil {
		return sqlError("prepare restore", err)
	}
	defer stmt.Close()
	for _, row := range snapshot.Themes {
		if _, err := stmt.ExecContext(ctx, row.ID, row.Name, row.Site, row.Author, row.Description, row.Version, string(row.Rules)); err != nil {
			return sqlError("insert restored theme", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return sqlError("commit restore; inspect target before retrying", err)
	}
	return nil
}
