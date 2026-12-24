// Package audit contains the optional in-process model-call audit observer.
// It deliberately owns no gateway, authentication, or storage business logic.
package audit

import (
	"bufio"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

const (
	requestBodyIncomplete     = "request_body_incomplete"
	requestBodyTruncated      = "request_body_truncated"
	responseBodyTruncated     = "response_body_truncated"
	queueFull                 = "audit_queue_full"
	workerPanic               = "audit_worker_panic"
	storeFailed               = "audit_store_failed"
	downstreamWriteError      = "downstream_write_error"
	clientDisconnected        = "client_disconnected"
	requestContextCanceled    = "request_context_canceled"
	responseCompletionUnknown = "response_completion_unknown"
	maxBufferedBytes          = int64(256 * 1024 * 1024)
	defaultMaxBodyBytes       = int64(256 * 1024)
	defaultSpoolMaxBytes      = int64(1 * 1024 * 1024 * 1024)
	maxQueueSize              = 64 * 1024
	maxWorkerCount            = 128
)

// Record is the bounded audit representation handed to the background sink.
// Body fields contain at most MaxBodyBytes from configuration. The current
// enterprise-internal audit policy intentionally preserves captured bodies as-is.
type Record struct {
	ID                   string          `json:"id"`
	StartedAt            time.Time       `json:"started_at"`
	FinishedAt           time.Time       `json:"finished_at"`
	DurationMS           int64           `json:"duration_ms"`
	Method               string          `json:"method"`
	Path                 string          `json:"path"`
	Protocol             string          `json:"protocol"`
	Status               int             `json:"status"`
	Stream               bool            `json:"stream"`
	ClientRequestID      string          `json:"client_request_id,omitempty"`
	RequestID            string          `json:"request_id,omitempty"`
	UserID               int64           `json:"user_id,omitempty"`
	APIKeyID             int64           `json:"api_key_id,omitempty"`
	GroupID              int64           `json:"group_id,omitempty"`
	AccountID            int64           `json:"account_id,omitempty"`
	Model                string          `json:"model,omitempty"`
	Platform             string          `json:"platform,omitempty"`
	RemoteAddr           string          `json:"remote_addr,omitempty"`
	UserAgent            string          `json:"user_agent,omitempty"`
	RequestBody          []byte          `json:"request_body,omitempty"`
	ResponseBody         []byte          `json:"response_body,omitempty"`
	UpstreamRequestID    string          `json:"upstream_request_id,omitempty"`
	RequestSHA256        string          `json:"request_sha256,omitempty"`
	ResponseSHA256       string          `json:"response_sha256,omitempty"`
	RequestComplete      bool            `json:"request_complete"`
	ResponseComplete     bool            `json:"response_complete"`
	ResponseStarted      bool            `json:"response_started"`
	ResponseState        string          `json:"response_state,omitempty"`
	ParserVersion        string          `json:"parser_version,omitempty"`
	ResponseSummary      json.RawMessage `json:"response_summary,omitempty"`
	ProtocolComplete     bool            `json:"protocol_complete"`
	ParserComplete       bool            `json:"parser_complete"`
	ConversationComplete bool            `json:"conversation_complete"`
	RequestTruncated     bool            `json:"request_truncated"`
	ResponseTruncated    bool            `json:"response_truncated"`
	Issues               []string        `json:"issues,omitempty"`
	RetryCount           int             `json:"-"`
}

// Sink is the persistence boundary. Implementations must be independent of
// the gateway request path and should apply their own timeout and retry policy.
type Sink interface {
	Store(context.Context, Record) error
}

// Service owns the bounded queue and worker lifecycle.
type Service struct {
	enabled      atomic.Bool
	queue        chan Record
	sink         Sink
	logger       *slog.Logger
	maxBodyBytes int64
	stop         chan struct{}
	closed       chan struct{}
	once         sync.Once
	wg           sync.WaitGroup
	dropped      atomic.Uint64
	gapCount     atomic.Uint64
	storeErrors  atomic.Uint64
	workerPanics atomic.Uint64
	lastGap      atomic.Value
	db           *sql.DB
}

// GapSnapshot exposes bounded in-memory capture loss state for operations and
// future management APIs. It never participates in the request response path.
type GapSnapshot struct {
	Total       uint64    `json:"total"`
	QueueFull   uint64    `json:"queue_full"`
	StoreFailed uint64    `json:"store_failed"`
	WorkerPanic uint64    `json:"worker_panic"`
	LastReason  string    `json:"last_reason,omitempty"`
	LastAt      time.Time `json:"last_at,omitempty"`
}

// New creates an audit service. When disabled, it allocates no queue, workers,
// or storage and Middleware returns immediately.
func New(cfg config.PlusAuditConfig, loggers ...*slog.Logger) *Service {
	return NewWithDatabase(cfg, nil, loggers...)
}

// NewWithDatabase constructs the optional audit service with access to the
// shared PostgreSQL pool. The database is only used by the background sink.
// Request middleware never performs database or object-storage work.
func NewWithDatabase(cfg config.PlusAuditConfig, db *sql.DB, loggers ...*slog.Logger) *Service {
	var logger *slog.Logger
	if len(loggers) > 0 {
		logger = loggers[0]
	}
	if logger == nil {
		logger = slog.Default()
	}
	service := &Service{logger: logger, stop: make(chan struct{}), closed: make(chan struct{}), maxBodyBytes: defaultMaxBodyBytes, db: db}
	if !cfg.Enabled {
		close(service.closed)
		return service
	}
	queueSize := cfg.QueueSize
	if queueSize <= 0 {
		queueSize = 256
	}
	workers := cfg.WorkerCount
	if workers <= 0 {
		workers = 2
	}
	if queueSize > maxQueueSize || workers > maxWorkerCount {
		logger.Warn("plus audit disabled because its configuration exceeds worker limits",
			"queue_size", queueSize, "worker_count", workers, "max_queue_size", maxQueueSize, "max_worker_count", maxWorkerCount)
		close(service.closed)
		return service
	}
	maxBodyBytes := cfg.MaxBodyBytes
	if maxBodyBytes == 0 {
		maxBodyBytes = defaultMaxBodyBytes
	}
	if maxBodyBytes < 0 || maxBodyBytes > 64*1024*1024 || !safeMemoryBudget(queueSize, workers, maxBodyBytes) {
		logger.Warn("plus audit disabled because its configuration exceeds fail-open limits",
			"queue_size", queueSize, "worker_count", workers, "max_body_bytes", maxBodyBytes, "max_buffered_bytes", maxBufferedBytes)
		close(service.closed)
		return service
	}
	service.maxBodyBytes = maxBodyBytes
	service.queue = make(chan Record, queueSize)
	service.sink = newConfiguredSink(cfg, db, logger)
	service.enabled.Store(true)
	for i := 0; i < workers; i++ {
		service.wg.Add(1)
		go service.worker()
	}
	service.recoverSpool()
	return service
}

func safeMemoryBudget(queueSize, workers int, maxBodyBytes int64) bool {
	if queueSize <= 0 || workers <= 0 || maxBodyBytes <= 0 {
		return false
	}
	queueBytes := int64(queueSize) * 2 * maxBodyBytes
	parserBytes := int64(workers) * minInt64(8*1024*1024, 2*maxBodyBytes)
	gzipBytes := int64(workers) * minInt64(2*maxBodyBytes, 16*1024*1024)
	return queueBytes+parserBytes+gzipBytes <= maxBufferedBytes
}

func minInt64(a, b int64) int64 {
	if a < b {
		return a
	}
	return b
}

// Middleware returns the thin Gin connection point used by the gateway group.
func (s *Service) Middleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		if s == nil || !s.enabled.Load() || c == nil || c.Request == nil || !inScope(c.Request) {
			c.Next()
			return
		}
		s.observe(c)
	}
}

