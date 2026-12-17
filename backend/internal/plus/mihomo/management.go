package mihomo

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/spf13/viper"

	"github.com/Wei-Shaw/sub2api/internal/pkg/httpclient"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

type Measurement struct {
	ID                int64          `json:"id"`
	NodeID            int64          `json:"node_id"`
	SnapshotID        int64          `json:"snapshot_id"`
	MeasuredAt        time.Time      `json:"measured_at"`
	Status            string         `json:"status"`
	LatencyMs         *int64         `json:"latency_ms,omitempty"`
	ExitIP            string         `json:"exit_ip,omitempty"`
	Country           string         `json:"country,omitempty"`
	CountryCode       string         `json:"country_code,omitempty"`
	Region            string         `json:"region,omitempty"`
	City              string         `json:"city,omitempty"`
	IPQualityScore    *int           `json:"ip_quality_score,omitempty"`
	ProxyQualityScore *int           `json:"proxy_quality_score,omitempty"`
	QualityGrade      string         `json:"quality_grade,omitempty"`
	ErrorMessage      string         `json:"error_message,omitempty"`
	Details           map[string]any `json:"details,omitempty"`
}

// NodeProxyResolver turns a plus node into a local or direct proxy URL.
// The runtime adapter owns mihomo process/controller details.
type NodeProxyResolver interface {
	ResolveNodeProxy(ctx context.Context, nodeID int64) (string, error)
}

type MeasurementStore struct {
	db       *sql.DB
	prober   service.ProxyExitInfoProber
	resolver NodeProxyResolver
}

const measurementRetention = 90 * 24 * time.Hour

// NewMeasurementStore keeps the resolver optional for isolated tests and
// direct HTTP/SOCKS deployments. Production wiring passes the shared runtime
// adapter so non-HTTP subscription protocols are measured through mihomo.
func NewMeasurementStore(db *sql.DB, prober service.ProxyExitInfoProber, resolvers ...NodeProxyResolver) (*MeasurementStore, error) {
	if db == nil || prober == nil {
		return nil, errors.New("measurement store requires database and proxy prober")
	}
	var resolver NodeProxyResolver
	if len(resolvers) > 0 {
		resolver = resolvers[0]
	}
	return &MeasurementStore{db: db, prober: prober, resolver: resolver}, nil
}

func (s *MeasurementStore) MeasureNode(ctx context.Context, nodeID int64) (Measurement, error) {
	var snapshotID int64
	var rawConfig []byte
	var rawURI string
	if err := s.db.QueryRowContext(ctx, `
		SELECT snapshot_id, raw_config, COALESCE(raw_uri, '')
		FROM plus_mihomo_subscription_nodes WHERE id = $1
	`, nodeID).Scan(&snapshotID, &rawConfig, &rawURI); err != nil {
		return Measurement{}, fmt.Errorf("load mihomo node: %w", err)
	}
	var proxyURL string
	var err error
	if s.resolver != nil {
		proxyURL, err = s.resolver.ResolveNodeProxy(ctx, nodeID)
	} else {
		proxyURL, err = NodeProxyURL(rawURI, rawConfig)
	}
	if err != nil {
		return s.saveFailure(ctx, nodeID, snapshotID, err)
	}
	exitInfo, latency, err := s.prober.ProbeProxy(ctx, proxyURL)
	if err != nil {
		return s.saveFailureWithLatency(ctx, nodeID, snapshotID, latency, err)
	}
	var ipScore *int
	if exitInfo != nil && exitInfo.IP != "" && exitInfo.CountryCode != "" {
		// This is a data-completeness score, not a reputation score. Do not
		// present it as IP quality until a real reputation provider is wired.
		score := 100
		ipScore = &score
	}
	proxyScore, qualityDetails := probeAIQuality(ctx, proxyURL)
	if latency > 1500 && proxyScore > 70 {
		proxyScore = 70
	}
	if latency > 4000 && proxyScore > 40 {
		proxyScore = 40
	}
	grade := "A"
	if proxyScore < 80 {
		grade = "B"
	}
	if proxyScore < 50 {
		grade = "C"
	}
	result, saveErr := s.saveSuccess(ctx, nodeID, snapshotID, latency, exitInfo, ipScore, proxyScore, grade, qualityDetails)
	if saveErr == nil {
		_ = s.pruneMeasurements(ctx, nodeID)
	}
	return result, saveErr
}

