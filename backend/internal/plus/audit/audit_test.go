package audit

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

func TestDisabledAuditLeavesGatewayPathUntouched(t *testing.T) {
	gin.SetMode(gin.TestMode)
	auditService := New(config.PlusAuditConfig{})
	r := gin.New()
	r.Use(auditService.Middleware())
	r.POST("/v1/responses", func(c *gin.Context) {
		body, err := c.GetRawData()
		if err != nil {
			t.Fatal(err)
		}
		c.Data(http.StatusCreated, "application/json", append([]byte(`{"body":`), append(body, '}')...))
	})

	req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	req.Body = http.NoBody
	res := httptest.NewRecorder()
	r.ServeHTTP(res, req)
	if res.Code != http.StatusCreated {
		t.Fatalf("status = %d", res.Code)
	}
	if auditService.Dropped() != 0 {
		t.Fatalf("disabled service dropped captures: %d", auditService.Dropped())
	}
}

func TestAuditPreservesResponseAndWritesBoundedRecord(t *testing.T) {
	gin.SetMode(gin.TestMode)
	dir := t.TempDir()
	auditService := New(config.PlusAuditConfig{
		Enabled:      true,
		QueueSize:    8,
		WorkerCount:  1,
		MaxBodyBytes: 64,
		SpoolDir:     dir,
	})
	defer auditService.Close()

	r := gin.New()
	r.Use(auditService.Middleware())
	r.POST("/v1/chat/completions", func(c *gin.Context) {
		body, err := c.GetRawData()
		if err != nil {
			t.Fatal(err)
		}
		ctx := context.WithValue(c.Request.Context(), ctxkey.Model, "gpt-test")
		ctx = context.WithValue(ctx, ctxkey.ClientRequestID, "client-123")
		ctx = context.WithValue(ctx, ctxkey.AccountID, int64(77))
		c.Request = c.Request.WithContext(ctx)
		c.Set("api_key", &service.APIKey{ID: 11, UserID: 22, GroupID: pointerInt64(33)})
		c.Data(http.StatusOK, "application/json", append([]byte(`{"echo":`), append(body, '}')...))
	})

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-test","input":"hello"}`))
	req.Header.Set("User-Agent", "audit-test")
	res := httptest.NewRecorder()
	r.ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("status = %d", res.Code)
	}
	if got := res.Body.String(); got != `{"echo":{"model":"gpt-test","input":"hello"}}` {
		t.Fatalf("response changed: %s", got)
	}

	var path string
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		entries, _ := os.ReadDir(dir)
		if len(entries) == 1 {
			path = filepath.Join(dir, entries[0].Name())
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if path == "" {
		t.Fatal("audit record was not written")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var record Record
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatal(err)
	}
	if record.Protocol != "openai.chat_completions" || record.UserID != 22 || record.APIKeyID != 11 || record.GroupID != 33 || record.AccountID != 77 {
		t.Fatalf("metadata mismatch: %+v", record)
	}
	if string(record.RequestBody) != `{"model":"gpt-test","input":"hello"}` {
		t.Fatalf("request body mismatch: %s", record.RequestBody)
	}
	if string(record.ResponseBody) != `{"echo":{"model":"gpt-test","input":"hello"}}` {
		t.Fatalf("response body mismatch: %s", record.ResponseBody)
	}
	if record.RequestTruncated || record.ResponseTruncated {
		t.Fatalf("unexpected truncation: %+v", record)
	}
}

func pointerInt64(value int64) *int64 { return &value }

type panicThenRecordingSink struct {
	calls   atomic.Int32
	records chan Record
}

func (s *panicThenRecordingSink) Store(_ context.Context, record Record) error {
	if s.calls.Add(1) == 1 {
		panic("test sink panic")
	}
	s.records <- record
	return nil
}

func TestInvalidAuditLimitsFailOpen(t *testing.T) {
	auditService := New(config.PlusAuditConfig{
		Enabled:      true,
		QueueSize:    8,
		WorkerCount:  1,
		MaxBodyBytes: 64 * 1024 * 1024,
	})
	if auditService.enabled.Load() {
		t.Fatal("audit service should be disabled for an unsafe memory limit")
	}

	r := gin.New()
	r.Use(auditService.Middleware())
	r.POST("/v1/responses", func(c *gin.Context) { c.Status(http.StatusNoContent) })
	res := httptest.NewRecorder()
	r.ServeHTTP(res, httptest.NewRequest(http.MethodPost, "/v1/responses", nil))
	if res.Code != http.StatusNoContent {
		t.Fatalf("status = %d", res.Code)
	}
}