func (s *Service) observe(c *gin.Context) {
	started := time.Now().UTC()
	maxBodyBytes := s.maxBodyBytes
	reqCapture := newBoundedCapture(maxBodyBytes)
	originalBody := c.Request.Body
	if originalBody != nil {
		c.Request.Body = &observedBody{ReadCloser: originalBody, capture: reqCapture}
	}
	respCapture := newBoundedCapture(maxBodyBytes)
	originalWriter := c.Writer
	observedResponse := &observedWriter{ResponseWriter: originalWriter, capture: respCapture}
	c.Writer = observedResponse
	defer func() {
		recovered := recover()
		c.Writer = originalWriter
		if originalBody != nil {
			c.Request.Body = originalBody
		}
		safeSubmit(s, c, started, reqCapture, respCapture, observedResponse)
		if recovered != nil {
			// Preserve business panic semantics after audit finalization. Any panic
			// raised by audit finalization itself is swallowed by safeSubmit.
			s.logger.Error("plus audit observed request panic", "panic", recovered)
			panic(recovered)
		}
	}()
	c.Next()
}

func safeSubmit(s *Service, c *gin.Context, started time.Time, request, response *boundedCapture, writer *observedWriter) {
	defer func() {
		if recovered := recover(); recovered != nil {
			s.logger.Error("plus audit finalization panic", "panic", recovered)
			s.markGap("audit_finalization_panic")
		}
	}()
	record := buildRecord(c, started, request, response, writer)
	s.submit(record)
}