func (s *MeasurementStore) ListLatest(ctx context.Context, countryCode string) ([]Measurement, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT m.id, m.node_id, m.snapshot_id, m.measured_at, m.status,
		       m.latency_ms, COALESCE(m.exit_ip, ''), COALESCE(m.country, ''),
		       COALESCE(m.country_code, ''), COALESCE(m.region, ''), COALESCE(m.city, ''),
		       m.ip_quality_score, m.proxy_quality_score, COALESCE(m.quality_grade, ''),
		       COALESCE(m.error_message, ''), m.details
		FROM plus_mihomo_node_measurements m
		JOIN (SELECT DISTINCT ON (node_id) id FROM plus_mihomo_node_measurements ORDER BY node_id, measured_at DESC, id DESC) latest
		  ON latest.id = m.id
		WHERE ($1 = '' OR m.country_code = $1)
		ORDER BY m.measured_at DESC, m.node_id ASC
	`, strings.ToUpper(strings.TrimSpace(countryCode)))
	if err != nil {
		return nil, fmt.Errorf("list latest node measurements: %w", err)
	}
	defer rows.Close()
	var result []Measurement
	for rows.Next() {
		var item Measurement
		var details []byte
		if err := rows.Scan(&item.ID, &item.NodeID, &item.SnapshotID, &item.MeasuredAt, &item.Status,
			&item.LatencyMs, &item.ExitIP, &item.Country, &item.CountryCode, &item.Region, &item.City,
			&item.IPQualityScore, &item.ProxyQualityScore, &item.QualityGrade, &item.ErrorMessage, &details); err != nil {
			return nil, fmt.Errorf("scan node measurement: %w", err)
		}
		_ = json.Unmarshal(details, &item.Details)
		result = append(result, item)
	}
	return result, rows.Err()
}

func (s *MeasurementStore) pruneMeasurements(ctx context.Context, nodeID int64) error {
	_, err := s.db.ExecContext(ctx, `
		DELETE FROM plus_mihomo_node_measurements
		WHERE node_id = $1 AND measured_at < NOW() - $2::interval
	`, nodeID, fmt.Sprintf("%d seconds", int(measurementRetention.Seconds())))
	return err
}

func probeAIQuality(ctx context.Context, proxyURL string) (int, map[string]any) {
	client, err := httpclient.GetClient(httpclient.Options{ProxyURL: proxyURL, Timeout: 12 * time.Second, ResponseHeaderTimeout: 8 * time.Second, ValidateResolvedIP: true})
	if err != nil {
		return 0, map[string]any{"client_error": "proxy client unavailable"}
	}
	targets := []struct {
		name, url string
		accepted  map[int]bool
	}{
		{"openai", "https://api.openai.com/v1/models", map[int]bool{401: true}},
		{"gemini", "https://generativelanguage.googleapis.com/$discovery/rest?version=v1beta", map[int]bool{200: true}},
		{"grok", "https://api.x.ai/v1/models", map[int]bool{401: true}},
	}
	results := make(map[string]any, len(targets))
	passed := 0
	for _, target := range targets {
		request, requestErr := http.NewRequestWithContext(ctx, http.MethodGet, target.url, nil)
		if requestErr != nil {
			results[target.name] = "request_error"
			continue
		}
		request.Header.Set("User-Agent", "sub2api-plus-mihomo-probe/1")
		started := time.Now()
		resp, requestErr := client.Do(request)
		if requestErr != nil {
			results[target.name] = "failed"
			continue
		}
		_, _ = io.CopyN(io.Discard, resp.Body, 8192)
		_ = resp.Body.Close()
		accepted := target.accepted[resp.StatusCode]
		if accepted {
			passed++
		}
		results[target.name] = map[string]any{"status": resp.StatusCode, "accepted": accepted, "latency_ms": time.Since(started).Milliseconds()}
	}
	return passed * 100 / len(targets), results
}

func NodeProxyURL(rawURI string, rawConfig []byte) (string, error) {
	if strings.TrimSpace(rawURI) != "" {
		u, err := url.Parse(strings.TrimSpace(rawURI))
		if err == nil && isDirectProxyScheme(strings.ToLower(u.Scheme)) && u.Host != "" {
			u.Fragment = ""
			return u.String(), nil
		}
	}
	var config map[string]any
	if err := json.Unmarshal(rawConfig, &config); err != nil {
		return "", errors.New("node raw configuration is invalid")
	}
	typeValue, _ := config["type"].(string)
	typeValue = strings.ToLower(strings.TrimSpace(typeValue))
	if !isDirectProxyScheme(typeValue) {
		return "", fmt.Errorf("node protocol %q requires mihomo runtime adapter", typeValue)
	}
	server, _ := config["server"].(string)
	port := intValue(config["port"])
	if server == "" || port <= 0 || port > 65535 {
		return "", errors.New("node does not contain a usable server and port")
	}
	u := &url.URL{Scheme: typeValue, Host: server + ":" + strconv.Itoa(port)}
	username, _ := config["username"].(string)
	password, _ := config["password"].(string)
	if username != "" {
		u.User = url.UserPassword(username, password)
	}
	return u.String(), nil
}

func isDirectProxyScheme(value string) bool {
	return value == "http" || value == "https" || value == "socks5" || value == "socks5h"
}

func intValue(value any) int {
	switch item := value.(type) {
	case int:
		return item
	case int64:
		return int(item)
	case float64:
		return int(item)
	case json.Number:
		parsed, _ := item.Int64()
		return int(parsed)
	default:
		return 0
	}
}

func (s *MeasurementStore) saveSuccess(ctx context.Context, nodeID, snapshotID, latency int64, info *service.ProxyExitInfo, ipScore *int, proxyScore int, grade string, qualityDetails map[string]any) (Measurement, error) {
	var result Measurement
	if qualityDetails == nil {
		qualityDetails = map[string]any{}
	}
	qualityDetails["probe"] = "shared_proxy_exit_info_prober"
	if info == nil {
		info = &service.ProxyExitInfo{}
	}
	details, _ := json.Marshal(qualityDetails)
	err := s.db.QueryRowContext(ctx, `
		INSERT INTO plus_mihomo_node_measurements
		(node_id, snapshot_id, status, latency_ms, exit_ip, country, country_code, region, city,
		 ip_quality_score, proxy_quality_score, quality_grade, details)
		VALUES ($1,$2,'succeeded',$3,$4,$5,$6,$7,$8,$9,$10,$11,$12::jsonb)
		RETURNING id, measured_at
	`, nodeID, snapshotID, latency, info.IP, info.Country, strings.ToUpper(info.CountryCode), info.Region, info.City, ipScore, proxyScore, grade, string(details)).Scan(&result.ID, &result.MeasuredAt)
	if err != nil {
		return Measurement{}, fmt.Errorf("save node measurement: %w", err)
	}
	result.NodeID, result.SnapshotID, result.Status, result.LatencyMs = nodeID, snapshotID, "succeeded", &latency
	result.ExitIP, result.Country, result.CountryCode, result.Region, result.City = info.IP, info.Country, strings.ToUpper(info.CountryCode), info.Region, info.City
	result.IPQualityScore, result.ProxyQualityScore, result.QualityGrade = ipScore, &proxyScore, grade
	result.Details = qualityDetails
	return result, nil
}

func (s *MeasurementStore) saveFailure(ctx context.Context, nodeID, snapshotID int64, err error) (Measurement, error) {
	return s.saveFailureWithLatency(ctx, nodeID, snapshotID, 0, err)
}

func (s *MeasurementStore) saveFailureWithLatency(ctx context.Context, nodeID, snapshotID, latency int64, cause error) (Measurement, error) {
	message := cause.Error()
	var result Measurement
	if err := s.db.QueryRowContext(ctx, `
		INSERT INTO plus_mihomo_node_measurements (node_id, snapshot_id, status, latency_ms, error_message)
		VALUES ($1,$2,'failed',NULLIF($3,0),$4) RETURNING id, measured_at
	`, nodeID, snapshotID, latency, message).Scan(&result.ID, &result.MeasuredAt); err != nil {
		return result, fmt.Errorf("save node measurement failure: %w", err)
	}
	result.NodeID, result.SnapshotID, result.Status, result.ErrorMessage = nodeID, snapshotID, "failed", message
	if latency > 0 {
		result.LatencyMs = &latency
	}
	return result, nil
}

// BatchMeasure runs bounded concurrent measurement and returns cached rows.
func (s *MeasurementStore) BatchMeasure(ctx context.Context, nodeIDs []int64, concurrency int) []Measurement {
	if concurrency <= 0 {
		concurrency = 4
	}
	sem := make(chan struct{}, concurrency)
	result := make([]Measurement, len(nodeIDs))
	var wg sync.WaitGroup
	for index, nodeID := range nodeIDs {
		wg.Add(1)
		go func(index int, nodeID int64) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-sem }()
			item, err := s.MeasureNode(ctx, nodeID)
			if err != nil {
				return
			}
			result[index] = item
		}(index, nodeID)
	}
	wg.Wait()
	return result
}

type RuntimeConfig struct {
	ID        int64          `json:"id"`
	SourceID  *int64         `json:"source_id,omitempty"`
	Version   int64          `json:"version"`
	Config    map[string]any `json:"config"`
	Status    string         `json:"status"`
	CreatedAt time.Time      `json:"created_at"`
}

func GenerateRuntimeConfig(ctx context.Context, db *sql.DB) (RuntimeConfig, error) {
	return GenerateRuntimeConfigWithEncryptor(ctx, db, nil)
}

// GenerateRuntimeConfigWithEncryptor keeps the runtime boundary ready for
// encrypted node credentials. Existing snapshots remain readable while the
// storage migration is rolled out; the encryptor is intentionally optional.
func GenerateRuntimeConfigWithEncryptor(ctx context.Context, db *sql.DB, encryptor service.SecretEncryptor) (RuntimeConfig, error) {
	if db == nil {
		return RuntimeConfig{}, errors.New("nil plus database")
	}
	var sourceID, snapshotID int64
	err := db.QueryRowContext(ctx, `
		SELECT s.id, snap.id
		FROM plus_mihomo_subscription_sources s
		JOIN LATERAL (
			SELECT id FROM plus_mihomo_subscription_snapshots
			WHERE source_id = s.id AND status = 'succeeded'
			ORDER BY fetched_at DESC, id DESC LIMIT 1
		) snap ON TRUE
		WHERE s.is_active = TRUE
		LIMIT 1
	`).Scan(&sourceID, &snapshotID)
	if err != nil {
		return RuntimeConfig{}, fmt.Errorf("load active mihomo source: %w", err)
	}

	rows, err := db.QueryContext(ctx, `
		SELECT id, name, node_type, raw_config, COALESCE(raw_uri, '')
		FROM plus_mihomo_subscription_nodes WHERE snapshot_id = $1 ORDER BY ordinal ASC
	`, snapshotID)
	if err != nil {
		return RuntimeConfig{}, fmt.Errorf("load runtime nodes: %w", err)
	}
	defer rows.Close()
	proxies := make([]any, 0)
	nodeListeners := make([]any, 0)
	listenerPorts := make(map[int64]struct{})
	proxyNamesByNode := make(map[int64]string)
	usedProxyNames := make(map[string]struct{})
	for rows.Next() {
		var nodeID int64
		var name, nodeType, rawURI string
		var rawConfig []byte
		if err := rows.Scan(&nodeID, &name, &nodeType, &rawConfig, &rawURI); err != nil {
			return RuntimeConfig{}, fmt.Errorf("scan runtime node: %w", err)
		}
		if err := decryptNodePayload(encryptor, &rawConfig, &rawURI); err != nil {
			return RuntimeConfig{}, fmt.Errorf("decrypt runtime node %q: %w", name, err)
		}
		proxy, err := runtimeProxyConfigForRuntime(name, nodeType, rawConfig, rawURI)
		if err != nil {
			return RuntimeConfig{}, fmt.Errorf("convert mihomo node %q: %w", name, err)
		}
		proxyName := strings.TrimSpace(fmt.Sprint(proxy["name"]))
		if proxyName == "" {
			proxyName = fmt.Sprintf("plus-node-%d", nodeID)
		}
		if _, exists := usedProxyNames[proxyName]; exists {
			proxyName = fmt.Sprintf("%s-%d", proxyName, nodeID)
		}
		if _, exists := usedProxyNames[proxyName]; exists {
			return RuntimeConfig{}, fmt.Errorf("mihomo node proxy name collision at %q", proxyName)
		}
		proxy["name"] = proxyName
		usedProxyNames[proxyName] = struct{}{}
		proxyNamesByNode[nodeID] = proxyName
		proxies = append(proxies, proxy)
		base := viper.GetInt("plus.mihomo.listener_port_base")
		if base <= 0 || base > 60000 {
			base = 18080
		}
		host := strings.TrimSpace(viper.GetString("plus.mihomo.listener_host"))
		if host == "" {
			host = "127.0.0.1"
		}
		listenerPort := base + 5000 + int(nodeID%1000)
		if _, exists := listenerPorts[int64(listenerPort)]; exists {
			return RuntimeConfig{}, fmt.Errorf("mihomo node listener port collision at %d", listenerPort)
		}
		listenerPorts[int64(listenerPort)] = struct{}{}
		nodeListeners = append(nodeListeners, map[string]any{
			"name":   fmt.Sprintf("plus-node-listener-%d", nodeID),
			"type":   "mixed",
			"port":   listenerPort,
			"listen": host,
			"proxy":  proxyNamesByNode[nodeID],
		})
	}
	if err := rows.Err(); err != nil {
		return RuntimeConfig{}, fmt.Errorf("iterate runtime nodes: %w", err)
	}

	ruleRows, err := db.QueryContext(ctx, `
		SELECT match_type, pattern, target_group FROM plus_mihomo_runtime_rules
		WHERE enabled = TRUE ORDER BY priority ASC, id ASC
	`)
	if err != nil {
		return RuntimeConfig{}, fmt.Errorf("load runtime rules: %w", err)
	}
	defer ruleRows.Close()
	rules := make([]any, 0)
	for ruleRows.Next() {
		var matchType, pattern, target string
		if err := ruleRows.Scan(&matchType, &pattern, &target); err != nil {
			return RuntimeConfig{}, fmt.Errorf("scan runtime rule: %w", err)
		}
		ruleType, err := mihomoRuleType(matchType)
		if err != nil {
			return RuntimeConfig{}, err
		}
		rules = append(rules, fmt.Sprintf("%s,%s,%s", ruleType, pattern, target))
	}
	if err := ruleRows.Err(); err != nil {
		return RuntimeConfig{}, fmt.Errorf("iterate runtime rules: %w", err)
	}

	proxyNames := make([]string, 0, len(proxies))
	for _, raw := range proxies {
		if item, ok := raw.(map[string]any); ok {
			if name, ok := item["name"].(string); ok && name != "" {
				proxyNames = append(proxyNames, name)
			}
		}
	}
	listeners := nodeListeners
	mixedPort := viper.GetInt("plus.mihomo.mixed_port")
	if mixedPort <= 0 || mixedPort > 65535 {
		mixedPort = 7891
	}
	config := map[string]any{
		"mixed-port": mixedPort,
		"allow-lan":  false,
		"mode":       "rule",
		"log-level":  "info",
		"proxies":    proxies,
		"proxy-groups": []any{map[string]any{
			"name":    "AI",
			"type":    "select",
			"proxies": proxyNames,
		}},
		"listeners": listeners,
		"rules":     rules,
	}
	configJSON, err := json.Marshal(config)
	if err != nil {
		return RuntimeConfig{}, fmt.Errorf("marshal runtime config: %w", err)
	}
	var version int64
	if err := db.QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) + 1 FROM plus_mihomo_runtime_configs`).Scan(&version); err != nil {
		return RuntimeConfig{}, fmt.Errorf("allocate runtime config version: %w", err)
	}
	var result RuntimeConfig
	if err := db.QueryRowContext(ctx, `
		INSERT INTO plus_mihomo_runtime_configs (source_id, version, config_json, status)
		VALUES ($1,$2,$3::jsonb,'generated') RETURNING id, created_at
	`, sourceID, version, string(configJSON)).Scan(&result.ID, &result.CreatedAt); err != nil {
		return RuntimeConfig{}, fmt.Errorf("save runtime config: %w", err)
	}
	result.SourceID, result.Version, result.Config, result.Status = &sourceID, version, config, "generated"
	return result, nil
}

