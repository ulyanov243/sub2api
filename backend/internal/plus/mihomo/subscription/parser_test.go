package subscription

import (
	"encoding/base64"
	"testing"
)

func TestParseClashYAMLSeparatesNodesAndRules(t *testing.T) {
	payload := []byte(`proxies:
  - name: Tokyo 01
    type: trojan
    server: edge.example.com
    port: 443
    password: secret
  - name: US 01
    type: vless
    server: edge-us.example.com
    port: 443
    uuid: abc
rules:
  - DOMAIN-SUFFIX,openai.com,AI
  - DOMAIN-SUFFIX,googleapis.com,AI
  - MATCH,DIRECT
proxy-groups:
  - name: AI
    type: select
    proxies: [Tokyo 01, US 01]
`)

	document, err := Parse(payload, "application/yaml")
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if document.Format != "clash_yaml" {
		t.Fatalf("format = %q, want clash_yaml", document.Format)
	}
	if len(document.Nodes) != 2 {
		t.Fatalf("nodes = %d, want 2", len(document.Nodes))
	}
	if len(document.Rules) != 3 {
		t.Fatalf("rules = %d, want 3", len(document.Rules))
	}
	if document.Nodes[0].Name != "Tokyo 01" || document.Nodes[0].Type != "trojan" {
		t.Fatalf("first node = %#v", document.Nodes[0])
	}
	if document.Rules[1].Raw != "DOMAIN-SUFFIX,googleapis.com,AI" {
		t.Fatalf("second rule = %#v", document.Rules[1])
	}
}

func TestParseBase64URIList(t *testing.T) {
	plain := "trojan://password@example.com:443#Japan%20A\nvless://uuid@example.net:443?encryption=none#US%20B\n"
	payload := []byte(base64.StdEncoding.EncodeToString([]byte(plain)))

	document, err := Parse(payload, "text/plain")
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if document.Format != "uri_list" {
		t.Fatalf("format = %q, want uri_list", document.Format)
	}
	if len(document.Nodes) != 2 {
		t.Fatalf("nodes = %d, want 2", len(document.Nodes))
	}
	if document.Nodes[0].Name != "Japan A" || document.Nodes[1].Name != "US B" {
		t.Fatalf("nodes = %#v", document.Nodes)
	}
	if document.Nodes[0].RawURI == "" {
		t.Fatal("first node RawURI is empty")
	}
}

func TestParseRejectsUnsupportedPayload(t *testing.T) {
	if _, err := Parse([]byte("hello world"), "text/plain"); err == nil {
		t.Fatal("Parse() error = nil, want error")
	}
}

func TestMarshalRawConfig(t *testing.T) {
	payload, err := MarshalRawConfig(Node{RawURI: "trojan://example.com:443#node"})
	if err != nil {
		t.Fatalf("MarshalRawConfig() error = %v", err)
	}
	if string(payload) != `{"uri":"trojan://example.com:443#node"}` {
		t.Fatalf("payload = %s", payload)
	}
}