func (s *Service) submit(record Record) {
	if !s.enabled.Load() {
		return
	}
	select {
	case s.queue <- record:
	default:
		s.dropped.Add(1)
		record.Issues = append(record.Issues, queueFull)
		s.markGap(queueFull)
		s.logger.Warn("plus audit capture dropped", "capture_id", record.ID, "reason", queueFull)
	}
}

func (s *Service) worker() {
	defer s.wg.Done()
	for {
		if !s.workerIteration() {
			return
		}
	}
}

func (s *Service) workerIteration() (keepRunning bool) {
	keepRunning = true
	defer func() {
		if recovered := recover(); recovered != nil {
			s.workerPanics.Add(1)
			s.markGap(workerPanic)
			s.logger.Error("plus audit worker panic, recovering", "panic", recovered, "reason", workerPanic)
			time.Sleep(10 * time.Millisecond)
		}
	}()
	select {
	case record := <-s.queue:
		s.store(record)
	case <-s.stop:
		for {
			select {
			case record := <-s.queue:
				s.store(record)
			default:
				return false
			}
		}
	}
	return true
}

func (s *Service) store(record Record) {
	defer func() {
		if recovered := recover(); recovered != nil {
			s.storeErrors.Add(1)
			s.markGap(storeFailed)
			s.logger.Error("plus audit store panic", "capture_id", record.ID, "panic", recovered, "reason", storeFailed)
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	record = parseResponseSummary(record)
	if err := s.sink.Store(ctx, record); err != nil {
		s.storeErrors.Add(1)
		s.markGap(storeFailed)
		s.logger.Error("plus audit capture store failed", "capture_id", record.ID, "reason", storeFailed, "error", err)
		if record.RetryCount < 2 && s.enabled.Load() {
			record.RetryCount++
			record.Issues = appendUniqueIssue(record.Issues, "store_retry_scheduled")
			time.AfterFunc(time.Duration(record.RetryCount)*time.Second, func() {
				if s.enabled.Load() {
					s.submit(record)
				}
			})
		}
		return
	}
	if hasIssue(record.Issues, "spool_recovered") {
		removeSpoolRecord(s.sink, record.ID)
	}
}

func hasIssue(issues []string, wanted string) bool {
	for _, issue := range issues {
		if issue == wanted {
			return true
		}
	}
	return false
}

func (s *Service) recoverSpool() {
	fs := findFileSink(s.sink)
	if fs == nil {
		return
	}
	records, err := fs.Pending(1024)
	if err != nil {
		s.logger.Warn("plus audit spool recovery scan failed", "error", err)
		return
	}
	for _, record := range records {
		record.Issues = appendUniqueIssue(record.Issues, "spool_recovered")
		s.submit(record)
	}
	if len(records) > 0 {
		s.logger.Info("plus audit spool recovery queued", "count", len(records))
	}
}

func findFileSink(sink Sink) *fileSink {
	switch value := sink.(type) {
	case *fileSink:
		return value
	case *fallbackSink:
		return findFileSink(value.fallback)
	default:
		return nil
	}
}

func removeSpoolRecord(sink Sink, id string) {
	if fs := findFileSink(sink); fs != nil {
		_ = fs.Remove(id)
	}
}

// Close drains queued captures and stops workers. The router integration keeps
// the service for the process lifetime, while tests and future lifecycle wiring
// can call Close explicitly.
func (s *Service) Close() {
	if s == nil {
		return
	}
	if !s.enabled.Load() {
		if s.closed != nil {
			<-s.closed
		}
		return
	}
	s.once.Do(func() {
		s.enabled.Store(false)
		close(s.stop)
		s.wg.Wait()
		close(s.closed)
	})
	if s.closed != nil {
		<-s.closed
	}
}

func (s *Service) Dropped() uint64 {
	if s == nil {
		return 0
	}
	return s.dropped.Load()
}

func (s *Service) GapSnapshot() GapSnapshot {
	if s == nil {
		return GapSnapshot{}
	}
	snapshot := GapSnapshot{
		Total:       s.gapCount.Load(),
		QueueFull:   s.dropped.Load(),
		StoreFailed: s.storeErrors.Load(),
		WorkerPanic: s.workerPanics.Load(),
	}
	if value := s.lastGap.Load(); value != nil {
		gap := value.(gapEvent)
		snapshot.LastReason = gap.Reason
		snapshot.LastAt = gap.At
	}
	return snapshot
}

type gapEvent struct {
	Reason string
	At     time.Time
}

func (s *Service) markGap(reason string) {
	if s == nil || reason == "" {
		return
	}
	s.gapCount.Add(1)
	s.lastGap.Store(gapEvent{Reason: reason, At: time.Now().UTC()})
}

type boundedCapture struct {
	limit     int64
	data      []byte
	truncated bool
	eof       bool
}

func newBoundedCapture(limit int64) *boundedCapture {
	if limit < 0 {
		limit = 0
	}
	return &boundedCapture{limit: limit}
}

func (b *boundedCapture) append(data []byte) {
	if b == nil || len(data) == 0 {
		return
	}
	if b.limit == 0 {
		b.truncated = true
		return
	}
	remaining := b.limit - int64(len(b.data))
	if remaining <= 0 {
		b.truncated = true
		return
	}
	if int64(len(data)) > remaining {
		b.data = append(b.data, data[:remaining]...)
		b.truncated = true
		return
	}
	b.data = append(b.data, data...)
}

type observedBody struct {
	io.ReadCloser
	capture *boundedCapture
}

func (b *observedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if n > 0 {
		b.capture.append(p[:n])
	}
	if errors.Is(err, io.EOF) {
		b.capture.eof = true
	}
	return n, err
}

type observedWriter struct {
	gin.ResponseWriter
	capture  *boundedCapture
	written  bool
	writeErr error
}

func (w *observedWriter) WriteHeader(code int) {
	w.written = true
	w.ResponseWriter.WriteHeader(code)
}

func (w *observedWriter) WriteHeaderNow() {
	w.written = true
	w.ResponseWriter.WriteHeaderNow()
}

func (w *observedWriter) Flush() {
	w.written = true
	w.ResponseWriter.Flush()
}

func (w *observedWriter) Write(data []byte) (int, error) {
	n, err := w.ResponseWriter.Write(data)
	if n > 0 {
		w.written = true
	}
	if n > 0 {
		w.capture.append(data[:n])
	}
	if err != nil {
		w.writeErr = err
	}
	return n, err
}

func (w *observedWriter) WriteString(value string) (int, error) {
	n, err := w.ResponseWriter.WriteString(value)
	if n > 0 {
		w.written = true
	}
	if n > 0 {
		w.capture.append([]byte(value[:n]))
	}
	if err != nil {
		w.writeErr = err
	}
	return n, err
}

func buildRecord(c *gin.Context, started time.Time, request, response *boundedCapture, writer *observedWriter) Record {
	finished := time.Now().UTC()
	stream := strings.Contains(strings.ToLower(c.Writer.Header().Get("Content-Type")), "text/event-stream")
	responseState := "not_started"
	if writer.written {
		responseState = "completed"
	}
	if writer.writeErr != nil {
		responseState = "write_error"
	}
	if c.Request.Context().Err() != nil && writer.writeErr == nil {
		responseState = "request_context_canceled"
	}
	if stream && writer.written && writer.writeErr == nil {
		responseState = "completion_unknown"
	}
	responseComplete := responseState == "completed"
	record := Record{
		ID:                uuid.NewString(),
		StartedAt:         started,
		FinishedAt:        finished,
		DurationMS:        finished.Sub(started).Milliseconds(),
		Method:            c.Request.Method,
		Path:              c.Request.URL.Path,
		Protocol:          protocolForPath(c.Request.URL.Path),
		Status:            c.Writer.Status(),
		Stream:            stream,
		ClientRequestID:   contextString(c, ctxkey.ClientRequestID),
		RequestID:         contextString(c, ctxkey.RequestID),
		Model:             contextString(c, ctxkey.Model),
		Platform:          contextString(c, ctxkey.Platform),
		AccountID:         contextInt64(c, ctxkey.AccountID),
		RemoteAddr:        remoteAddr(c.Request.RemoteAddr),
		UserAgent:         boundedString(c.Request.UserAgent(), 512),
		RequestBody:       append([]byte(nil), request.data...),
		ResponseBody:      append([]byte(nil), response.data...),
		RequestComplete:   request.eof,
		ResponseComplete:  responseComplete,
		ResponseStarted:   writer.written,
		ResponseState:     responseState,
		RequestTruncated:  request.truncated,
		ResponseTruncated: response.truncated,
	}
	for _, header := range []string{"x-upstream-request-id", "xai-request-id", "request-id", "x-request-id"} {
		if value := strings.TrimSpace(writer.Header().Get(header)); value != "" {
			if header == "x-request-id" && (value == record.RequestID || value == record.ClientRequestID) {
				continue
			}
			record.UpstreamRequestID = boundedString(value, 256)
			break
		}
	}
	if request.truncated {
		record.Issues = append(record.Issues, requestBodyTruncated)
	}
	if !request.eof {
		record.Issues = append(record.Issues, requestBodyIncomplete)
	}
	if response.truncated {
		record.Issues = append(record.Issues, responseBodyTruncated)
	}
	if writer.writeErr != nil {
		record.Issues = append(record.Issues, downstreamWriteError)
		if isClientDisconnectError(writer.writeErr) {
			record.Issues = append(record.Issues, clientDisconnected)
		}
	}
	if c.Request.Context().Err() != nil {
		record.Issues = append(record.Issues, requestContextCanceled)
	}
	if stream && writer.written {
		record.Issues = append(record.Issues, responseCompletionUnknown)
	}
	if value, exists := c.Get("api_key"); exists {
		if key, ok := value.(*service.APIKey); ok && key != nil {
			record.APIKeyID = key.ID
			record.UserID = key.UserID
			if key.GroupID != nil {
				record.GroupID = *key.GroupID
			}
		}
	}
	if record.UserID == 0 {
		record.UserID = contextInt64(c, ctxkey.UserID)
	}
	record.RequestSHA256 = bodyHash(record.RequestBody)
	record.ResponseSHA256 = bodyHash(record.ResponseBody)
	return record
}

func isClientDisconnectError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, net.ErrClosed) || errors.Is(err, io.ErrClosedPipe) {
		return true
	}
	text := strings.ToLower(err.Error())
	return strings.Contains(text, "broken pipe") || strings.Contains(text, "connection reset") || strings.Contains(text, "closed network connection")
}

