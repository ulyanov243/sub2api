package audit

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/gin-gonic/gin"
)

// RegisterAdminRoutes exposes a small read-only audit operations surface. The
// caller supplies the existing Sub2API admin middleware, so audit does not
// create a second authentication or permission system.
func (s *Service) RegisterAdminRoutes(group *gin.RouterGroup, adminAuth gin.HandlerFunc) {
	if s == nil || group == nil {
		return
	}
	group.Use(adminAuth)
	s.RegisterRoutes(group)
}

// RegisterRoutes registers handlers under an already authenticated admin
// group. Keeping the registration separate lets the upstream admin router
// retain its rate limit, compliance and management-audit middleware.
func (s *Service) RegisterRoutes(group *gin.RouterGroup) {
	if s == nil || group == nil {
		return
	}
	group.GET("/status", s.adminStatus)
	group.GET("/captures", s.adminList)
	group.GET("/captures/:id", s.adminGet)
	group.GET("/captures/:id/body/:type", s.adminBody)
	group.GET("/failures", s.adminFailures)
}

type auditCaptureView struct {
	ID                string          `json:"id"`
	StartedAt         time.Time       `json:"started_at"`
	FinishedAt        *time.Time      `json:"finished_at,omitempty"`
	DurationMS        int64           `json:"duration_ms"`
	Method            string          `json:"method"`
	Path              string          `json:"path"`
	Protocol          string          `json:"protocol"`
	Status            int             `json:"status"`
	Stream            bool            `json:"stream"`
	ClientRequestID   string          `json:"client_request_id,omitempty"`
	RequestID         string          `json:"request_id,omitempty"`
	UpstreamRequestID string          `json:"upstream_request_id,omitempty"`
	UserID            *int64          `json:"user_id,omitempty"`
	APIKeyID          *int64          `json:"api_key_id,omitempty"`
	GroupID           *int64          `json:"group_id,omitempty"`
	AccountID         *int64          `json:"account_id,omitempty"`
	Model             string          `json:"model,omitempty"`
	Platform          string          `json:"platform,omitempty"`
	CaptureState      string          `json:"capture_state"`
	Issues            json.RawMessage `json:"issues"`
	CreatedAt         time.Time       `json:"created_at"`
	UpdatedAt         time.Time       `json:"updated_at"`
}

func (s *Service) adminStatus(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"enabled": s.enabled.Load(), "gaps": s.GapSnapshot()})
}

func (s *Service) adminFailures(c *gin.Context) {
	if s.db == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "audit index is unavailable"})
		return
	}
	limit := parseBoundedInt(c.Query("limit"), 50, 100)
	rows, err := s.db.QueryContext(c.Request.Context(), `SELECT capture_id, stage, attempt, status, error_message, started_at, finished_at FROM plus_audit_attempts WHERE status='failed' ORDER BY started_at DESC LIMIT $1`, limit)
	if err != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "audit failure query failed"})
		return
	}
	defer rows.Close()
	items := make([]gin.H, 0, limit)
	for rows.Next() {
		var captureID, stage, status string
		var attempt int
		var errorMessage sql.NullString
		var startedAt time.Time
		var finishedAt *time.Time
		if err := rows.Scan(&captureID, &stage, &attempt, &status, &errorMessage, &startedAt, &finishedAt); err != nil {
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": "audit failure row decode failed"})
			return
		}
		items = append(items, gin.H{"capture_id": captureID, "stage": stage, "attempt": attempt, "status": status, "error_message": errorMessage.String, "started_at": startedAt, "finished_at": finishedAt})
	}
	c.JSON(http.StatusOK, gin.H{"items": items, "limit": limit})
}

