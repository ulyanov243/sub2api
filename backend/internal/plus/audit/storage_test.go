package audit

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/config"
)

func TestGzipBytesRoundTrip(t *testing.T) {
	input := []byte(`{"model":"internal-test","content":"hello"}`)
	compressed, err := gzipBytes(input)
	if err != nil {
		t.Fatalf("gzipBytes() error = %v", err)
	}
	if string(compressed) == string(input) {
		t.Fatal("gzipBytes() returned uncompressed data")
	}
}

func TestObjectKeyUsesUTCDateAndCaptureID(t *testing.T) {
	record := Record{ID: "capture-1", StartedAt: time.Date(2026, 12, 23, 23, 30, 0, 0, time.FixedZone("local", 8*60*60))}
	if got, want := objectKey(record, "request"), "2026/12/23/capture-1/request.bin.gz"; got != want {
		t.Fatalf("objectKey() = %q, want %q", got, want)
	}
}

func TestPostgresIndexerLifecycle(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock.New() error = %v", err)
	}
	defer db.Close()

	indexer, err := newPostgresIndexer(db)
	if err != nil {
		t.Fatalf("newPostgresIndexer() error = %v", err)
	}
	record := Record{
		ID:               "capture-1",
		StartedAt:        time.Unix(100, 0).UTC(),
		FinishedAt:       time.Unix(101, 0).UTC(),
		Method:           "POST",
		Path:             "/v1/responses",
		Protocol:         "openai.responses",
		Status:           200,
		RequestBody:      []byte(`{"model":"x"}`),
		ResponseBody:     []byte(`{"id":"r"}`),
		RequestSHA256:    "req-hash",
		ResponseSHA256:   "resp-hash",
		RequestComplete:  true,
		ResponseComplete: true,
		Issues:           []string{},
	}

	mock.ExpectBegin()
	mock.ExpectExec(regexp.QuoteMeta("INSERT INTO plus_audit_captures")).
		WithArgs(
			record.ID, record.StartedAt, record.FinishedAt, record.DurationMS, record.Method, record.Path, record.Protocol,
			record.Status, record.Stream, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, len(record.RequestBody), len(record.ResponseBody), record.RequestSHA256, record.ResponseSHA256,
			record.RequestComplete, record.ResponseComplete, record.ResponseStarted, record.ResponseState, nil, nil, false, false, false, record.RequestTruncated, record.ResponseTruncated, driver.Value([]byte("[]")),
		).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(regexp.QuoteMeta("INSERT INTO plus_audit_bodies")).
		WithArgs(record.ID, "request", len(record.RequestBody), record.RequestSHA256).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(regexp.QuoteMeta("INSERT INTO plus_audit_bodies")).
		WithArgs(record.ID, "response", len(record.ResponseBody), record.ResponseSHA256).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(regexp.QuoteMeta("INSERT INTO plus_audit_attempts")).
		WithArgs(record.ID).WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectCommit()
	if err := indexer.Begin(context.Background(), record); err != nil {
		t.Fatalf("Begin() error = %v", err)
	}

	mock.ExpectExec(regexp.QuoteMeta("UPDATE plus_audit_bodies")).
		WithArgs(record.ID, "request", "objects/request", auditObjectContentType, "gzip", int64(10), record.RequestSHA256, "uploaded", "etag", nil).
		WillReturnResult(sqlmock.NewResult(0, 1))
	if err := indexer.MarkBody(context.Background(), record.ID, "request", objectReceipt{Key: "objects/request", ContentType: auditObjectContentType, Encoding: "gzip", ByteSize: 10, SHA256: record.RequestSHA256, ETag: "etag"}, nil); err != nil {
		t.Fatalf("MarkBody() error = %v", err)
	}

	mock.ExpectExec(regexp.QuoteMeta("UPDATE plus_audit_captures")).
		WithArgs(record.ID, "complete").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(regexp.QuoteMeta("UPDATE plus_audit_attempts")).
		WithArgs(record.ID, "succeeded", nil).WillReturnResult(sqlmock.NewResult(0, 1))
	if err := indexer.Finish(context.Background(), record, nil); err != nil {
		t.Fatalf("Finish() error = %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("sqlmock expectations: %v", err)
	}
}

func TestPostgresIndexerStoresFailureMessageBounded(t *testing.T) {
	err := boundedStorageError(errors.New("short"))
	if err != "short" {
		t.Fatalf("boundedStorageError() = %q", err)
	}
	long := boundedStorageError(errors.New(string(make([]byte, 2048))))
	if len(long) != 1024 {
		t.Fatalf("boundedStorageError() length = %d, want 1024", len(long))
	}
	if data, marshalErr := json.Marshal([]string{err}); marshalErr != nil || len(data) == 0 {
		t.Fatalf("issue JSON sanity check failed: %v", marshalErr)
	}
}

func TestRemoteStorageMisconfigurationKeepsAuditEnabled(t *testing.T) {
	service := New(config.PlusAuditConfig{
		Enabled:     true,
		QueueSize:   2,
		WorkerCount: 1,
		OSSEnabled:  true,
		SpoolDir:    t.TempDir(),
	})
	defer service.Close()
	if !service.enabled.Load() {
		t.Fatal("remote storage misconfiguration disabled the audit service")
	}
	service.submit(Record{ID: "fallback-record"})
}
