package plus

import (
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/util/urlvalidator"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/plus/mihomo"
	"github.com/Wei-Shaw/sub2api/internal/plus/mihomo/subscription"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

// AdminHandler exposes plus-owned mihomo management endpoints. It is attached
// to the upstream admin router through one thin handler field and does not
// modify upstream domain services.
type AdminHandler struct {
	store        *subscription.Store
	encryptor    service.SecretEncryptor
	fetcher      *subscription.Fetcher
	measurements *mihomo.MeasurementStore
	runtime      mihomo.NodeProxyResolver
}

func NewAdminHandler(db *sql.DB, encryptor service.SecretEncryptor, prober service.ProxyExitInfoProber, runtime *mihomo.RuntimeAdapter) (*AdminHandler, error) {
	if db == nil {
		return nil, errors.New("nil plus database")
	}
	if encryptor == nil {
		return nil, errors.New("nil plus secret encryptor")
	}
	if prober == nil {
		return nil, errors.New("nil plus proxy prober")
	}
	store, err := subscription.NewStore(db)
	if err != nil {
		return nil, err
	}
	fetcher, err := subscription.NewFetcher()
	if err != nil {
		return nil, err
	}
	measurements, err := mihomo.NewMeasurementStore(db, prober, runtime)
	if err != nil {
		return nil, err
	}
	return &AdminHandler{store: store, encryptor: encryptor, fetcher: fetcher, measurements: measurements, runtime: runtime}, nil
}

// ProvideRuntimeAdapter wires one plus-owned mihomo adapter into the admin
// handler. The adapter only talks to loopback mihomo and never exposes its
// controller credentials to HTTP responses.
func ProvideRuntimeAdapter(db *sql.DB, cfg *config.Config) *mihomo.RuntimeAdapter {
	if cfg == nil {
		return mihomo.NewRuntimeAdapter(db, config.PlusMihomoConfig{})
	}
	return mihomo.NewRuntimeAdapter(db, cfg.Plus.Mihomo)
}

type sourceResponse struct {
	ID            int64      `json:"id"`
	Name          string     `json:"name"`
	URLConfigured bool       `json:"url_configured"`
	URLMasked     string     `json:"url_masked"`
	IsEnabled     bool       `json:"is_enabled"`
	IsActive      bool       `json:"is_active"`
	LastFetchedAt *time.Time `json:"last_fetched_at,omitempty"`
	LastStatus    string     `json:"last_status"`
	LastError     string     `json:"last_error,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
}

type createSourceRequest struct {
	Name string `json:"name" binding:"required,max=100"`
	URL  string `json:"url" binding:"required"`
}

type sourceIDRequest struct {
	SourceID int64 `json:"source_id" binding:"required,gt=0"`
}

func (h *AdminHandler) ListSources(c *gin.Context) {
	sources, err := h.store.ListSources(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	out := make([]sourceResponse, 0, len(sources))
	for _, source := range sources {
		out = append(out, mapSource(source))
	}
	response.Success(c, out)
}

func (h *AdminHandler) CreateSource(c *gin.Context) {
	var req createSourceRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "invalid subscription source request")
		return
	}
	name := strings.TrimSpace(req.Name)
	rawURL := strings.TrimSpace(req.URL)
	if name == "" || rawURL == "" {
		response.BadRequest(c, "name and url are required")
		return
	}
	validated, err := validateSubscriptionURL(rawURL)
	if err != nil {
		response.BadRequest(c, "invalid subscription URL")
		return
	}
	ciphertext, err := h.encryptor.Encrypt(validated)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	id, err := h.store.CreateSource(c.Request.Context(), name, ciphertext)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, gin.H{"id": id})
}

func (h *AdminHandler) RevealSource(c *gin.Context) {
	id, ok := parseID(c)
	if !ok {
		return
	}
	source, err := h.store.GetSource(c.Request.Context(), id)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	url, err := h.encryptor.Decrypt(source.SubscriptionURLCiphertext)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, gin.H{"id": id, "url": url})
}

func (h *AdminHandler) ActivateSource(c *gin.Context) {
	id, ok := parseID(c)
	if !ok {
		return
	}
	if err := h.store.SetActiveSource(c.Request.Context(), id); err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, gin.H{"id": id, "is_active": true})
}

func (h *AdminHandler) RefreshSource(c *gin.Context) {
	id, ok := parseID(c)
	if !ok {
		return
	}
	source, err := h.store.GetSource(c.Request.Context(), id)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	rawURL, err := h.encryptor.Decrypt(source.SubscriptionURLCiphertext)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	fetched, err := h.fetcher.Fetch(c.Request.Context(), rawURL)
	if err != nil {
		_ = h.store.UpdateFetchFailure(c.Request.Context(), id, "fetch_failed", err)
		response.ErrorFrom(c, err)
		return
	}
	document, err := subscription.Parse(fetched.Payload, fetched.ContentType)
	if err != nil {
		_ = h.store.UpdateFetchFailure(c.Request.Context(), id, "parse_failed", err)
		response.ErrorFrom(c, err)
		return
	}
	snapshotID, err := h.store.SaveSnapshot(c.Request.Context(), subscription.SnapshotInput{
		SourceID:      id,
		ContentType:   fetched.ContentType,
		Document:      document,
		PayloadSHA256: fetched.SHA256,
		FetchedAt:     time.Now().UTC(),
	})
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, gin.H{"snapshot_id": snapshotID, "format": document.Format, "node_count": len(document.Nodes), "rule_count": len(document.Rules)})
}

func (h *AdminHandler) ListSnapshots(c *gin.Context) {
	id, ok := parseID(c)
	if !ok {
		return
	}
	items, err := h.store.ListSnapshots(c.Request.Context(), id)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, items)
}

func (h *AdminHandler) ListNodes(c *gin.Context) {
	id, ok := parseID(c)
	if !ok {
		return
	}
	items, err := h.store.ListNodes(c.Request.Context(), id)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, items)
}

func (h *AdminHandler) ListRules(c *gin.Context) {
	id, ok := parseID(c)
	if !ok {
		return
	}
	items, err := h.store.ListRules(c.Request.Context(), id)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, items)
}

func (h *AdminHandler) MeasureNode(c *gin.Context) {
	id, ok := parseID(c)
	if !ok {
		return
	}
	item, err := h.measurements.MeasureNode(c.Request.Context(), id)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, item)
}

func (h *AdminHandler) ListMeasurements(c *gin.Context) {
	items, err := h.measurements.ListLatest(c.Request.Context(), c.Query("country_code"))
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, items)
}

type runtimeRule struct {
	ID          int64     `json:"id"`
	Name        string    `json:"name"`
	Provider    string    `json:"provider"`
	MatchType   string    `json:"match_type"`
	Pattern     string    `json:"pattern"`
	TargetGroup string    `json:"target_group"`
	Enabled     bool      `json:"enabled"`
	Priority    int       `json:"priority"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

type createRuntimeRuleRequest struct {
	Name        string `json:"name" binding:"required,max=100"`
	Provider    string `json:"provider" binding:"required,max=32"`
	MatchType   string `json:"match_type" binding:"omitempty,max=32"`
	Pattern     string `json:"pattern" binding:"required"`
	TargetGroup string `json:"target_group" binding:"omitempty,max=64"`
	Priority    int    `json:"priority" binding:"omitempty,min=0,max=100000"`
}

func (h *AdminHandler) GenerateRuntimeConfig(c *gin.Context) {
	config, err := mihomo.GenerateRuntimeConfig(c.Request.Context(), h.storeDB())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, mihomo.RedactRuntimeConfig(config))
}

func (h *AdminHandler) PublishRuntimeConfig(c *gin.Context) {
	runtime, ok := h.runtime.(*mihomo.RuntimeAdapter)
	if !ok || runtime == nil {
		response.ErrorWithDetails(c, http.StatusServiceUnavailable, "mihomo runtime adapter is unavailable", "PLUS_MIHOMO_RUNTIME_UNAVAILABLE", nil)
		return
	}
	if err := runtime.PublishLatest(c.Request.Context()); err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, gin.H{"published": true})
}

