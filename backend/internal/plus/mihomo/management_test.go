package mihomo

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestNodeProxyURLFromURI(t *testing.T) {
	got, err := NodeProxyURL("socks5://user:pass@example.com:1080#Tokyo", nil)
	require.NoError(t, err)
	require.Equal(t, "socks5://user:pass@example.com:1080", got)
}

func TestNodeProxyURLFromRawConfig(t *testing.T) {
	got, err := NodeProxyURL("", []byte(`{"type":"http","server":"proxy.example.com","port":8080,"username":"u","password":"p"}`))
	require.NoError(t, err)
	require.Equal(t, "http://u:p@proxy.example.com:8080", got)
}

func TestNodeProxyURLRequiresRuntimeAdapterForMihomoOnlyProtocols(t *testing.T) {
	_, err := NodeProxyURL("", []byte(`{"type":"trojan","server":"proxy.example.com","port":443}`))
	require.Error(t, err)
	require.Contains(t, err.Error(), "mihomo runtime adapter")
}
