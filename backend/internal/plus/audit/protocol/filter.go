package protocol

import "encoding/json"

// FilterJSON keeps the original error payload for the enterprise audit policy.
// The parser only uses this helper to place a bounded JSON error snapshot in
// its structured result. Request and response bodies are already retained by
// the outer audit record.
func FilterJSON(raw []byte) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	return append(json.RawMessage(nil), raw...)
}