func (h *AdminHandler) GetRuntimeConfig(c *gin.Context) {
	config, err := mihomo.GetLatestRuntimeConfig(c.Request.Context(), h.storeDB())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, mihomo.RedactRuntimeConfig(config))
}

func (h *AdminHandler) ListAccountRoutes(c *gin.Context) {
	items, err := mihomo.ListAccountRoutes(c.Request.Context(), h.storeDB())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, items)
}

type accountRouteRequest struct {
	AccountID int64  `json:"account_id" binding:"required,gt=0"`
	NodeID    int64  `json:"node_id" binding:"required,gt=0"`
	Enabled   bool   `json:"enabled"`
	Notes     string `json:"notes" binding:"max=1000"`
}

func (h *AdminHandler) SetAccountRoute(c *gin.Context) {
	var req accountRouteRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "invalid account route request")
		return
	}
	if err := mihomo.SetAccountRoute(c.Request.Context(), h.storeDB(), req.AccountID, req.NodeID, req.Enabled, strings.TrimSpace(req.Notes)); err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, gin.H{"account_id": req.AccountID, "node_id": req.NodeID, "enabled": req.Enabled})
}

func (h *AdminHandler) ListRuntimeRules(c *gin.Context) {
	rows, err := h.storeDB().QueryContext(c.Request.Context(), `
		SELECT id, name, provider, match_type, pattern, target_group, enabled, priority, created_at, updated_at
		FROM plus_mihomo_runtime_rules ORDER BY priority ASC, id ASC
	`)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	defer rows.Close()
	items := make([]runtimeRule, 0)
	for rows.Next() {
		var item runtimeRule
		if err := rows.Scan(&item.ID, &item.Name, &item.Provider, &item.MatchType, &item.Pattern, &item.TargetGroup, &item.Enabled, &item.Priority, &item.CreatedAt, &item.UpdatedAt); err != nil {
			response.ErrorFrom(c, err)
			return
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, items)
}

func (h *AdminHandler) CreateRuntimeRule(c *gin.Context) {
	var req createRuntimeRuleRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "invalid runtime rule request")
		return
	}
	matchType := strings.TrimSpace(req.MatchType)
	if matchType == "" {
		matchType = "domain_suffix"
	}
	targetGroup := strings.TrimSpace(req.TargetGroup)
	if targetGroup == "" {
		targetGroup = "AI"
	}
	var id int64
	err := h.storeDB().QueryRowContext(c.Request.Context(), `
		INSERT INTO plus_mihomo_runtime_rules (name, provider, match_type, pattern, target_group, priority)
		VALUES ($1,$2,$3,$4,$5,$6) RETURNING id
	`, strings.TrimSpace(req.Name), strings.TrimSpace(req.Provider), matchType, strings.TrimSpace(req.Pattern), targetGroup, req.Priority).Scan(&id)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, gin.H{"id": id})
}