func mihomoRuleType(value string) (string, error) {
	value = strings.ToLower(strings.TrimSpace(value))
	known := map[string]string{
		"domain":         "DOMAIN",
		"domain_suffix":  "DOMAIN-SUFFIX",
		"domain-keyword": "DOMAIN-KEYWORD",
		"domain_keyword": "DOMAIN-KEYWORD",
		"domain_regex":   "DOMAIN-REGEX",
		"ip_cidr":        "IP-CIDR",
		"ip-cidr":        "IP-CIDR",
		"ip_cidr6":       "IP-CIDR6",
		"ip-cidr6":       "IP-CIDR6",
		"geoip":          "GEOIP",
		"src_ip_cidr":    "SRC-IP-CIDR",
		"src-ip-cidr":    "SRC-IP-CIDR",
		"src_port":       "SRC-PORT",
		"src-port":       "SRC-PORT",
		"dst_port":       "DST-PORT",
		"dst-port":       "DST-PORT",
		"process_name":   "PROCESS-NAME",
		"process-name":   "PROCESS-NAME",
		"rule_set":       "RULE-SET",
		"rule-set":       "RULE-SET",
		"match":          "MATCH",
	}
	if mapped, ok := known[value]; ok {
		return mapped, nil
	}
	upper := strings.ToUpper(value)
	if strings.Contains(upper, "-") {
		return upper, nil
	}
	return "", fmt.Errorf("unsupported mihomo rule match type %q", value)
}

