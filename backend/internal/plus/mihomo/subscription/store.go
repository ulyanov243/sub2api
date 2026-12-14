package subscription

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Source is a stored provider subscription archive. The encrypted URL stays
// inside the plus service and is never part of an HTTP response model.
type Source struct {
	ID                        int64
	Name                      string
	SubscriptionURLCiphertext string
	IsEnabled                 bool
	IsActive                  bool
	LastFetchedAt             *time.Time
	LastStatus                string
	LastError                 string
	CreatedAt                 time.Time
	UpdatedAt                 time.Time
}

type Snapshot struct {
	ID            int64
	SourceID      int64
	FetchedAt     time.Time
	Format        string
	ContentType   string
	PayloadSHA256 string
	NodeCount     int
	RuleCount     int
	Status        string
	ErrorMessage  string
}

type StoredNode struct {
	ID         int64
	SnapshotID int64
	Ordinal    int
	Name       string
	Type       string
	RawConfig  json.RawMessage
	RawURI     string
}

type StoredRule struct {
	ID         int64
	SnapshotID int64
	Ordinal    int
	RuleText   string
}

// SnapshotInput is the normalized result of one successful subscription fetch.
type SnapshotInput struct {
	SourceID      int64
	ContentType   string
	Document      Document
	PayloadSHA256 string
	FetchedAt     time.Time
}

// Store persists plus subscription archives without depending on the upstream
// Ent schema. This keeps plus tables and lifecycle rules isolated from the
// distribution site's existing entities.
type Store struct {
	db *sql.DB
}

func (s *Store) DB() *sql.DB {
	if s == nil {
		return nil
	}
	return s.db
}

func NewStore(db *sql.DB) (*Store, error) {
	if db == nil {
		return nil, errors.New("nil database")
	}
	return &Store{db: db}, nil
}

func (s *Store) CreateSource(ctx context.Context, name, subscriptionURLCiphertext string) (int64, error) {
	if s == nil || s.db == nil {
		return 0, errors.New("nil database")
	}
	if name == "" {
		return 0, errors.New("subscription source name is required")
	}
	if subscriptionURLCiphertext == "" {
		return 0, errors.New("subscription URL ciphertext is required")
	}

	var id int64
	err := s.db.QueryRowContext(ctx, `
		INSERT INTO plus_mihomo_subscription_sources
			(name, subscription_url_ciphertext)
		VALUES ($1, $2)
		RETURNING id
	`, name, subscriptionURLCiphertext).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("create subscription source: %w", err)
	}
	return id, nil
}

func (s *Store) GetSource(ctx context.Context, id int64) (Source, error) {
	if s == nil || s.db == nil {
		return Source{}, errors.New("nil database")
	}
	if id <= 0 {
		return Source{}, errors.New("subscription source ID is required")
	}

	var source Source
	err := s.db.QueryRowContext(ctx, `
		SELECT id, name, subscription_url_ciphertext, is_enabled, is_active,
			last_fetched_at, last_status, COALESCE(last_error, ''), created_at, updated_at
		FROM plus_mihomo_subscription_sources
		WHERE id = $1
	`, id).Scan(
		&source.ID,
		&source.Name,
		&source.SubscriptionURLCiphertext,
		&source.IsEnabled,
		&source.IsActive,
		&source.LastFetchedAt,
		&source.LastStatus,
		&source.LastError,
		&source.CreatedAt,
		&source.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Source{}, fmt.Errorf("subscription source %d not found", id)
		}
		return Source{}, fmt.Errorf("get subscription source: %w", err)
	}
	return source, nil
}