func (s *Service) adminList(c *gin.Context) {
	if s.db == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "audit index is unavailable"})
		return
	}
	limit := parseBoundedInt(c.Query("limit"), 50, 100)
	offset := parseBoundedInt(c.Query("offset"), 0, 1_000_000)
	where := []string{"1=1"}
	args := make([]any, 0, 8)
	add := func(condition string, value any) {
		args = append(args, value)
		where = append(where, condition+" $"+strconv.Itoa(len(args)))
	}
	if value := strings.TrimSpace(c.Query("request_id")); value != "" {
		add("request_id =", value)
	}
	if value := strings.TrimSpace(c.Query("user_id")); value != "" {
		if parsed, err := strconv.ParseInt(value, 10, 64); err == nil {
			add("user_id =", parsed)
		}
	}
	if value := strings.TrimSpace(c.Query("model")); value != "" {
		add("model =", value)
	}
	if value := strings.TrimSpace(c.Query("status")); value != "" {
		if parsed, err := strconv.Atoi(value); err == nil {
			add("status =", parsed)
		}
	}
	if value := strings.TrimSpace(c.Query("from")); value != "" {
		if parsed, err := time.Parse(time.RFC3339, value); err == nil {
			add("started_at >=", parsed)
		}
	}
	if value := strings.TrimSpace(c.Query("to")); value != "" {
		if parsed, err := time.Parse(time.RFC3339, value); err == nil {
			add("started_at <", parsed)
		}
	}
	query := `SELECT capture_id, started_at, finished_at, duration_ms, method, path, protocol, status,
		is_stream, client_request_id, request_id, upstream_request_id, user_id, api_key_id,
		group_id, account_id, model, platform, capture_state, issues, created_at, updated_at
		FROM plus_audit_captures WHERE ` + strings.Join(where, " AND ") + ` ORDER BY started_at DESC LIMIT $` + strconv.Itoa(len(args)+1) + ` OFFSET $` + strconv.Itoa(len(args)+2)
	args = append(args, limit, offset)
	rows, err := s.db.QueryContext(c.Request.Context(), query, args...)
	if err != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "audit index query failed"})
		return
	}
	defer rows.Close()
	items := make([]auditCaptureView, 0, limit)
	for rows.Next() {
		var item auditCaptureView
		var clientID, requestID, upstreamID, model, platform, state sql.NullString
		var userID, apiKeyID, groupID, accountID sql.NullInt64
		if err := rows.Scan(&item.ID, &item.StartedAt, &item.FinishedAt, &item.DurationMS, &item.Method, &item.Path, &item.Protocol, &item.Status, &item.Stream, &clientID, &requestID, &upstreamID, &userID, &apiKeyID, &groupID, &accountID, &model, &platform, &state, &item.Issues, &item.CreatedAt, &item.UpdatedAt); err != nil {
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": "audit index row decode failed"})
			return
		}
		item.ClientRequestID, item.RequestID, item.UpstreamRequestID, item.Model, item.Platform, item.CaptureState = clientID.String, requestID.String, upstreamID.String, model.String, platform.String, state.String
		item.UserID, item.APIKeyID, item.GroupID, item.AccountID = nullableViewInt(userID), nullableViewInt(apiKeyID), nullableViewInt(groupID), nullableViewInt(accountID)
		items = append(items, item)
	}
	c.JSON(http.StatusOK, gin.H{"items": items, "limit": limit, "offset": offset})
}