func TestHugeWorkerConfigurationFailsOpen(t *testing.T) {
	auditService := New(config.PlusAuditConfig{
		Enabled:     true,
		QueueSize:   maxQueueSize + 1,
		WorkerCount: 1,
	})
	if auditService.enabled.Load() {
		t.Fatal("audit service should be disabled for an unsafe queue size")
	}
}

func TestSinkPanicDoesNotStopWorker(t *testing.T) {
	auditService := New(config.PlusAuditConfig{Enabled: true, QueueSize: 4, WorkerCount: 1})
	sink := &panicThenRecordingSink{records: make(chan Record, 1)}
	auditService.sink = sink

	auditService.submit(Record{ID: "first"})
	auditService.submit(Record{ID: "second"})
	defer auditService.Close()

	select {
	case record := <-sink.records:
		if record.ID != "second" {
			t.Fatalf("record after sink panic = %q", record.ID)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("worker did not process a record after sink panic")
	}
	if snapshot := auditService.GapSnapshot(); snapshot.StoreFailed == 0 {
		t.Fatalf("sink panic was not recorded: %+v", snapshot)
	}
}

func TestQueueFullIsReportedInGapSnapshot(t *testing.T) {
	auditService := &Service{logger: slog.Default(), queue: make(chan Record, 1)}
	auditService.enabled.Store(true)
	auditService.submit(Record{ID: "first"})
	auditService.submit(Record{ID: "second"})

	snapshot := auditService.GapSnapshot()
	if snapshot.QueueFull != 1 || snapshot.Total != 1 || snapshot.LastReason != queueFull {
		t.Fatalf("unexpected gap snapshot: %+v", snapshot)
	}
}

func TestSpoolCapacityFailureIsBounded(t *testing.T) {
	sink := &fileSink{dir: t.TempDir(), maxBytes: 1, logger: slog.Default()}
	err := sink.Store(context.Background(), Record{ID: "too-large", RequestBody: []byte("payload")})
	if err == nil || !strings.Contains(err.Error(), "capacity exceeded") {
		t.Fatalf("expected capacity error, got %v", err)
	}
}

func TestCloseDrainsQueuedCaptures(t *testing.T) {
	auditService := New(config.PlusAuditConfig{Enabled: true, QueueSize: 1, WorkerCount: 1})
	sink := &recordingSink{records: make(chan Record, 1)}
	auditService.sink = sink
	auditService.submit(Record{ID: "drain-me"})
	auditService.Close()

	select {
	case record := <-sink.records:
		if record.ID != "drain-me" {
			t.Fatalf("drained record = %q", record.ID)
		}
	default:
		t.Fatal("queued capture was not drained before Close returned")
	}
}

type recordingSink struct {
	records chan Record
}

func (s *recordingSink) Store(_ context.Context, record Record) error {
	s.records <- record
	return nil
}

func TestSSECompletionIsUnknown(t *testing.T) {
	gin.SetMode(gin.TestMode)
	auditService := New(config.PlusAuditConfig{Enabled: true, QueueSize: 2, WorkerCount: 1})
	sink := &recordingSink{records: make(chan Record, 1)}
	auditService.sink = sink
	defer auditService.Close()

	r := gin.New()
	r.Use(auditService.Middleware())
	r.POST("/v1/chat/completions", func(c *gin.Context) {
		c.Header("Content-Type", "text/event-stream")
		_, _ = c.Writer.Write([]byte("data: [DONE]\n\n"))
	})
	res := httptest.NewRecorder()
	r.ServeHTTP(res, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil))
	if res.Code != http.StatusOK {
		t.Fatalf("status = %d", res.Code)
	}

	select {
	case record := <-sink.records:
		if record.ResponseComplete || record.ResponseState != "completion_unknown" {
			t.Fatalf("unexpected SSE completion state: %+v", record)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("SSE capture was not stored")
	}
}

func TestClientDisconnectErrorClassification(t *testing.T) {
	if !isClientDisconnectError(errors.New("write: broken pipe")) {
		t.Fatal("broken pipe should be classified as client disconnect")
	}
}
