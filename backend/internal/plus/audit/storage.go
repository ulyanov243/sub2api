package audit

import (
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/Wei-Shaw/sub2api/internal/config"
)

const auditObjectContentType = "application/octet-stream"

type objectReceipt struct {
	Key         string
	ETag        string
	ByteSize    int64
	SHA256      string
	ContentType string
	Encoding    string
}

type auditObjectStore interface {
	Put(ctx context.Context, key string, body []byte, sha256sum string) (objectReceipt, error)
	Get(ctx context.Context, key string) ([]byte, error)
}

type auditIndexStore interface {
	Begin(ctx context.Context, record Record) error
	MarkBody(ctx context.Context, captureID, bodyType string, receipt objectReceipt, err error) error
	Finish(ctx context.Context, record Record, storageErr error) error
}

type remoteSink struct {
	index   auditIndexStore
	objects auditObjectStore
	timeout time.Duration
}

func (s *remoteSink) Store(ctx context.Context, record Record) error {
	if s == nil || (s.index == nil && s.objects == nil) {
		return errors.New("audit remote storage is not configured")
	}
	if s.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, s.timeout)
		defer cancel()
	}
	if s.index != nil {
		if err := s.index.Begin(ctx, record); err != nil {
			return fmt.Errorf("begin audit index: %w", err)
		}
	}

	var storageErrs []error
	for _, body := range []struct {
		kind string
		data []byte
		hash string
	}{
		{kind: "request", data: record.RequestBody, hash: record.RequestSHA256},
		{kind: "response", data: record.ResponseBody, hash: record.ResponseSHA256},
	} {
		if len(body.data) == 0 {
			if s.index != nil {
				if err := s.index.MarkBody(ctx, record.ID, body.kind, objectReceipt{ByteSize: 0, SHA256: body.hash}, nil); err != nil {
					storageErrs = append(storageErrs, fmt.Errorf("index empty %s body: %w", body.kind, err))
				}
			}
			continue
		}
		if s.objects == nil {
			err := errors.New("audit object storage is not configured")
			storageErrs = append(storageErrs, fmt.Errorf("%s body: %w", body.kind, err))
			if s.index != nil {
				_ = s.index.MarkBody(ctx, record.ID, body.kind, objectReceipt{ByteSize: int64(len(body.data)), SHA256: body.hash}, err)
			}
			continue
		}
		receipt, err := s.objects.Put(ctx, objectKey(record, body.kind), body.data, body.hash)
		if err != nil {
			storageErrs = append(storageErrs, fmt.Errorf("upload %s body: %w", body.kind, err))
		}
		if s.index != nil {
			if markErr := s.index.MarkBody(ctx, record.ID, body.kind, receipt, err); markErr != nil {
				storageErrs = append(storageErrs, fmt.Errorf("index %s body: %w", body.kind, markErr))
			}
		}
	}

	var storageErr error
	if len(storageErrs) > 0 {
		storageErr = errors.Join(storageErrs...)
	}
	if s.index != nil {
		if err := s.index.Finish(ctx, record, storageErr); err != nil {
			storageErr = errors.Join(storageErr, fmt.Errorf("finish audit index: %w", err))
		}
	}
	return storageErr
}

type fallbackSink struct {
	primary  Sink
	fallback Sink
}

func (s *fallbackSink) Store(ctx context.Context, record Record) error {
	if s == nil || s.primary == nil {
		if s != nil && s.fallback != nil {
			return s.fallback.Store(ctx, record)
		}
		return errors.New("audit sink is not configured")
	}
	if err := s.primary.Store(ctx, record); err == nil {
		return nil
	} else if s.fallback == nil {
		return err
	} else if fallbackErr := s.fallback.Store(ctx, record); fallbackErr != nil {
		return errors.Join(err, fmt.Errorf("local fallback: %w", fallbackErr))
	} else {
		// The local copy makes the record recoverable, but the requested remote
		// persistence was not confirmed and must remain visible as a gap.
		return err
	}
}

type s3ObjectStore struct {
	client *s3.Client
	bucket string
	prefix string
}

func newS3ObjectStore(ctx context.Context, cfg config.PlusAuditConfig) (*s3ObjectStore, error) {
	if strings.TrimSpace(cfg.OSSBucket) == "" || strings.TrimSpace(cfg.OSSAccessKeyID) == "" || strings.TrimSpace(cfg.OSSAccessKeySecret) == "" {
		return nil, errors.New("audit OSS bucket and credentials are required")
	}
	region := strings.TrimSpace(cfg.OSSRegion)
	if region == "" {
		region = "auto"
	}
	awsCfg, err := awsconfig.LoadDefaultConfig(ctx,
		awsconfig.WithRegion(region),
		awsconfig.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(cfg.OSSAccessKeyID, cfg.OSSAccessKeySecret, cfg.OSSSecurityToken)),
	)
	if err != nil {
		return nil, fmt.Errorf("load audit OSS config: %w", err)
	}
	client := s3.NewFromConfig(awsCfg, func(options *s3.Options) {
		if endpoint := strings.TrimSpace(cfg.OSSEndpoint); endpoint != "" {
			options.BaseEndpoint = aws.String(endpoint)
		}
		options.UsePathStyle = cfg.OSSForcePathStyle
	})
	prefix := strings.Trim(strings.TrimSpace(cfg.OSSPrefix), "/")
	if prefix != "" {
		prefix += "/"
	}
	return &s3ObjectStore{client: client, bucket: cfg.OSSBucket, prefix: prefix}, nil
}

