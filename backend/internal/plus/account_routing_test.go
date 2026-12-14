package plus

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"testing"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

type routingRepositoryStub struct {
	service.AccountRepository
	account *service.Account
}

func (s routingRepositoryStub) GetByID(context.Context, int64) (*service.Account, error) {
	return s.account, nil
}

type routingResolverStub struct {
	proxyURL string
	err      error
}

func (s routingResolverStub) ResolveNodeProxy(context.Context, int64) (string, error) {
	return s.proxyURL, s.err
}

func openRoutingDB(t *testing.T) (*sql.DB, sqlmock.Sqlmock) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return db, mock
}

func TestRoutingAccountRepositoryOverlaysPlusRoute(t *testing.T) {
	db, mock := openRoutingDB(t)
	mock.ExpectQuery(regexp.QuoteMeta(`
		SELECT account_id, node_id FROM plus_mihomo_account_routes WHERE enabled = TRUE
	`)).WillReturnRows(sqlmock.NewRows([]string{"account_id", "node_id"}).AddRow(int64(42), int64(7)))

	oldProxy := &service.Proxy{ID: 9, Name: "old", Protocol: "http", Host: "old.example.com", Port: 8080, Status: service.StatusActive}
	base := routingRepositoryStub{account: &service.Account{ID: 42, Schedulable: true, Proxy: oldProxy}}
	repo := &RoutingAccountRepository{AccountRepository: base, db: db, resolver: routingResolverStub{proxyURL: "socks5://u:p@127.0.0.1:18081"}}

	account, err := repo.GetByID(context.Background(), 42)
	require.NoError(t, err)
	require.NotSame(t, base.account, account)
	require.Equal(t, "socks5", account.Proxy.Protocol)
	require.Equal(t, "127.0.0.1", account.Proxy.Host)
	require.Equal(t, 18081, account.Proxy.Port)
	require.Equal(t, "u", account.Proxy.Username)
	require.Equal(t, "p", account.Proxy.Password)
	require.True(t, account.Schedulable)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestRoutingAccountRepositoryFailsClosedForUnavailableRoute(t *testing.T) {
	db, mock := openRoutingDB(t)
	mock.ExpectQuery(regexp.QuoteMeta(`
		SELECT account_id, node_id FROM plus_mihomo_account_routes WHERE enabled = TRUE
	`)).WillReturnRows(sqlmock.NewRows([]string{"account_id", "node_id"}).AddRow(int64(42), int64(7)))

	base := routingRepositoryStub{account: &service.Account{ID: 42, Schedulable: true, Proxy: &service.Proxy{Protocol: "http", Host: "old.example.com", Port: 8080}}}
	repo := &RoutingAccountRepository{AccountRepository: base, db: db, resolver: routingResolverStub{err: errors.New("runtime unavailable")}}

	account, err := repo.GetByID(context.Background(), 42)
	require.NoError(t, err)
	require.False(t, account.Schedulable)
	require.Nil(t, account.Proxy)
	require.Equal(t, "mihomo route unavailable", account.ErrorMessage)
	require.NoError(t, mock.ExpectationsWereMet())
}