func ValidateRuntimeRule(matchType, pattern, targetGroup string) error {
	if _, err := mihomoRuleType(matchType); err != nil {
		return err
	}
	if strings.TrimSpace(pattern) == "" {
		return errors.New("mihomo rule pattern is required")
	}
	if strings.TrimSpace(targetGroup) == "" {
		return errors.New("mihomo rule target group is required")
	}
	return nil
}

// RedactRuntimeConfig returns a response-safe copy. The persisted and
// published configuration keeps credentials for mihomo, while admin reads
// expose only topology and routing metadata.
func RedactRuntimeConfig(config RuntimeConfig) RuntimeConfig {
	if config.Config == nil {
		return config
	}
	if redacted, ok := redactRuntimeValue(config.Config).(map[string]any); ok {
		config.Config = redacted
	}
	return config
}

func redactRuntimeValue(value any) any {
	switch item := value.(type) {
	case map[string]any:
		result := make(map[string]any, len(item))
		for key, child := range item {
			switch strings.ToLower(key) {
			case "password", "uuid", "username", "private-key", "client-id", "client-secret", "token":
				result[key] = "[redacted]"
			default:
				result[key] = redactRuntimeValue(child)
			}
		}
		return result
	case []any:
		result := make([]any, len(item))
		for index, child := range item {
			result[index] = redactRuntimeValue(child)
		}
		return result
	default:
		return value
	}
}

