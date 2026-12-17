package mihomo

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"gopkg.in/yaml.v3"
)

// RuntimeAdapter connects plus to an already-running mihomo instance. It does
// not start or replace mihomo. The adapter publishes plus-owned generated
// configuration through mihomo's loopback controller and returns stable local
// listener URLs for node measurements and account routing.
type RuntimeAdapter struct {
	db             *sql.DB
	controller     *ControllerClient
	listenerHost   string
	listenerBase   int
	configPath     string
	baseConfigPath string
	publishEnabled bool
	encryptor      service.SecretEncryptor
	mu             sync.Mutex
	publishedVer   int64
}

func NewRuntimeAdapter(db *sql.DB, cfg config.PlusMihomoConfig, encryptors ...service.SecretEncryptor) *RuntimeAdapter {
	var encryptor service.SecretEncryptor
	if len(encryptors) > 0 {
		encryptor = encryptors[0]
	}
	return &RuntimeAdapter{
		db:             db,
		controller:     NewControllerClient(cfg.ControllerURL, cfg.ControllerSecret),
		listenerHost:   defaultString(cfg.ListenerHost, "127.0.0.1"),
		listenerBase:   boundedPort(cfg.ListenerPortBase, 18080),
		configPath:     defaultString(cfg.ConfigPath, "/var/lib/sub2api-plus/mihomo/generated-plus.yaml"),
		baseConfigPath: strings.TrimSpace(cfg.BaseConfigPath),
		publishEnabled: cfg.PublishEnabled,
		encryptor:      encryptor,
	}
}

// ResolveNodeProxy returns a direct proxy URL for native HTTP/SOCKS nodes and
// a mihomo listener URL for protocols that require the mihomo runtime.
func (a *RuntimeAdapter) ResolveNodeProxy(ctx context.Context, nodeID int64) (string, error) {
	if a == nil || a.db == nil {
		return "", errors.New("mihomo runtime adapter is unavailable")
	}
	var rawConfig []byte
	var rawURI, nodeType, nodeName string
	if err := a.db.QueryRowContext(ctx, `
		SELECT node_type, name, raw_config, COALESCE(raw_uri, '')
		FROM plus_mihomo_subscription_nodes WHERE id = $1
	`, nodeID).Scan(&nodeType, &nodeName, &rawConfig, &rawURI); err != nil {
		return "", fmt.Errorf("load mihomo node for runtime: %w", err)
	}
	if err := decryptNodePayload(a.encryptor, &rawConfig, &rawURI); err != nil {
		return "", err
	}
	if a.publishEnabled {
		if err := a.ensurePublished(ctx); err != nil {
			return "", err
		}
		// When the runtime is enabled, all account routes use the local
		// mihomo listener. This keeps upstream node credentials out of the
		// shared distribution-site proxy table and gives every protocol the
		// same egress boundary.
		return a.nodeListenerURL(nodeID), nil
	}
	if direct, err := NodeProxyURL(rawURI, rawConfig); err == nil {
		return direct, nil
	}
	return "", errors.New("mihomo runtime publishing is disabled")
}

func (a *RuntimeAdapter) nodeListenerURL(nodeID int64) string {
	return "http://" + a.listenerHost + ":" + strconv.Itoa(a.listenerPort(nodeID))
}

func (a *RuntimeAdapter) listenerPort(nodeID int64) int {
	port := a.listenerBase + 5000 + int(nodeID%1000)
	if port > 65535 {
		port = 60000 + int(nodeID%5000)
	}
	return port
}

func (a *RuntimeAdapter) nodeListenerPort(nodeID int64) int {
	// Keep node listeners in a separate range from the shared mixed port and
	// the account operator's configured listener range.
	port := a.listenerBase + 5000 + int(nodeID%1000)
	if port > 65535 {
		port = 60000 + int(nodeID%5000)
	}
	return port
}

func (a *RuntimeAdapter) ensurePublished(ctx context.Context) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.publishLatestLocked(ctx)
}