func (s *s3ObjectStore) Put(ctx context.Context, key string, body []byte, sha256sum string) (objectReceipt, error) {
	compressed, err := gzipBytes(body)
	if err != nil {
		return objectReceipt{}, err
	}
	result, err := s.client.PutObject(ctx, &s3.PutObjectInput{
		Bucket:          aws.String(s.bucket),
		Key:             aws.String(s.prefix + key),
		Body:            bytes.NewReader(compressed),
		ContentType:     aws.String(auditObjectContentType),
		ContentEncoding: aws.String("gzip"),
		Metadata:        map[string]string{"sha256": sha256sum},
	})
	if err != nil {
		return objectReceipt{}, fmt.Errorf("S3 PutObject: %w", err)
	}
	etag := ""
	if result.ETag != nil {
		etag = strings.Trim(*result.ETag, "\"")
	}
	return objectReceipt{
		Key:         s.prefix + key,
		ETag:        etag,
		ByteSize:    int64(len(body)),
		SHA256:      sha256sum,
		ContentType: auditObjectContentType,
		Encoding:    "gzip",
	}, nil
}

func (s *s3ObjectStore) Get(ctx context.Context, key string) ([]byte, error) {
	result, err := s.client.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(key)})
	if err != nil {
		return nil, err
	}
	defer result.Body.Close()
	compressed, err := io.ReadAll(io.LimitReader(result.Body, 128*1024*1024+1))
	if err != nil {
		return nil, err
	}
	if len(compressed) > 128*1024*1024 {
		return nil, errors.New("audit object exceeds read limit")
	}
	reader, err := gzip.NewReader(bytes.NewReader(compressed))
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	data, err := io.ReadAll(io.LimitReader(reader, 64*1024*1024+1))
	if err != nil {
		return nil, err
	}
	if len(data) > 64*1024*1024 {
		return nil, errors.New("audit object exceeds decompressed read limit")
	}
	return data, nil
}