func inScope(r *http.Request) bool {
	if r == nil || r.Method != http.MethodPost {
		return false
	}
	path := r.URL.Path
	for _, prefix := range []string{
		"/v1/files", "/v1/images", "/v1/videos", "/v1/tts", "/v1/stt", "/v1/custom-voices",
		"/v1beta/cachedContents", "/antigravity/v1beta/cachedContents",
	} {
		if strings.HasPrefix(path, prefix) {
			return false
		}
	}
	for _, prefix := range []string{
		"/v1/", "/v1beta/", "/v3/", "/api/v3/", "/backend-api/codex/",
		"/antigravity/v1/", "/antigravity/v1beta/",
	} {
		if strings.HasPrefix(path, prefix) {
			return true
		}
	}
	for _, exact := range []string{"/responses", "/chat/completions", "/messages", "/messages/count_tokens"} {
		if path == exact {
			return true
		}
	}
	return false
}

func protocolForPath(path string) string {
	switch {
	case strings.Contains(path, "/responses"):
		return "openai.responses"
	case strings.Contains(path, "/chat/completions"):
		return "openai.chat_completions"
	case strings.Contains(path, "/messages"):
		return "anthropic.messages"
	case strings.Contains(path, "/generateContent"):
		return "gemini.generate_content"
	default:
		return "unknown"
	}
}