// PublishLatest writes the generated config to a protected local file and
// asks the existing mihomo controller to reload that file.
func (a *RuntimeAdapter) PublishLatest(ctx context.Context) error {
	if a == nil {
		return errors.New("mihomo runtime adapter is unavailable")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.publishLatestLocked(ctx)
}

func (a *RuntimeAdapter) PolicyGroup(ctx context.Context, name string) (PolicyGroupState, error) {
	if a == nil || a.controller == nil {
		return PolicyGroupState{}, errors.New("mihomo runtime adapter is unavailable")
	}
	return a.controller.GetPolicyGroup(ctx, name)
}

func (a *RuntimeAdapter) SelectPolicyNode(ctx context.Context, group, node string) error {
	if a == nil || a.controller == nil {
		return errors.New("mihomo runtime adapter is unavailable")
	}
	return a.controller.SelectPolicyNode(ctx, group, node)
}

func (a *RuntimeAdapter) publishLatestLocked(ctx context.Context) error {
	config, err := GenerateRuntimeConfigWithEncryptor(ctx, a.db, a.encryptor)
	if err != nil {
		return fmt.Errorf("generate mihomo runtime config: %w", err)
	}
	if config.Version == a.publishedVer {
		return nil
	}
	if a.controller == nil || !a.controller.Enabled() {
		return errors.New("mihomo controller is not configured")
	}
	base, err := a.loadBaseConfig(ctx)
	if err != nil {
		return fmt.Errorf("load current mihomo config: %w", err)
	}
	merged, err := mergeRuntimeConfig(base, config.Config)
	if err != nil {
		return fmt.Errorf("merge mihomo config: %w", err)
	}
	if err := validateMihomoConfig(merged); err != nil {
		return fmt.Errorf("validate mihomo config: %w", err)
	}
	configData, err := yaml.Marshal(merged)
	if err != nil {
		return fmt.Errorf("marshal generated mihomo config: %w", err)
	}
	backupPath, err := atomicWritePrivateFile(a.configPath, configData)
	if err != nil {
		return err
	}
	if err := a.controller.PublishConfig(ctx, a.configPath); err != nil {
		_ = restorePrivateFile(a.configPath, backupPath)
		if backupPath != "" {
			// The controller must reload the restored canonical path. The .bak
			// file is only a local rollback artifact, not a mihomo config path.
			_ = a.controller.PublishConfig(ctx, a.configPath)
		}
		_ = markRuntimeConfigStatus(ctx, a.db, config.ID, "failed", err.Error())
		return err
	}
	if err := markRuntimeConfigStatus(ctx, a.db, config.ID, "published", ""); err != nil {
		return err
	}
	a.publishedVer = config.Version
	return nil
}

func (a *RuntimeAdapter) loadBaseConfig(ctx context.Context) (map[string]any, error) {
	if a.baseConfigPath != "" {
		data, err := os.ReadFile(a.baseConfigPath)
		if err != nil {
			return nil, err
		}
		var config map[string]any
		if err := yaml.Unmarshal(data, &config); err != nil {
			return nil, err
		}
		if len(config) == 0 {
			return nil, errors.New("base mihomo config is empty")
		}
		return config, nil
	}
	if a.controller == nil {
		return nil, errors.New("mihomo controller is not configured")
	}
	return a.controller.CurrentConfig(ctx)
}

// ControllerClient is the small subset of mihomo's external controller API
// used by plus. The base URL and secret are kept in server-side configuration.
type ControllerClient struct {
	baseURL string
	secret  string
	client  *http.Client
}

type PolicyGroupState struct {
	Name string   `json:"name"`
	Type string   `json:"type,omitempty"`
	Now  string   `json:"now,omitempty"`
	All  []string `json:"all,omitempty"`
}

func NewControllerClient(rawURL, secret string) *ControllerClient {
	baseURL := strings.TrimRight(strings.TrimSpace(rawURL), "/")
	if err := validateControllerURL(baseURL); err != nil {
		baseURL = ""
	}
	return &ControllerClient{
		baseURL: baseURL,
		secret:  strings.TrimSpace(secret),
		client:  &http.Client{Timeout: 20 * time.Second},
	}
}

func validateControllerURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("invalid mihomo controller URL")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme == "https" {
		return nil
	}
	if scheme != "http" {
		return errors.New("mihomo controller URL must use HTTP or HTTPS")
	}
	host := strings.ToLower(u.Hostname())
	if host != "127.0.0.1" && host != "localhost" && host != "::1" {
		return errors.New("non-HTTPS mihomo controller must be loopback")
	}
	return nil
}

func (c *ControllerClient) Enabled() bool {
	return c != nil && c.baseURL != "" && c.secret != ""
}