func GetLatestRuntimeConfig(ctx context.Context, db *sql.DB) (RuntimeConfig, error) {
	var result RuntimeConfig
	var sourceID sql.NullInt64
	var configJSON []byte
	err := db.QueryRowContext(ctx, `
		SELECT id, source_id, version, config_json, status, created_at
		FROM plus_mihomo_runtime_configs ORDER BY version DESC, id DESC LIMIT 1
	`).Scan(&result.ID, &sourceID, &result.Version, &configJSON, &result.Status, &result.CreatedAt)
	if err != nil {
		return RuntimeConfig{}, fmt.Errorf("get latest runtime config: %w", err)
	}
	if sourceID.Valid {
		value := sourceID.Int64
		result.SourceID = &value
	}
	if err := json.Unmarshal(configJSON, &result.Config); err != nil {
		return RuntimeConfig{}, fmt.Errorf("decode runtime config: %w", err)
	}
	return result, nil
}

func runtimeProxyConfig(name, nodeType string, rawConfig []byte, rawURI string) (map[string]any, error) {
	var config map[string]any
	if len(rawConfig) > 0 && string(rawConfig) != "{}" {
		if err := json.Unmarshal(rawConfig, &config); err == nil && len(config) > 0 {
			config["name"] = name
			return config, nil
		}
	}
	u, err := url.Parse(rawURI)
	if err != nil || u.Hostname() == "" {
		return nil, errors.New("invalid node URI")
	}
	if !isDirectProxyScheme(strings.ToLower(u.Scheme)) {
		return nil, errors.New("node requires mihomo adapter")
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil || port <= 0 {
		return nil, errors.New("node URI has invalid port")
	}
	result := map[string]any{"name": name, "type": strings.ToLower(u.Scheme), "server": u.Hostname(), "port": port}
	if u.User != nil {
		result["username"] = u.User.Username()
		if password, ok := u.User.Password(); ok {
			result["password"] = password
		}
	}
	if nodeType != "" {
		result["type"] = strings.ToLower(nodeType)
	}
	return result, nil
}

type AccountRoute struct {
	AccountID   int64     `json:"account_id"`
	AccountName string    `json:"account_name"`
	Platform    string    `json:"platform"`
	AccountType string    `json:"account_type"`
	NodeID      int64     `json:"node_id"`
	NodeName    string    `json:"node_name"`
	Enabled     bool      `json:"enabled"`
	Notes       string    `json:"notes"`
	UpdatedAt   time.Time `json:"updated_at"`
}

func ListAccountRoutes(ctx context.Context, db *sql.DB) ([]AccountRoute, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT r.account_id, COALESCE(a.name, ''), COALESCE(a.platform, ''), COALESCE(a.type, ''),
		       r.node_id, COALESCE(n.name, ''), r.enabled, r.notes, r.updated_at
		FROM plus_mihomo_account_routes r
		LEFT JOIN accounts a ON a.id = r.account_id
		JOIN plus_mihomo_subscription_nodes n ON n.id = r.node_id
		ORDER BY r.account_id ASC
	`)
	if err != nil {
		return nil, fmt.Errorf("list account routes: %w", err)
	}
	defer rows.Close()
	result := make([]AccountRoute, 0)
	for rows.Next() {
		var item AccountRoute
		if err := rows.Scan(&item.AccountID, &item.AccountName, &item.Platform, &item.AccountType, &item.NodeID, &item.NodeName, &item.Enabled, &item.Notes, &item.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan account route: %w", err)
		}
		result = append(result, item)
	}
	return result, rows.Err()
}

func SetAccountRoute(ctx context.Context, db *sql.DB, resolver NodeProxyResolver, accountID, nodeID int64, enabled bool, notes string) error {
	if accountID <= 0 || nodeID <= 0 {
		return errors.New("account ID and node ID are required")
	}
	var accountExists bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM accounts WHERE id = $1 AND deleted_at IS NULL)`, accountID).Scan(&accountExists); err != nil {
		return err
	}
	if !accountExists {
		return fmt.Errorf("account %d not found", accountID)
	}
	var nodeExists bool
	if err := db.QueryRowContext(ctx, `
		SELECT EXISTS(
			SELECT 1
			FROM plus_mihomo_subscription_nodes n
			JOIN plus_mihomo_subscription_snapshots snap ON snap.id = n.snapshot_id
			JOIN plus_mihomo_subscription_sources src ON src.id = snap.source_id
			WHERE n.id = $1 AND src.is_active = TRUE AND snap.status = 'succeeded'
			  AND snap.id = (
				SELECT snap2.id
				FROM plus_mihomo_subscription_snapshots snap2
				WHERE snap2.source_id = snap.source_id AND snap2.status = 'succeeded'
				ORDER BY snap2.fetched_at DESC, snap2.id DESC LIMIT 1
			  )
		)
	`, nodeID).Scan(&nodeExists); err != nil {
		return err
	}
	if !nodeExists {
		return fmt.Errorf("mihomo node %d is not in the latest active snapshot", nodeID)
	}
	var runtimeProxyID any
	if enabled {
		if resolver == nil {
			return errors.New("mihomo runtime resolver is not configured")
		}
		proxyURL, err := resolver.ResolveNodeProxy(ctx, nodeID)
		if err != nil {
			return fmt.Errorf("resolve mihomo node route: %w", err)
		}
		proxy, err := proxyFromRuntimeURL(proxyURL)
		if err != nil {
			return fmt.Errorf("invalid mihomo node route proxy: %w", err)
		}
		id, err := ensureRuntimeProxyRecord(ctx, db, nodeID, proxy)
		if err != nil {
			return fmt.Errorf("register mihomo route proxy: %w", err)
		}
		runtimeProxyID = id
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin account route update: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var currentProxyID, storedOriginalProxyID, storedRuntimeProxyID sql.NullInt64
	if err := tx.QueryRowContext(ctx, `
		SELECT proxy_id FROM accounts WHERE id = $1 AND deleted_at IS NULL FOR UPDATE
	`, accountID).Scan(&currentProxyID); err != nil {
		return fmt.Errorf("lock account route target: %w", err)
	}
	if err := tx.QueryRowContext(ctx, `SELECT original_proxy_id, runtime_proxy_id FROM plus_mihomo_account_routes WHERE account_id = $1`, accountID).Scan(&storedOriginalProxyID, &storedRuntimeProxyID); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("load existing account route: %w", err)
	}
	if !enabled && storedRuntimeProxyID.Valid {
		runtimeProxyID = storedRuntimeProxyID.Int64
	}
	originalProxyID := currentProxyID
	if storedOriginalProxyID.Valid {
		originalProxyID = storedOriginalProxyID
	} else if storedRuntimeProxyID.Valid && currentProxyID.Valid && storedRuntimeProxyID.Int64 == currentProxyID.Int64 {
		originalProxyID = sql.NullInt64{}
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO plus_mihomo_account_routes (account_id, node_id, enabled, notes, original_proxy_id, runtime_proxy_id, updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,NOW())
		ON CONFLICT (account_id) DO UPDATE SET node_id=EXCLUDED.node_id, enabled=EXCLUDED.enabled, notes=EXCLUDED.notes,
			original_proxy_id=COALESCE(plus_mihomo_account_routes.original_proxy_id, EXCLUDED.original_proxy_id),
			runtime_proxy_id=EXCLUDED.runtime_proxy_id, updated_at=NOW()
	`, accountID, nodeID, enabled, notes, nullableProxyID(originalProxyID), runtimeProxyID); err != nil {
		return fmt.Errorf("save account route: %w", err)
	}
	if enabled {
		if _, err := tx.ExecContext(ctx, `UPDATE accounts SET proxy_id=$2, updated_at=NOW() WHERE id=$1`, accountID, runtimeProxyID); err != nil {
			return fmt.Errorf("apply account route proxy: %w", err)
		}
	} else if _, err := tx.ExecContext(ctx, `UPDATE accounts SET proxy_id=$2, updated_at=NOW() WHERE id=$1`, accountID, nullableProxyID(originalProxyID)); err != nil {
		return fmt.Errorf("restore account proxy: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO scheduler_outbox (event_type, account_id)
		VALUES ($1, $2)
	`, service.SchedulerOutboxEventAccountChanged, accountID); err != nil {
		return fmt.Errorf("enqueue account route refresh: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit account route update: %w", err)
	}
	return nil
}

