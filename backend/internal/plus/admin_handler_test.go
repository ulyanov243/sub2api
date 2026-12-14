package plus

import (
	"context"
	"net/http/httptest"
	"regexp"
	"testing"
	"time"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type handlerEncryptorStub struct{}

func (handlerEncryptorStub) Encrypt(value string) (string, error) { return "ciphertext:" + value, nil }
func (handlerEncryptorStub) Decrypt(value string) (string, error) {
	return "https://provider.example/sub?token=secret", nil
}

type handlerProberStub struct{}

func (handlerProberStub) ProbeProxy(context.Context, string) (*service.ProxyExitInfo, int64, error) {
	return &service.ProxyExitInfo{IP: "203.0.113.10", CountryCode: "JP"}, 20, nil
}

func TestListSourcesDoesNotExposeCiphertextOrURL(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	now := time.Date(2026, 12, 14, 1, 2, 3, 0, time.UTC)
	mock.ExpectQuery(regexp.QuoteMeta(`
        SELECT id, name, subscription_url_ciphertext, is_enabled, is_active,
            last_fetched_at, last_status, COALESCE(last_error, ''), created_at, updated_at
        FROM plus_mihomo_subscription_sources
        ORDER BY id ASC
    `)).WillReturnRows(sqlmock.NewRows([]string{"id", "name", "subscription_url_ciphertext", "is_enabled", "is_active", "last_fetched_at", "last_status", "last_error", "created_at", "updated_at"}).AddRow(1, "provider", "ciphertext:secret-token", true, true, now, "succeeded", "", now, now))

	h, err := NewAdminHandler(db, handlerEncryptorStub{}, handlerProberStub{}, nil)
	require.NoError(t, err)
	router := gin.New()
	router.GET("/sources", h.ListSources)
	request := httptest.NewRequest("GET", "/sources", nil)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)

	require.Equal(t, 200, recorder.Code)
	require.NotContains(t, recorder.Body.String(), "ciphertext:secret-token")
	require.NotContains(t, recorder.Body.String(), "secret-token")
	require.NoError(t, mock.ExpectationsWereMet())
}