func (c *ControllerClient) PublishConfig(ctx context.Context, configPath string) error {
	if !c.Enabled() {
		return errors.New("mihomo controller is not configured")
	}
	payload, err := json.Marshal(map[string]any{"path": configPath, "force": true})
	if err != nil {
		return fmt.Errorf("marshal mihomo config reload request: %w", err)
	}
	endpoint, err := url.Parse(c.baseURL + "/configs")
	if err != nil {
		return errors.New("invalid mihomo controller URL")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, endpoint.String(), strings.NewReader(string(payload)))
	if err != nil {
		return fmt.Errorf("create mihomo config request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.secret)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("publish mihomo config: %w", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("mihomo config publish returned HTTP %d", resp.StatusCode)
	}
	return nil
}

func (c *ControllerClient) CurrentConfig(ctx context.Context) (map[string]any, error) {
	if !c.Enabled() {
		return nil, errors.New("mihomo controller is not configured")
	}
	endpoint := c.baseURL + "/configs"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.secret)
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("read mihomo config: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("mihomo config read returned HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, fmt.Errorf("read mihomo config body: %w", err)
	}
	var result map[string]any
	if err := json.Unmarshal(body, &result); err != nil {
		if yamlErr := yaml.Unmarshal(body, &result); yamlErr != nil {
			return nil, fmt.Errorf("decode mihomo config: %w", err)
		}
	}
	if len(result) == 0 {
		return nil, errors.New("mihomo config is empty")
	}
	return result, nil
}

func (c *ControllerClient) GetPolicyGroup(ctx context.Context, name string) (PolicyGroupState, error) {
	if !c.Enabled() {
		return PolicyGroupState{}, errors.New("mihomo controller is not configured")
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return PolicyGroupState{}, errors.New("mihomo policy group is required")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/proxies/"+url.PathEscape(name), nil)
	if err != nil {
		return PolicyGroupState{}, err
	}
	req.Header.Set("Authorization", "Bearer "+c.secret)
	resp, err := c.client.Do(req)
	if err != nil {
		return PolicyGroupState{}, fmt.Errorf("read mihomo policy group: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return PolicyGroupState{}, fmt.Errorf("mihomo policy group read returned HTTP %d", resp.StatusCode)
	}
	var state PolicyGroupState
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&state); err != nil {
		return PolicyGroupState{}, fmt.Errorf("decode mihomo policy group: %w", err)
	}
	return state, nil
}

func (c *ControllerClient) SelectPolicyNode(ctx context.Context, group, node string) error {
	if !c.Enabled() {
		return errors.New("mihomo controller is not configured")
	}
	group, node = strings.TrimSpace(group), strings.TrimSpace(node)
	if group == "" || node == "" {
		return errors.New("mihomo policy group and node are required")
	}
	payload, err := json.Marshal(map[string]string{"name": node})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, c.baseURL+"/proxies/"+url.PathEscape(group), strings.NewReader(string(payload)))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.secret)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("select mihomo policy node: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("mihomo policy node selection returned HTTP %d", resp.StatusCode)
	}
	return nil
}

func writePrivateFile(path string, data []byte) error {
	if strings.TrimSpace(path) == "" {
		return errors.New("mihomo generated config path is empty")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create mihomo config directory: %w", err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return fmt.Errorf("write mihomo generated config: %w", err)
	}
	return nil
}

func atomicWritePrivateFile(path string, data []byte) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", errors.New("mihomo generated config path is empty")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", fmt.Errorf("create mihomo config directory: %w", err)
	}
	backup := ""
	if _, err := os.Stat(path); err == nil {
		backup = path + ".bak"
		if err := copyPrivateFile(path, backup); err != nil {
			return "", fmt.Errorf("backup mihomo config: %w", err)
		}
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".plus-mihomo-*.tmp")
	if err != nil {
		return backup, err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return backup, err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return backup, err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return backup, err
	}
	if err := tmp.Close(); err != nil {
		return backup, err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return backup, fmt.Errorf("replace mihomo config: %w", err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return backup, err
	}
	return backup, nil
}

func copyPrivateFile(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	if err := os.WriteFile(dst, data, 0o600); err != nil {
		return err
	}
	return os.Chmod(dst, 0o600)
}

func restorePrivateFile(path, backup string) error {
	if backup == "" {
		return os.Remove(path)
	}
	return copyPrivateFile(backup, path)
}

func markRuntimeConfigStatus(ctx context.Context, db *sql.DB, id int64, status, message string) error {
	if db == nil || id <= 0 {
		return nil
	}
	_, err := db.ExecContext(ctx, `UPDATE plus_mihomo_runtime_configs SET status = $2, last_error = NULLIF($3, '') WHERE id = $1`, id, status, message)
	return err
}