func (h *AdminHandler) storeDB() *sql.DB { return h.storeDatabase() }

func (h *AdminHandler) storeDatabase() *sql.DB {
	// The subscription store owns the same pool. This method keeps the handler
	// independent from the upstream repository layer while allowing rule CRUD.
	return h.store.DB()
}

func mapSource(source subscription.Source) sourceResponse {
	return sourceResponse{
		ID:            source.ID,
		Name:          source.Name,
		URLConfigured: source.SubscriptionURLCiphertext != "",
		URLMasked:     "configured",
		IsEnabled:     source.IsEnabled,
		IsActive:      source.IsActive,
		LastFetchedAt: source.LastFetchedAt,
		LastStatus:    source.LastStatus,
		LastError:     source.LastError,
		CreatedAt:     source.CreatedAt,
		UpdatedAt:     source.UpdatedAt,
	}
}

func parseID(c *gin.Context) (int64, bool) {
	id, err := strconv.ParseInt(strings.TrimSpace(c.Param("id")), 10, 64)
	if err != nil || id <= 0 {
		response.ErrorWithDetails(c, http.StatusBadRequest, "invalid id", "INVALID_ID", nil)
		return 0, false
	}
	return id, true
}

func validateSubscriptionURL(raw string) (string, error) {
	value := strings.TrimSpace(raw)
	if value == "" || len(value) > 4096 {
		return "", errors.New("invalid URL")
	}
	validated, err := urlvalidator.ValidateHTTPURL(value, false, urlvalidator.ValidationOptions{AllowPrivate: false})
	if err != nil {
		return "", err
	}
	return validated, nil
}