func contextString(c *gin.Context, key ctxkey.Key) string {
	if c == nil || c.Request == nil {
		return ""
	}
	value, _ := c.Request.Context().Value(key).(string)
	return boundedString(value, 256)
}

func contextInt64(c *gin.Context, key ctxkey.Key) int64 {
	if c == nil || c.Request == nil {
		return 0
	}
	value, _ := c.Request.Context().Value(key).(int64)
	return value
}

func remoteAddr(value string) string {
	host, _, err := net.SplitHostPort(value)
	if err == nil {
		return boundedString(host, 128)
	}
	return boundedString(value, 128)
}

func boundedString(value string, limit int) string {
	value = strings.TrimSpace(value)
	if len(value) > limit {
		return value[:limit]
	}
	return value
}

func bodyHash(body []byte) string {
	if len(body) == 0 {
		return ""
	}
	digest := sha256.Sum256(body)
	return hex.EncodeToString(digest[:])
}

type logSink struct{ logger *slog.Logger }

func newConfiguredSink(cfg config.PlusAuditConfig, db *sql.DB, logger *slog.Logger) Sink {
	spoolDir := strings.TrimSpace(cfg.SpoolDir)
	if spoolDir == "" {
		if base := strings.TrimSpace(os.Getenv("DATA_DIR")); base != "" {
			spoolDir = filepath.Join(base, "plus-audit-spool")
		} else {
			spoolDir = filepath.Join("data", "plus-audit-spool")
		}
	}
	local := localSink(spoolDir, cfg.SpoolMaxBytes, logger)
	if !cfg.PostgresEnabled && !cfg.OSSEnabled {
		return local
	}
	if !cfg.PostgresEnabled || !cfg.OSSEnabled {
		logger.Warn("plus audit remote storage requires both postgres_enabled and oss_enabled; using local spool")
		return local
	}
	remote, err := newRemoteSink(context.Background(), cfg, db)
	if err != nil {
		logger.Warn("plus audit remote storage disabled; using local sink", "error", sanitizeStorageError(err))
		return local
	}
	return &fallbackSink{primary: remote, fallback: local}
}