func (s *Store) ListSources(ctx context.Context) ([]Source, error) {
	if s == nil || s.db == nil {
		return nil, errors.New("nil database")
	}

	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, subscription_url_ciphertext, is_enabled, is_active,
			last_fetched_at, last_status, COALESCE(last_error, ''), created_at, updated_at
		FROM plus_mihomo_subscription_sources
		ORDER BY id ASC
	`)
	if err != nil {
		return nil, fmt.Errorf("list subscription sources: %w", err)
	}
	defer rows.Close()

	var sources []Source
	for rows.Next() {
		var source Source
		if err := rows.Scan(
			&source.ID,
			&source.Name,
			&source.SubscriptionURLCiphertext,
			&source.IsEnabled,
			&source.IsActive,
			&source.LastFetchedAt,
			&source.LastStatus,
			&source.LastError,
			&source.CreatedAt,
			&source.UpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan subscription source: %w", err)
		}
		sources = append(sources, source)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate subscription sources: %w", err)
	}
	return sources, nil
}

func (s *Store) SetActiveSource(ctx context.Context, sourceID int64) error {
	if s == nil || s.db == nil {
		return errors.New("nil database")
	}
	if sourceID <= 0 {
		return errors.New("subscription source ID is required")
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin activate subscription source: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var enabled bool
	if err := tx.QueryRowContext(ctx, `
		SELECT is_enabled FROM plus_mihomo_subscription_sources WHERE id = $1 FOR UPDATE
	`, sourceID).Scan(&enabled); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("subscription source %d not found", sourceID)
		}
		return fmt.Errorf("check subscription source: %w", err)
	}
	if !enabled {
		return fmt.Errorf("subscription source %d is disabled", sourceID)
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE plus_mihomo_subscription_sources
		SET is_active = FALSE, updated_at = NOW()
		WHERE is_active = TRUE
	`); err != nil {
		return fmt.Errorf("deactivate current subscription source: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE plus_mihomo_subscription_sources
		SET is_active = TRUE, updated_at = NOW()
		WHERE id = $1
	`, sourceID); err != nil {
		return fmt.Errorf("activate subscription source: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit active subscription source: %w", err)
	}
	return nil
}

func (s *Store) UpdateFetchFailure(ctx context.Context, sourceID int64, status string, fetchErr error) error {
	if s == nil || s.db == nil {
		return errors.New("nil database")
	}
	message := "subscription refresh failed"
	if fetchErr != nil && fetchErr.Error() != "" {
		message = fetchErr.Error()
	}
	if len(message) > 1000 {
		message = message[:1000]
	}
	if status == "" {
		status = "failed"
	}
	_, err := s.db.ExecContext(ctx, `
		UPDATE plus_mihomo_subscription_sources
		SET last_status = $2, last_error = $3, updated_at = NOW()
		WHERE id = $1
	`, sourceID, status, message)
	if err != nil {
		return fmt.Errorf("update subscription failure: %w", err)
	}
	return nil
}

// SaveSnapshot atomically writes one parsed snapshot, its nodes, its rules and
// the source's latest fetch status.
func (s *Store) SaveSnapshot(ctx context.Context, input SnapshotInput) (int64, error) {
	if s == nil || s.db == nil {
		return 0, errors.New("nil database")
	}
	if input.SourceID <= 0 {
		return 0, errors.New("subscription source ID is required")
	}
	if input.FetchedAt.IsZero() {
		input.FetchedAt = time.Now().UTC()
	}
	if input.PayloadSHA256 == "" {
		return 0, errors.New("subscription payload digest is required")
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin subscription snapshot transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var snapshotID int64
	if err := tx.QueryRowContext(ctx, `
		INSERT INTO plus_mihomo_subscription_snapshots
			(source_id, fetched_at, format, content_type, payload_sha256, node_count, rule_count, status)
		VALUES ($1, $2, $3, $4, $5, $6, $7, 'succeeded')
		RETURNING id
	`, input.SourceID, input.FetchedAt, input.Document.Format, input.ContentType,
		input.PayloadSHA256, len(input.Document.Nodes), len(input.Document.Rules)).Scan(&snapshotID); err != nil {
		return 0, fmt.Errorf("create subscription snapshot: %w", err)
	}

	for _, node := range input.Document.Nodes {
		rawConfig, err := MarshalRawConfig(node)
		if err != nil {
			return 0, fmt.Errorf("marshal subscription node %d: %w", node.Ordinal, err)
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO plus_mihomo_subscription_nodes
				(snapshot_id, ordinal, name, node_type, raw_config, raw_uri)
			VALUES ($1, $2, $3, $4, $5::jsonb, $6)
		`, snapshotID, node.Ordinal, node.Name, node.Type, string(rawConfig), nullableString(node.RawURI)); err != nil {
			return 0, fmt.Errorf("store subscription node %d: %w", node.Ordinal, err)
		}
	}

	for _, rule := range input.Document.Rules {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO plus_mihomo_subscription_rules
				(snapshot_id, ordinal, rule_text)
			VALUES ($1, $2, $3)
		`, snapshotID, rule.Ordinal, rule.Raw); err != nil {
			return 0, fmt.Errorf("store subscription rule %d: %w", rule.Ordinal, err)
		}
	}

	if _, err := tx.ExecContext(ctx, `
		UPDATE plus_mihomo_subscription_sources
		SET last_fetched_at = $2,
			last_status = 'succeeded',
			last_error = NULL,
			updated_at = NOW()
		WHERE id = $1
	`, input.SourceID, input.FetchedAt); err != nil {
		return 0, fmt.Errorf("update subscription source status: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit subscription snapshot: %w", err)
	}
	return snapshotID, nil
}

func (s *Store) ListSnapshots(ctx context.Context, sourceID int64) ([]Snapshot, error) {
	if s == nil || s.db == nil {
		return nil, errors.New("nil database")
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, source_id, fetched_at, format, COALESCE(content_type, ''), payload_sha256,
			node_count, rule_count, status, COALESCE(error_message, '')
		FROM plus_mihomo_subscription_snapshots
		WHERE source_id = $1
		ORDER BY fetched_at DESC, id DESC
	`, sourceID)
	if err != nil {
		return nil, fmt.Errorf("list subscription snapshots: %w", err)
	}
	defer rows.Close()
	var result []Snapshot
	for rows.Next() {
		var item Snapshot
		if err := rows.Scan(&item.ID, &item.SourceID, &item.FetchedAt, &item.Format, &item.ContentType,
			&item.PayloadSHA256, &item.NodeCount, &item.RuleCount, &item.Status, &item.ErrorMessage); err != nil {
			return nil, fmt.Errorf("scan subscription snapshot: %w", err)
		}
		result = append(result, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate subscription snapshots: %w", err)
	}
	return result, nil
}

