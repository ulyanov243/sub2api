package migrations

import (
	"context"
	"database/sql"
	"testing"
	"testing/fstest"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"
)

func TestPlusMigrationNamesAreIndependentFromUpstreamNumbering(t *testing.T) {
	names, err := MigrationNames()
	require.NoError(t, err)
	require.Equal(t, []string{"001_mihomo_subscription_snapshots.sql", "002_encrypt_subscription_url.sql", "003_mihomo_runtime_and_measurements.sql", "004_runtime_publish_state.sql", "005_account_route_proxy_state.sql"}, names)
	for _, name := range names {
		require.NotContains(t, name, "253_")
	}
}

func TestApplyFSKeepsAdvisoryLockAndMigrationTransactionOnOneConnection(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	migrationFS := fstest.MapFS{
		"001_test.sql": &fstest.MapFile{Data: []byte("CREATE TABLE plus_test (id BIGINT NOT NULL);")},
	}

	mock.ExpectExec(`SELECT pg_advisory_lock\(\$1\)`).
		WithArgs(advisoryLockID).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`CREATE TABLE IF NOT EXISTS plus_schema_migrations`).
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(`SELECT checksum FROM plus_schema_migrations WHERE filename = \$1`).
		WithArgs("001_test.sql").
		WillReturnError(sql.ErrNoRows)
	mock.ExpectBegin()
	mock.ExpectExec(`CREATE TABLE plus_test`).
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(`INSERT INTO plus_schema_migrations \(filename, checksum\) VALUES \(\$1, \$2\)`).
		WithArgs("001_test.sql", checksum([]byte("CREATE TABLE plus_test (id BIGINT NOT NULL);"))).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	mock.ExpectExec(`SELECT pg_advisory_unlock\(\$1\)`).
		WithArgs(advisoryLockID).
		WillReturnResult(sqlmock.NewResult(0, 1))

	require.NoError(t, applyFS(context.Background(), db, migrationFS))
	require.NoError(t, mock.ExpectationsWereMet())
}