func gzipBytes(body []byte) ([]byte, error) {
	var buffer bytes.Buffer
	writer := gzip.NewWriter(&buffer)
	if _, err := writer.Write(body); err != nil {
		_ = writer.Close()
		return nil, err
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}

func objectKey(record Record, bodyType string) string {
	stamp := record.StartedAt.UTC()
	return path.Join(fmt.Sprintf("%04d", stamp.Year()), fmt.Sprintf("%02d", stamp.Month()), fmt.Sprintf("%02d", stamp.Day()), record.ID, bodyType+".bin.gz")
}

type postgresIndexer struct {
	db *sql.DB
}

func newPostgresIndexer(db *sql.DB) (*postgresIndexer, error) {
	if db == nil {
		return nil, errors.New("nil audit PostgreSQL database")
	}
	return &postgresIndexer{db: db}, nil
}

func (s *postgresIndexer) Begin(ctx context.Context, record Record) error {
	issues, err := json.Marshal(record.Issues)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	_, err = tx.ExecContext(ctx, `
		INSERT INTO plus_audit_captures (
			capture_id, started_at, finished_at, duration_ms, method, path, protocol,
			status, is_stream, client_request_id, request_id, user_id, api_key_id,
			upstream_request_id, group_id, account_id, model, platform, remote_addr, user_agent,
			request_bytes, response_bytes, request_sha256, response_sha256,
			request_complete, response_complete, response_started, response_state,
			parser_version, response_summary, protocol_complete, parser_complete, conversation_complete,
			request_truncated, response_truncated, capture_state, issues, updated_at
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24,$25,$26,$27,$28,$29,$30,$31,$32,$33,$34,$35,'pending',$36,NOW())
		ON CONFLICT (capture_id) DO UPDATE SET updated_at = NOW()
	`, record.ID, record.StartedAt, record.FinishedAt, record.DurationMS, record.Method, record.Path,
		record.Protocol, record.Status, record.Stream, nullableString(record.ClientRequestID), nullableString(record.RequestID), nullableInt64(record.UserID), nullableInt64(record.APIKeyID), nullableString(record.UpstreamRequestID), nullableInt64(record.GroupID), nullableInt64(record.AccountID), nullableString(record.Model), nullableString(record.Platform), nullableString(record.RemoteAddr), nullableString(record.UserAgent), len(record.RequestBody), len(record.ResponseBody), nullableString(record.RequestSHA256), nullableString(record.ResponseSHA256), record.RequestComplete, record.ResponseComplete, record.ResponseStarted, record.ResponseState, nullableString(record.ParserVersion), nullableJSON(record.ResponseSummary), record.ProtocolComplete, record.ParserComplete, record.ConversationComplete, record.RequestTruncated, record.ResponseTruncated, issues)
	if err != nil {
		return err
	}
	for _, bodyType := range []string{"request", "response"} {
		_, err = tx.ExecContext(ctx, `
			INSERT INTO plus_audit_bodies (capture_id, body_type, byte_size, sha256, upload_status)
			VALUES ($1,$2,$3,$4,'pending')
			ON CONFLICT (capture_id, body_type) DO UPDATE SET updated_at = NOW()
		`, record.ID, bodyType, bodySize(record, bodyType), nullableString(bodyHashForType(record, bodyType)))
		if err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO plus_audit_attempts (capture_id, stage, attempt, status) VALUES ($1,'capture',1,'started')`, record.ID)
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (s *postgresIndexer) MarkBody(ctx context.Context, captureID, bodyType string, receipt objectReceipt, storeErr error) error {
	status := "uploaded"
	if receipt.Key == "" && receipt.ByteSize == 0 {
		status = "not_present"
	}
	if storeErr != nil {
		status = "failed"
	}
	var errorMessage any
	if storeErr != nil {
		errorMessage = boundedStorageError(storeErr)
	}
	_, err := s.db.ExecContext(ctx, `
		UPDATE plus_audit_bodies
		SET object_key=$3, content_type=COALESCE(NULLIF($4,''), content_type), content_encoding=NULLIF($5,''),
		    byte_size=$6, sha256=NULLIF($7,''), upload_status=$8, etag=NULLIF($9,''),
		    error_message=$10, uploaded_at=CASE WHEN $8='uploaded' THEN NOW() ELSE uploaded_at END, updated_at=NOW()
		WHERE capture_id=$1 AND body_type=$2
	`, captureID, bodyType, nullableString(receipt.Key), receipt.ContentType, receipt.Encoding, receipt.ByteSize, receipt.SHA256, status, nullableString(receipt.ETag), errorMessage)
	return err
}

func (s *postgresIndexer) Finish(ctx context.Context, record Record, storageErr error) error {
	state := "complete"
	if storageErr != nil || len(record.Issues) > 0 || !record.RequestComplete || !record.ResponseComplete {
		state = "partial"
	}
	_, err := s.db.ExecContext(ctx, `UPDATE plus_audit_captures SET capture_state=$2, updated_at=NOW() WHERE capture_id=$1`, record.ID, state)
	if err != nil {
		return err
	}
	status := "succeeded"
	if storageErr != nil {
		status = "failed"
	}
	_, err = s.db.ExecContext(ctx, `
		UPDATE plus_audit_attempts SET status=$2, error_message=$3, finished_at=NOW()
		WHERE capture_id=$1 AND stage='capture' AND attempt=1
	`, record.ID, status, nullableError(storageErr))
	return err
}

func bodySize(record Record, bodyType string) int {
	if bodyType == "request" {
		return len(record.RequestBody)
	}
	return len(record.ResponseBody)
}

func bodyHashForType(record Record, bodyType string) string {
	if bodyType == "request" {
		return record.RequestSHA256
	}
	return record.ResponseSHA256
}

func nullableString(value string) any {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	return value
}

func nullableInt64(value int64) any {
	if value == 0 {
		return nil
	}
	return value
}

func nullableJSON(value json.RawMessage) any {
	if len(value) == 0 {
		return nil
	}
	return []byte(value)
}

func nullableError(err error) any {
	if err == nil {
		return nil
	}
	return boundedStorageError(err)
}

func boundedStorageError(err error) string {
	if err == nil {
		return ""
	}
	text := strings.TrimSpace(err.Error())
	if len(text) > 1024 {
		return text[:1024]
	}
	return text
}

func newRemoteSink(ctx context.Context, cfg config.PlusAuditConfig, db *sql.DB) (Sink, error) {
	if !cfg.PostgresEnabled || !cfg.OSSEnabled {
		return nil, errors.New("audit remote storage requires both PostgreSQL and OSS")
	}
	remote := &remoteSink{timeout: auditStorageTimeout(cfg)}
	if cfg.PostgresEnabled {
		index, err := newPostgresIndexer(db)
		if err != nil {
			return nil, err
		}
		remote.index = index
	}
	if cfg.OSSEnabled {
		objects, err := newS3ObjectStore(ctx, cfg)
		if err != nil {
			return nil, err
		}
		remote.objects = objects
	}
	if remote.index == nil && remote.objects == nil {
		return nil, errors.New("audit remote storage has no enabled backend")
	}
	return remote, nil
}

// Keep the timeout field part of the configuration contract while the worker
// currently supplies its own bounded context. It will be used by retry workers.
func auditStorageTimeout(cfg config.PlusAuditConfig) time.Duration {
	if cfg.OSSRequestTimeoutSec <= 0 {
		return 10 * time.Second
	}
	return time.Duration(cfg.OSSRequestTimeoutSec) * time.Second
}