func nullableProxyID(value sql.NullInt64) any {
	if value.Valid {
		return value.Int64
	}
	return nil
}

func proxyFromRuntimeURL(raw string) (*service.Proxy, error) {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Hostname() == "" {
		return nil, errors.New("invalid proxy URL")
	}
	port, err := strconv.Atoi(parsed.Port())
	if err != nil || port <= 0 || port > 65535 {
		return nil, errors.New("invalid proxy port")
	}
	proxy := &service.Proxy{Protocol: strings.ToLower(parsed.Scheme), Host: parsed.Hostname(), Port: port, Status: service.StatusActive}
	if parsed.User != nil {
		proxy.Username = parsed.User.Username()
		proxy.Password, _ = parsed.User.Password()
	}
	return proxy, nil
}

func ensureRuntimeProxyRecord(ctx context.Context, db *sql.DB, nodeID int64, proxy *service.Proxy) (int64, error) {
	if db == nil || proxy == nil || nodeID <= 0 {
		return 0, errors.New("invalid mihomo runtime proxy")
	}
	name := fmt.Sprintf("plus-mihomo-node-%d", nodeID)
	var id int64
	err := db.QueryRowContext(ctx, `SELECT id FROM proxies WHERE name=$1 AND deleted_at IS NULL ORDER BY id LIMIT 1`, name).Scan(&id)
	if err == nil {
		_, err = db.ExecContext(ctx, `
			UPDATE proxies SET protocol=$2, host=$3, port=$4, username=NULLIF($5,''), password=NULLIF($6,''), status='active', deleted_at=NULL, updated_at=NOW()
			WHERE id=$1
		`, id, proxy.Protocol, proxy.Host, proxy.Port, proxy.Username, proxy.Password)
		return id, err
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	return id, db.QueryRowContext(ctx, `
		INSERT INTO proxies (name, protocol, host, port, username, password, status, updated_at)
		VALUES ($1,$2,$3,$4,NULLIF($5,''),NULLIF($6,''),'active',NOW()) RETURNING id
	`, name, proxy.Protocol, proxy.Host, proxy.Port, proxy.Username, proxy.Password).Scan(&id)
}
