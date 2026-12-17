package mihomo

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRuntimeProxyConfigFromTrojanURI(t *testing.T) {
	got, err := runtimeProxyConfigForRuntime("tokyo", "trojan", []byte(`{"uri":"trojan://secret@example.com:443?sni=example.com"}`), "")
	require.NoError(t, err)
	require.Equal(t, "trojan", got["type"])
	require.Equal(t, "example.com", got["server"])
	require.Equal(t, 443, got["port"])
	require.Equal(t, "secret", got["password"])
	require.Equal(t, "example.com", got["sni"])
}

func TestRuntimeProxyConfigPreservesClashNode(t *testing.T) {
	raw, err := json.Marshal(map[string]any{"type": "vless", "server": "edge.example.com", "port": 443, "uuid": "u"})
	require.NoError(t, err)
	got, err := runtimeProxyConfigForRuntime("edge", "vless", raw, "")
	require.NoError(t, err)
	require.Equal(t, "edge", got["name"])
	require.Equal(t, "vless", got["type"])
}

func TestRuntimeProxyConfigRejectsUnsupportedURI(t *testing.T) {
	_, err := runtimeProxyConfigForRuntime("node", "unknown", []byte(`{"uri":"ftp://example.com:21"}`), "")
	require.Error(t, err)
	require.Contains(t, err.Error(), "supported mihomo runtime adapter")
}

func TestRuntimeProxyConfigSupportsCommonURIProtocols(t *testing.T) {
	tests := []struct {
		name, uri, nodeType, wantType string
	}{
		{"vless", "vless://uuid@example.com:443?security=tls&type=ws&path=%2Fai", "vless", "vless"},
		{"hysteria", "hysteria://secret@example.com:443?sni=example.com", "hysteria", "hysteria"},
		{"hysteria2", "hysteria2://secret@example.com:443?sni=example.com", "hysteria2", "hysteria2"},
		{"tuic", "tuic://uuid:secret@example.com:443?sni=example.com", "tuic", "tuic"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := runtimeProxyConfigForRuntime(test.name, test.nodeType, nil, test.uri)
			require.NoError(t, err)
			require.Equal(t, test.wantType, got["type"])
			require.Equal(t, "example.com", got["server"])
		})
	}
}

func TestRuntimeProxyConfigSupportsBase64ShadowsocksURI(t *testing.T) {
	got, err := runtimeProxyConfigForRuntime("ss", "ss", nil, "ss://YWVzLTEyOC1nY206c2VjcmV0QGV4YW1wbGUuY29tOjQ0Mw==")
	require.NoError(t, err)
	require.Equal(t, "ss", got["type"])
	require.Equal(t, "aes-128-gcm", got["cipher"])
	require.Equal(t, "secret", got["password"])
	require.Equal(t, "example.com", got["server"])
}

func TestControllerClientPublishesConfigPathWithoutConfigContent(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, http.MethodPut, r.Method)
		require.Equal(t, "Bearer controller-secret", r.Header.Get("Authorization"))
		var body map[string]any
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		require.Equal(t, "/var/lib/sub2api-plus/generated.yaml", body["path"])
		require.Equal(t, true, body["force"])
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	client := NewControllerClient(server.URL, "controller-secret")
	require.NoError(t, client.PublishConfig(context.Background(), "/var/lib/sub2api-plus/generated.yaml"))
}

func TestControllerClientReadsPolicyGroupAndSelectsNode(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "Bearer controller-secret", r.Header.Get("Authorization"))
		if r.Method == http.MethodGet {
			require.Equal(t, "/proxies/AI", r.URL.Path)
			_, _ = w.Write([]byte(`{"name":"AI","type":"Selector","now":"Tokyo","all":["Tokyo","New York"]}`))
			return
		}
		require.Equal(t, http.MethodPut, r.Method)
		require.Equal(t, "/proxies/AI", r.URL.Path)
		var body map[string]string
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		require.Equal(t, "New York", body["name"])
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	client := NewControllerClient(server.URL, "controller-secret")
	state, err := client.GetPolicyGroup(context.Background(), "AI")
	require.NoError(t, err)
	require.Equal(t, "Tokyo", state.Now)
	require.NoError(t, client.SelectPolicyNode(context.Background(), "AI", "New York"))
}

func TestRedactRuntimeConfigRemovesNodeCredentials(t *testing.T) {
	redacted := RedactRuntimeConfig(RuntimeConfig{Config: map[string]any{
		"proxies": []any{map[string]any{"name": "node", "password": "secret", "uuid": "uuid-value", "server": "edge.example.com"}},
	}})
	proxy := redacted.Config["proxies"].([]any)[0].(map[string]any)
	require.Equal(t, "[redacted]", proxy["password"])
	require.Equal(t, "[redacted]", proxy["uuid"])
	require.Equal(t, "edge.example.com", proxy["server"])
}
