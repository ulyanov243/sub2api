package subscription

import (
	"context"
	"regexp"
	"testing"
	"time"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"
)

func TestStoreCreateSource(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	mock.ExpectQuery(regexp.QuoteMeta(`
		INSERT INTO plus_mihomo_subscription_sources
			(name, subscription_url_ciphertext)
		VALUES ($1, $2)
		RETURNING id
	`)).WithArgs("provider-a", "encrypted-url").
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(int64(7)))

	store, err := NewStore(db)
	require.NoError(t, err)
	id, err := store.CreateSource(context.Background(), "provider-a", "encrypted-url")
	require.NoError(t, err)
	require.Equal(t, int64(7), id)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestStoreSaveSnapshotWritesNodesRulesAndStatusAtomically(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	fetchedAt := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	mock.ExpectBegin()
	mock.ExpectQuery("INSERT INTO plus_mihomo_subscription_snapshots").
		WithArgs(int64(7), fetchedAt, "clash_yaml", "application/yaml", sqlmock.AnyArg(), 1, 1).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(int64(11)))
	mock.ExpectExec("INSERT INTO plus_mihomo_subscription_nodes").
		WithArgs(int64(11), 0, "Tokyo", "trojan", `{"password":"secret","server":"edge.example.com"}`, sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectExec("INSERT INTO plus_mihomo_subscription_rules").
		WithArgs(int64(11), 0, "DOMAIN-SUFFIX,openai.com,AI").
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectExec("UPDATE plus_mihomo_subscription_sources").
		WithArgs(int64(7), fetchedAt).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("UPDATE accounts a").
		WithArgs(int64(7), int64(11)).
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("DELETE FROM plus_mihomo_account_routes").
		WithArgs(int64(7), int64(11)).
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectCommit()

	store, err := NewStore(db)
	require.NoError(t, err)
	snapshotID, err := store.SaveSnapshot(context.Background(), SnapshotInput{
		SourceID:      7,
		ContentType:   "application/yaml",
		FetchedAt:     fetchedAt,
		PayloadSHA256: PayloadSHA256([]byte("payload")),
		Document: Document{
			Format: "clash_yaml",
			Nodes:  []Node{{Ordinal: 0, Name: "Tokyo", Type: "trojan", RawConfig: map[string]any{"password": "secret", "server": "edge.example.com"}}},
			Rules:  []Rule{{Ordinal: 0, Raw: "DOMAIN-SUFFIX,openai.com,AI"}},
		},
	})
	require.NoError(t, err)
	require.Equal(t, int64(11), snapshotID)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestRedactRawConfigRedactsEmbeddedURI(t *testing.T) {
	redacted := RedactRawConfig([]byte(`{"type":"trojan","uri":"trojan://secret@example.com:443?sni=example.com&token=abc"}`))
	got := string(redacted)
	require.NotContains(t, got, "secret")
	require.NotContains(t, got, "token=abc")
	require.Contains(t, got, "example.com")
}
