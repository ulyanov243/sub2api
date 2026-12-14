package subscription

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"gopkg.in/yaml.v3"
)

// Document is the normalized result of one subscription fetch.
// Nodes and rules intentionally remain separate collections because they have
// different ownership and runtime semantics in plus.
type Document struct {
	Format string
	Nodes  []Node
	Rules  []Rule
}

// Node is a provider node captured from a subscription snapshot.
// RawConfig preserves the provider payload for later conversion into a mihomo
// runtime configuration without treating provider rules as plus rules.
type Node struct {
	Ordinal   int
	Name      string
	Type      string
	RawConfig map[string]any
	RawURI    string
}

// Rule is one provider rule captured from a subscription snapshot.
type Rule struct {
	Ordinal int
	Raw     string
}

var supportedURIProtocols = map[string]struct{}{
	"http":      {},
	"https":     {},
	"hysteria":  {},
	"hysteria2": {},
	"ss":        {},
	"socks5":    {},
	"trojan":    {},
	"tuic":      {},
	"vless":     {},
	"vmess":     {},
}

// Parse normalizes a provider subscription. It supports Clash-compatible YAML
// and Base64-wrapped URI lists. The content type is only a hint because many
// providers return inconsistent headers.
func Parse(payload []byte, contentType string) (Document, error) {
	trimmed := bytes.TrimSpace(payload)
	if len(trimmed) == 0 {
		return Document{}, errors.New("subscription payload is empty")
	}

	if document, err := parseClashYAML(trimmed); err == nil {
		return document, nil
	}

	if document, err := parseURIList(trimmed); err == nil {
		return document, nil
	}

	decoded, err := decodeBase64(trimmed)
	if err == nil {
		if document, parseErr := parseClashYAML(decoded); parseErr == nil {
			return document, nil
		}
		if document, parseErr := parseURIList(decoded); parseErr == nil {
			return document, nil
		}
	}

	return Document{}, fmt.Errorf("unsupported subscription format (content_type=%q)", contentType)
}

func parseClashYAML(payload []byte) (Document, error) {
	var root map[string]any
	if err := yaml.Unmarshal(payload, &root); err != nil {
		return Document{}, err
	}
	if root == nil {
		return Document{}, errors.New("subscription YAML is empty")
	}

	rawProxies, hasProxies := root["proxies"]
	if !hasProxies {
		return Document{}, errors.New("subscription YAML has no proxies field")
	}

	proxyList, ok := rawProxies.([]any)
	if !ok {
		return Document{}, errors.New("subscription YAML proxies field is not a list")
	}

	document := Document{Format: "clash_yaml", Nodes: make([]Node, 0, len(proxyList))}
	for ordinal, rawProxy := range proxyList {
		proxy, ok := rawProxy.(map[string]any)
		if !ok {
			return Document{}, fmt.Errorf("subscription proxy at index %d is not an object", ordinal)
		}
		name, _ := proxy["name"].(string)
		typeName, _ := proxy["type"].(string)
		document.Nodes = append(document.Nodes, Node{
			Ordinal:   ordinal,
			Name:      strings.TrimSpace(name),
			Type:      strings.TrimSpace(typeName),
			RawConfig: proxy,
		})
	}

	if rawRules, ok := root["rules"]; ok {
		ruleList, ok := rawRules.([]any)
		if !ok {
			return Document{}, errors.New("subscription YAML rules field is not a list")
		}
		document.Rules = make([]Rule, 0, len(ruleList))
		for ordinal, rawRule := range ruleList {
			rule, ok := rawRule.(string)
			if !ok {
				return Document{}, fmt.Errorf("subscription rule at index %d is not a string", ordinal)
			}
			document.Rules = append(document.Rules, Rule{Ordinal: ordinal, Raw: rule})
		}
	}

	return document, nil
}

func parseURIList(payload []byte) (Document, error) {
	lines := strings.FieldsFunc(string(payload), func(r rune) bool {
		return r == '\n' || r == '\r' || r == ','
	})
	if len(lines) == 0 {
		return Document{}, errors.New("URI list is empty")
	}

	document := Document{Format: "uri_list", Nodes: make([]Node, 0, len(lines))}
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parsed, err := url.Parse(line)
		if err != nil {
			return Document{}, err
		}
		if _, ok := supportedURIProtocols[strings.ToLower(parsed.Scheme)]; !ok {
			return Document{}, fmt.Errorf("unsupported subscription URI scheme %q", parsed.Scheme)
		}
		name := ""
		if parsed.Fragment != "" {
			name, _ = url.PathUnescape(parsed.Fragment)
		}
		document.Nodes = append(document.Nodes, Node{
			Ordinal: len(document.Nodes),
			Name:    name,
			Type:    strings.ToLower(parsed.Scheme),
			RawURI:  line,
		})
	}
	if len(document.Nodes) == 0 {
		return Document{}, errors.New("URI list has no supported nodes")
	}
	return document, nil
}

func decodeBase64(payload []byte) ([]byte, error) {
	compact := bytes.Join(bytes.Fields(payload), nil)
	decoders := []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding}
	for _, decoder := range decoders {
		decoded, err := decoder.DecodeString(string(compact))
		if err == nil && len(bytes.TrimSpace(decoded)) > 0 {
			return bytes.TrimSpace(decoded), nil
		}
	}
	return nil, errors.New("payload is not valid base64")
}

// PayloadSHA256 returns the hexadecimal SHA-256 digest of the provider payload.
// The digest is persisted for snapshot identity while the raw subscription
// payload itself is not retained by the first storage slice.
func PayloadSHA256(payload []byte) string {
	digest := sha256.Sum256(payload)
	return hex.EncodeToString(digest[:])
}

// MarshalRawConfig serializes a node config for JSONB persistence.
func MarshalRawConfig(node Node) ([]byte, error) {
	if node.RawConfig != nil {
		return json.Marshal(node.RawConfig)
	}
	if node.RawURI != "" {
		return json.Marshal(map[string]any{"uri": node.RawURI})
	}
	return []byte("{}"), nil
}