func (s *Store) ListNodes(ctx context.Context, snapshotID int64) ([]StoredNode, error) {
	if s == nil || s.db == nil {
		return nil, errors.New("nil database")
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, snapshot_id, ordinal, name, node_type, raw_config, COALESCE(raw_uri, '')
		FROM plus_mihomo_subscription_nodes
		WHERE snapshot_id = $1
		ORDER BY ordinal ASC
	`, snapshotID)
	if err != nil {
		return nil, fmt.Errorf("list subscription nodes: %w", err)
	}
	defer rows.Close()
	var result []StoredNode
	for rows.Next() {
		var item StoredNode
		if err := rows.Scan(&item.ID, &item.SnapshotID, &item.Ordinal, &item.Name, &item.Type, &item.RawConfig, &item.RawURI); err != nil {
			return nil, fmt.Errorf("scan subscription node: %w", err)
		}
		result = append(result, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate subscription nodes: %w", err)
	}
	return result, nil
}

func (s *Store) ListRules(ctx context.Context, snapshotID int64) ([]StoredRule, error) {
	if s == nil || s.db == nil {
		return nil, errors.New("nil database")
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, snapshot_id, ordinal, rule_text
		FROM plus_mihomo_subscription_rules
		WHERE snapshot_id = $1
		ORDER BY ordinal ASC
	`, snapshotID)
	if err != nil {
		return nil, fmt.Errorf("list subscription rules: %w", err)
	}
	defer rows.Close()
	var result []StoredRule
	for rows.Next() {
		var item StoredRule
		if err := rows.Scan(&item.ID, &item.SnapshotID, &item.Ordinal, &item.RuleText); err != nil {
			return nil, fmt.Errorf("scan subscription rule: %w", err)
		}
		result = append(result, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate subscription rules: %w", err)
	}
	return result, nil
}

func nullableString(value string) any {
	if value == "" {
		return nil
	}
	return value
}