func localSink(dir string, maxBytes int64, logger *slog.Logger) Sink {
	if maxBytes <= 0 {
		maxBytes = defaultSpoolMaxBytes
	}
	return &fileSink{dir: dir, maxBytes: maxBytes, logger: logger}
}

func sanitizeStorageError(err error) string {
	if err == nil {
		return ""
	}
	text := err.Error()
	for _, secret := range []string{"access_key_id", "access_key_secret", "security_token"} {
		text = strings.ReplaceAll(text, secret, "credential")
	}
	return boundedString(text, 256)
}

func (s logSink) Store(_ context.Context, record Record) error {
	s.logger.Info("plus audit capture stored", "capture_id", record.ID, "path", record.Path, "status", record.Status, "request_bytes", len(record.RequestBody), "response_bytes", len(record.ResponseBody), "request_sha256", record.RequestSHA256, "response_sha256", record.ResponseSHA256, "issues", record.Issues)
	return nil
}

type fileSink struct {
	dir       string
	maxBytes  int64
	logger    *slog.Logger
	mu        sync.Mutex
	usedBytes int64
	loaded    bool
}

func (s *fileSink) Store(_ context.Context, record Record) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.MkdirAll(s.dir, 0700); err != nil {
		return err
	}
	if !s.loaded {
		entries, err := os.ReadDir(s.dir)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if entry.IsDir() || strings.HasPrefix(entry.Name(), ".audit-") {
				continue
			}
			if info, err := entry.Info(); err == nil {
				size := info.Size()
				if size > 0 && ((s.maxBytes > 0 && s.usedBytes > s.maxBytes-size) || s.usedBytes+size < s.usedBytes) {
					s.usedBytes = s.maxBytes
				} else {
					s.usedBytes += size
				}
			}
		}
		s.loaded = true
	}
	payload, err := json.Marshal(record)
	if err != nil {
		return fmt.Errorf("marshal audit record: %w", err)
	}
	if s.maxBytes > 0 && s.usedBytes+int64(len(payload)) > s.maxBytes {
		return fmt.Errorf("audit spool capacity exceeded")
	}
	tmp, err := os.CreateTemp(s.dir, ".audit-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0600); err != nil {
		_ = tmp.Close()
		return err
	}
	writer := bufio.NewWriter(tmp)
	if _, err := writer.Write(payload); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := writer.Flush(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	finalPath := filepath.Join(s.dir, record.ID+".json")
	if err := os.Rename(tmpName, finalPath); err != nil {
		return err
	}
	s.usedBytes += int64(len(payload))
	return nil
}

func (s *fileSink) Pending(limit int) ([]Record, error) {
	if s == nil || strings.TrimSpace(s.dir) == "" {
		return nil, nil
	}
	if limit <= 0 {
		limit = 1024
	}
	if err := os.MkdirAll(s.dir, 0700); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil, err
	}
	records := make([]Record, 0, minInt(limit, len(entries)))
	for _, entry := range entries {
		if len(records) >= limit || entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		data, readErr := os.ReadFile(filepath.Join(s.dir, entry.Name()))
		if readErr != nil {
			continue
		}
		var record Record
		if json.Unmarshal(data, &record) != nil || strings.TrimSpace(record.ID) == "" {
			_ = os.Rename(filepath.Join(s.dir, entry.Name()), filepath.Join(s.dir, entry.Name()+".corrupt"))
			continue
		}
		records = append(records, record)
	}
	return records, nil
}

func (s *fileSink) Remove(id string) error {
	if s == nil || strings.TrimSpace(id) == "" {
		return nil
	}
	return os.Remove(filepath.Join(s.dir, id+".json"))
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