func (s *Service) adminGet(c *gin.Context) {
	if s.db == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "audit index is unavailable"})
		return
	}
	var item auditCaptureView
	var clientID, requestID, upstreamID, model, platform, state sql.NullString
	var userID, apiKeyID, groupID, accountID sql.NullInt64
	err := s.db.QueryRowContext(c.Request.Context(), `SELECT capture_id, started_at, finished_at, duration_ms, method, path, protocol, status, is_stream, client_request_id, request_id, upstream_request_id, user_id, api_key_id, group_id, account_id, model, platform, capture_state, issues, created_at, updated_at FROM plus_audit_captures WHERE capture_id=$1`, c.Param("id")).Scan(&item.ID, &item.StartedAt, &item.FinishedAt, &item.DurationMS, &item.Method, &item.Path, &item.Protocol, &item.Status, &item.Stream, &clientID, &requestID, &upstreamID, &userID, &apiKeyID, &groupID, &accountID, &model, &platform, &state, &item.Issues, &item.CreatedAt, &item.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		c.JSON(http.StatusNotFound, gin.H{"error": "capture not found"})
		return
	}
	if err != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "audit index query failed"})
		return
	}
	item.ClientRequestID, item.RequestID, item.UpstreamRequestID, item.Model, item.Platform, item.CaptureState = clientID.String, requestID.String, upstreamID.String, model.String, platform.String, state.String
	item.UserID, item.APIKeyID, item.GroupID, item.AccountID = nullableViewInt(userID), nullableViewInt(apiKeyID), nullableViewInt(groupID), nullableViewInt(accountID)
	c.JSON(http.StatusOK, item)
}

func (s *Service) adminBody(c *gin.Context) {
	if s.db == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "audit index is unavailable"})
		return
	}
	bodyType := c.Param("type")
	if bodyType != "request" && bodyType != "response" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid body type"})
		return
	}
	var objectKey sql.NullString
	if err := s.db.QueryRowContext(c.Request.Context(), `SELECT object_key FROM plus_audit_bodies WHERE capture_id=$1 AND body_type=$2`, c.Param("id"), bodyType).Scan(&objectKey); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			c.JSON(http.StatusNotFound, gin.H{"error": "body not found"})
		} else {
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": "audit body query failed"})
		}
		return
	}
	data, err := s.readSpoolBody(c.Param("id"), bodyType)
	if err != nil || len(data) == 0 {
		if objectKey.Valid {
			if objects := findObjectStore(s.sink); objects != nil {
				data, err = objects.Get(c.Request.Context(), objectKey.String)
			}
		}
		if err != nil || len(data) == 0 {
			c.JSON(http.StatusNotFound, gin.H{"error": "body is not available", "object_key": objectKey.String})
			return
		}
	}
	if s.db != nil {
		_, _ = s.db.ExecContext(context.Background(), `INSERT INTO plus_audit_body_access_logs (capture_id, body_type, actor_user_id, remote_addr) VALUES ($1,$2,$3,$4)`, c.Param("id"), bodyType, requestUserID(c), c.ClientIP())
	}
	c.Data(http.StatusOK, "application/octet-stream", data)
}

func (s *Service) readSpoolBody(id, bodyType string) ([]byte, error) {
	fs := findFileSink(s.sink)
	if fs == nil {
		return nil, errors.New("spool unavailable")
	}
	data, err := os.ReadFile(filepath.Join(fs.dir, id+".json"))
	if err != nil {
		return nil, err
	}
	var record Record
	if err := json.Unmarshal(data, &record); err != nil {
		return nil, err
	}
	if bodyType == "request" {
		return record.RequestBody, nil
	}
	return record.ResponseBody, nil
}

func findObjectStore(sink Sink) auditObjectStore {
	switch value := sink.(type) {
	case *fallbackSink:
		if remote, ok := value.primary.(*remoteSink); ok && remote != nil {
			return remote.objects
		}
	case *remoteSink:
		return value.objects
	}
	return nil
}

func nullableViewInt(value sql.NullInt64) *int64 {
	if !value.Valid {
		return nil
	}
	return &value.Int64
}
func parseBoundedInt(value string, fallback, maximum int) int {
	parsed, err := strconv.Atoi(value)
	if err != nil || parsed < 0 {
		return fallback
	}
	if parsed > maximum {
		return maximum
	}
	return parsed
}
func requestUserID(c *gin.Context) any {
	if c == nil || c.Request == nil {
		return nil
	}
	if value, ok := c.Request.Context().Value(ctxkey.UserID).(int64); ok && value != 0 {
		return value
	}
	return nil
}