func validateMihomoConfig(config map[string]any) error {
	if config == nil {
		return errors.New("config is empty")
	}
	if value, ok := config["mixed-port"]; ok && intValue(value) > 0 && intValue(value) > 65535 {
		return errors.New("mixed-port is invalid")
	}
	groups, ok := config["proxy-groups"].([]any)
	if !ok || len(groups) == 0 {
		return errors.New("proxy-groups are missing")
	}
	for _, raw := range groups {
		group, ok := raw.(map[string]any)
		if !ok || strings.TrimSpace(fmt.Sprint(group["name"])) == "" {
			return errors.New("proxy-group has no name")
		}
	}
	return nil
}

func mergeRuntimeConfig(base, plus map[string]any) (map[string]any, error) {
	if base == nil {
		base = map[string]any{}
	}
	merged := make(map[string]any, len(base)+len(plus))
	for key, value := range base {
		merged[key] = value
	}
	for _, key := range []string{"proxies", "proxy-groups", "listeners", "rules"} {
		if value, ok := plus[key]; ok {
			merged[key] = mergeNamedRuntimeList(merged[key], value, key)
		}
	}
	// Plus owns the runtime mode only when the baseline did not specify one.
	if _, ok := merged["mode"]; !ok {
		merged["mode"] = "rule"
	}
	return merged, nil
}

func mergeNamedRuntimeList(base, extra any, kind string) any {
	baseList, _ := base.([]any)
	extraList, _ := extra.([]any)
	if len(baseList) == 0 {
		return extraList
	}
	if kind == "rules" {
		seen := make(map[string]struct{}, len(baseList)+len(extraList))
		out := make([]any, 0, len(baseList)+len(extraList))
		for _, item := range extraList {
			key := fmt.Sprint(item)
			if _, ok := seen[key]; !ok {
				seen[key] = struct{}{}
				out = append(out, item)
			}
		}
		for _, item := range baseList {
			key := fmt.Sprint(item)
			if _, ok := seen[key]; !ok {
				seen[key] = struct{}{}
				out = append(out, item)
			}
		}
		return out
	}
	byName := make(map[string]int, len(baseList))
	out := append([]any(nil), baseList...)
	for i, item := range out {
		if obj, ok := item.(map[string]any); ok {
			byName[fmt.Sprint(obj["name"])] = i
		}
	}
	for _, item := range extraList {
		obj, ok := item.(map[string]any)
		if !ok {
			continue
		}
		name := fmt.Sprint(obj["name"])
		if index, exists := byName[name]; exists {
			out[index] = item
		} else {
			byName[name] = len(out)
			out = append(out, item)
		}
	}
	return out
}

func defaultString(value, fallback string) string {
	if strings.TrimSpace(value) == "" {
		return fallback
	}
	return strings.TrimSpace(value)
}

func boundedPort(value, fallback int) int {
	if value < 1 || value > 60000 {
		return fallback
	}
	return value
}

