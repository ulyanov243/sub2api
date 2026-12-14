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

func TestRedactRuntimeConfigRemovesNodeCredentials(t *testing.T) {
	redacted := RedactRuntimeConfig(RuntimeConfig{Config: map[string]any{
		"proxies": []any{map[string]any{"name": "node", "password": "secret", "uuid": "uuid-value", "server": "edge.example.com"}},
	}})
	proxy := redacted.Config["proxies"].([]any)[0].(map[string]any)
	require.Equal(t, "[redacted]", proxy["password"])
	require.Equal(t, "[redacted]", proxy["uuid"])
	require.Equal(t, "edge.example.com", proxy["server"])
}
