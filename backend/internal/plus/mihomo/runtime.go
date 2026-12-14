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
	publishEnabled bool
	mu             sync.Mutex
	publishedVer   int64
}

func NewRuntimeAdapter(db *sql.DB, cfg config.PlusMihomoConfig) *RuntimeAdapter {
	return &RuntimeAdapter{
		db:             db,
		controller:     NewControllerClient(cfg.ControllerURL, cfg.ControllerSecret),
		listenerHost:   defaultString(cfg.ListenerHost, "127.0.0.1"),
		listenerBase:   boundedPort(cfg.ListenerPortBase, 18080),
		configPath:     defaultString(cfg.ConfigPath, "/var/lib/sub2api-plus/mihomo/generated-plus.yaml"),
		publishEnabled: cfg.PublishEnabled,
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
	if direct, err := NodeProxyURL(rawURI, rawConfig); err == nil {
		return direct, nil
	}
	if !a.publishEnabled {
		return "", errors.New("mihomo runtime publishing is disabled")
	}
	if err := a.ensurePublished(ctx); err != nil {
		return "", err
	}
	return a.nodeListenerURL(nodeID), nil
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

func (a *RuntimeAdapter) publishLatestLocked(ctx context.Context) error {
	config, err := GenerateRuntimeConfig(ctx, a.db)
	if err != nil {
		return fmt.Errorf("generate mihomo runtime config: %w", err)
	}
	if config.Version == a.publishedVer {
		return nil
	}
	if a.controller == nil || !a.controller.Enabled() {
		return errors.New("mihomo controller is not configured")
	}
	configData, err := yaml.Marshal(config.Config)
	if err != nil {
		return fmt.Errorf("marshal generated mihomo config: %w", err)
	}
	if err := writePrivateFile(a.configPath, configData); err != nil {
		return err
	}
	if err := a.controller.PublishConfig(ctx, a.configPath); err != nil {
		return err
	}
	a.publishedVer = config.Version
	return nil
}

// ControllerClient is the small subset of mihomo's external controller API
// used by plus. The base URL and secret are kept in server-side configuration.
type ControllerClient struct {
	baseURL string
	secret  string
	client  *http.Client
}

func NewControllerClient(rawURL, secret string) *ControllerClient {
	return &ControllerClient{
		baseURL: strings.TrimRight(strings.TrimSpace(rawURL), "/"),
		secret:  strings.TrimSpace(secret),
		client:  &http.Client{Timeout: 20 * time.Second},
	}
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
			if uri, ok := config["uri"].(string); ok && strings.TrimSpace(rawURI) == "" {
				rawURI = uri
			} else {
				config["name"] = name
				return config, nil
			}
		}
	}
	rawURI = strings.TrimSpace(rawURI)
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
		if scheme == "trojan" && !hasPassword {
			result["password"] = user
		} else {
			if user != "" {
				result["uuid"] = user
				result["username"] = user
			}
			if hasPassword {
				result["password"] = password
			}
		}
	}
	query := u.Query()
	if value := query.Get("sni"); value != "" {
		result["sni"] = value
		result["servername"] = value
	}
	if query.Get("security") == "tls" || query.Get("tls") == "1" {
		result["tls"] = true
	}
	if value := query.Get("type"); value != "" {
		result["network"] = value
	}
	if scheme == "" || strings.TrimSpace(nodeType) == "" {
		return nil, errors.New("node protocol is missing")
	}
	switch scheme {
	case "trojan", "hysteria", "hysteria2", "vless", "vmess", "ss":
		return result, nil
	default:
		return nil, fmt.Errorf("node protocol %q requires a supported mihomo runtime adapter", scheme)
	}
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