// runtimeProxyConfigForRuntime converts a stored subscription node into a
// mihomo proxy entry. Clash YAML is already normalized. URI subscriptions use
// conservative conversions for common protocols and preserve sensitive values
// only in the generated server-side config payload.
func runtimeProxyConfigForRuntime(name, nodeType string, rawConfig []byte, rawURI string) (map[string]any, error) {
	var config map[string]any
	if len(rawConfig) > 0 && string(rawConfig) != "{}" {
		if err := json.Unmarshal(rawConfig, &config); err == nil && len(config) > 0 {
			if uri, ok := config["uri"].(string); ok {
				if strings.TrimSpace(rawURI) == "" {
					rawURI = uri
				}
				delete(config, "uri")
			}
			typeValue, _ := config["type"].(string)
			if strings.TrimSpace(typeValue) == "" && strings.TrimSpace(nodeType) != "" && config["server"] != nil {
				typeValue = nodeType
				config["type"] = strings.ToLower(strings.TrimSpace(nodeType))
			}
			if strings.TrimSpace(typeValue) != "" {
				config["name"] = name
				return config, nil
			}
		}
	}
	rawURI = strings.TrimSpace(rawURI)
	if strings.HasPrefix(strings.ToLower(rawURI), "ss://") && strings.TrimSpace(rawURI[5:]) != "" {
		if decoded, decodeErr := decodeSSURI(rawURI); decodeErr == nil {
			rawURI = decoded
		}
	}
	u, err := url.Parse(rawURI)
	if err != nil {
		return nil, errors.New("invalid node URI")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme == "vmess" && u.Hostname() == "" {
		decoded, decodeErr := decodeVMessURI(rawURI)
		if decodeErr != nil {
			return nil, errors.New("invalid vmess node URI")
		}
		return normalizeVMessConfig(name, decoded)
	}
	if u.Hostname() == "" {
		return nil, errors.New("invalid node URI")
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil || port <= 0 || port > 65535 {
		return nil, errors.New("node URI has invalid port")
	}
	result := map[string]any{"name": name, "type": scheme, "server": u.Hostname(), "port": port}
	if u.User != nil {
		user := u.User.Username()
		password, hasPassword := u.User.Password()
		switch scheme {
		case "trojan", "hysteria2":
			result["password"] = user
		case "hysteria":
			result["password"] = user
		case "vless", "vmess", "tuic":
			result["uuid"] = user
		case "ss":
			parts := strings.SplitN(user, ":", 2)
			if len(parts) == 2 {
				result["cipher"], result["password"] = parts[0], parts[1]
			} else if hasPassword {
				result["cipher"], result["password"] = user, password
			}
		default:
			if user != "" {
				result["username"] = user
			}
			if hasPassword {
				result["password"] = password
			}
		}
	}
	query := u.Query()
	if value := firstQuery(query, "sni", "peer", "servername"); value != "" {
		result["sni"] = value
		result["servername"] = value
	}
	if strings.EqualFold(query.Get("security"), "tls") || query.Get("tls") == "1" || query.Get("security") == "tls" {
		result["tls"] = true
	}
	if value := firstQuery(query, "type", "net", "network"); value != "" {
		result["network"] = strings.ToLower(value)
	}
	if value := query.Get("flow"); value != "" {
		result["flow"] = value
	}
	if value := firstQuery(query, "auth", "password"); value != "" && result["password"] == nil {
		result["password"] = value
	}
	if value := firstQuery(query, "method", "cipher"); value != "" {
		result["cipher"] = value
	}
	if value := query.Get("plugin"); value != "" {
		result["plugin"] = value
	}
	if value := query.Get("plugin-opts"); value != "" {
		result["plugin-opts"] = value
	}
	if value := query.Get("congestion-control"); value != "" {
		result["congestion-controller"] = value
	}
	if value := query.Get("udp-relay-mode"); value != "" {
		result["udp-relay-mode"] = value
	}
	if value := query.Get("obfs"); value != "" {
		result["obfs"] = map[string]any{"mode": value}
	}
	if value := query.Get("obfs-password"); value != "" {
		if _, ok := result["obfs"].(map[string]any); !ok {
			result["obfs"] = map[string]any{}
		}
		result["obfs"].(map[string]any)["password"] = value
	}
	if value := query.Get("up"); value != "" {
		result["up"] = value
	}
	if value := query.Get("down"); value != "" {
		result["down"] = value
	}
	if value := query.Get("alpn"); value != "" {
		result["alpn"] = strings.Split(value, ",")
	}
	if scheme == "tuic" {
		if value := query.Get("congestion_control"); value != "" {
			result["congestion-controller"] = value
		}
	}
	if network := strings.ToLower(fmt.Sprint(result["network"])); network == "ws" {
		ws := map[string]any{}
		if value := query.Get("path"); value != "" {
			ws["path"] = value
		}
		if value := query.Get("host"); value != "" {
			ws["headers"] = map[string]string{"Host": value}
		}
		if len(ws) > 0 {
			result["ws-opts"] = ws
		}
	}
	if network := strings.ToLower(fmt.Sprint(result["network"])); network == "grpc" {
		if value := firstQuery(query, "serviceName", "service_name"); value != "" {
			result["grpc-opts"] = map[string]any{"grpc-service-name": value}
		}
	}
	if scheme == "" || strings.TrimSpace(nodeType) == "" {
		return nil, errors.New("node protocol is missing")
	}
	switch scheme {
	case "http", "https", "socks5", "socks5h", "trojan", "hysteria", "hysteria2", "tuic", "vless", "vmess", "ss":
		return result, nil
	default:
		return nil, fmt.Errorf("node protocol %q requires a supported mihomo runtime adapter", scheme)
	}
}

func decodeSSURI(raw string) (string, error) {
	payload := strings.TrimPrefix(strings.TrimPrefix(raw, "ss://"), "SS://")
	payload = strings.SplitN(payload, "#", 2)[0]
	payload = strings.SplitN(payload, "?", 2)[0]
	if strings.Contains(payload, "@") {
		return "ss://" + payload, nil
	}
	decoded, err := base64.RawStdEncoding.DecodeString(payload)
	if err != nil {
		decoded, err = base64.StdEncoding.DecodeString(payload)
	}
	if err != nil {
		decoded, err = base64.RawURLEncoding.DecodeString(payload)
	}
	if err != nil {
		return "", err
	}
	return "ss://" + string(decoded), nil
}

func firstQuery(query url.Values, keys ...string) string {
	for _, key := range keys {
		if value := strings.TrimSpace(query.Get(key)); value != "" {
			return value
		}
	}
	return ""
}

func normalizeVMessConfig(name string, raw map[string]any) (map[string]any, error) {
	server, _ := raw["add"].(string)
	if server == "" {
		return nil, errors.New("vmess URI has no server")
	}
	port := intValue(raw["port"])
	if port <= 0 || port > 65535 {
		return nil, errors.New("vmess URI has invalid port")
	}
	uuid, _ := raw["id"].(string)
	if uuid == "" {
		return nil, errors.New("vmess URI has no UUID")
	}
	result := map[string]any{"name": name, "type": "vmess", "server": server, "port": port, "uuid": uuid, "alterId": intValue(raw["aid"]), "cipher": "auto"}
	if tlsValue, ok := raw["tls"].(string); ok && strings.TrimSpace(tlsValue) != "" {
		result["tls"] = true
		result["servername"] = tlsValue
	}
	if network, ok := raw["net"].(string); ok && network != "" {
		result["network"] = network
		if network == "ws" {
			wsOpts := map[string]any{}
			if path, ok := raw["path"].(string); ok && path != "" {
				wsOpts["path"] = path
			}
			if host, ok := raw["host"].(string); ok && host != "" {
				wsOpts["headers"] = map[string]string{"Host": host}
			}
			if len(wsOpts) > 0 {
				result["ws-opts"] = wsOpts
			}
		}
	}
	return result, nil
}

func decodeVMessURI(raw string) (map[string]any, error) {
	payload := strings.TrimPrefix(raw, "vmess://")
	decoded, err := base64.RawStdEncoding.DecodeString(payload)
	if err != nil {
		decoded, err = base64.StdEncoding.DecodeString(payload)
	}
	if err != nil {
		return nil, err
	}
	var value map[string]any
	if err := json.Unmarshal(decoded, &value); err != nil {
		return nil, err
	}
	return value, nil
}

const encryptedNodeValuePrefix = "plusenc:v1:"

func decryptNodePayload(encryptor service.SecretEncryptor, rawConfig *[]byte, rawURI *string) error {
	if encryptor == nil {
		return nil
	}
	if rawURI != nil && strings.HasPrefix(*rawURI, encryptedNodeValuePrefix) {
		plaintext, err := encryptor.Decrypt(strings.TrimPrefix(*rawURI, encryptedNodeValuePrefix))
		if err != nil {
			return fmt.Errorf("decrypt mihomo node URI: %w", err)
		}
		*rawURI = plaintext
	}
	if rawConfig == nil || len(*rawConfig) == 0 {
		return nil
	}
	var value any
	if err := json.Unmarshal(*rawConfig, &value); err != nil {
		return fmt.Errorf("decode mihomo node configuration: %w", err)
	}
	decrypted, err := decryptNodeValue(encryptor, value)
	if err != nil {
		return err
	}
	encoded, err := json.Marshal(decrypted)
	if err != nil {
		return err
	}
	*rawConfig = encoded
	return nil
}

func decryptNodeValue(encryptor service.SecretEncryptor, value any) (any, error) {
	switch item := value.(type) {
	case string:
		if !strings.HasPrefix(item, encryptedNodeValuePrefix) {
			return item, nil
		}
		plaintext, err := encryptor.Decrypt(strings.TrimPrefix(item, encryptedNodeValuePrefix))
		if err != nil {
			return nil, fmt.Errorf("decrypt mihomo node value: %w", err)
		}
		return plaintext, nil
	case map[string]any:
		out := make(map[string]any, len(item))
		for key, child := range item {
			decrypted, err := decryptNodeValue(encryptor, child)
			if err != nil {
				return nil, err
			}
			out[key] = decrypted
		}
		return out, nil
	case []any:
		out := make([]any, len(item))
		for index, child := range item {
			decrypted, err := decryptNodeValue(encryptor, child)
			if err != nil {
				return nil, err
			}
			out[index] = decrypted
		}
		return out, nil
	default:
		return value, nil
	}
}
