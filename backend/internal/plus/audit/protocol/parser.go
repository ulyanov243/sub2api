package protocol

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"
)

type Content struct {
	Index int    `json:"index"`
	Type  string `json:"type"`
	Text  string `json:"text"`
}

type ToolCall struct {
	Index     int    `json:"index"`
	ID        string `json:"id,omitempty"`
	Type      string `json:"type,omitempty"`
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments,omitempty"`
	Input     string `json:"input,omitempty"`
}

type Item struct {
	Index        int        `json:"index"`
	ID           string     `json:"id,omitempty"`
	Type         string     `json:"type"`
	Role         string     `json:"role,omitempty"`
	CallID       string     `json:"call_id,omitempty"`
	Name         string     `json:"name,omitempty"`
	Arguments    string     `json:"arguments,omitempty"`
	Input        string     `json:"input,omitempty"`
	Content      []Content  `json:"content,omitempty"`
	ToolCalls    []ToolCall `json:"tool_calls,omitempty"`
	FinishReason string     `json:"finish_reason,omitempty"`
}

type Result struct {
	ResponseID string `json:"response_id,omitempty"`
	Model      string `json:"model,omitempty"`
	Items      []Item `json:"items"`
	// Conflicting preterminal values are retained separately, never concatenated.
	ObservedItems    []Item   `json:"preterminal_items,omitempty"`
	Terminal         string   `json:"terminal,omitempty"`
	ProtocolComplete bool     `json:"protocol_complete"`
	ParserComplete   bool     `json:"parser_complete"`
	Issues           []string `json:"issues,omitempty"`
	// Error bodies are filtered JSON, not event or header dumps.
	Error json.RawMessage `json:"error,omitempty"`
}

// Parser retains bounded business content, never raw SSE. The cumulative event
// budget also bounds work and memory when a server repeatedly sends snapshots.
type Parser struct {
	kind               string
	maxBytes, consumed int
	decoder            *SSEDecoder
	items              map[int]*Item
	ids                map[string]int
	final              map[int]bool
	finalFields        map[string]bool
	buffers            map[string]*strings.Builder
	result             Result
	err                error
	chatDone           bool
	ended              bool
	terminalHash       [32]byte
}

func NewParser(kind string, eventLimit, contentLimit int) *Parser {
	p := &Parser{kind: kind, maxBytes: contentLimit, items: map[int]*Item{}, ids: map[string]int{}, final: map[int]bool{}, finalFields: map[string]bool{}, buffers: map[string]*strings.Builder{}}
	p.decoder = NewSSEDecoder(eventLimit, p.event)
	return p
}

func (p *Parser) Write(b []byte) {
	if p.err != nil {
		return
	}
	_, p.err = p.decoder.Write(b)
}

func (p *Parser) issue(s string) {
	for _, v := range p.result.Issues {
		if v == s {
			return
		}
	}
	if len(p.result.Issues) < 16 {
		p.result.Issues = append(p.result.Issues, s)
	}
}

func (p *Parser) item(index int) *Item {
	if p.items[index] == nil {
		p.items[index] = &Item{Index: index, Type: "message", Role: "assistant"}
	}
	return p.items[index]
}

func (p *Parser) event(event string, data []byte) error {
	p.consumed += len(data)
	if p.consumed > p.maxBytes {
		return errors.New("parsed_event_budget_exceeded")
	}
	if string(data) == "[DONE]" {
		if p.kind == "chat" {
			p.chatDone = true
			p.result.Terminal = "done"
		}
		return nil
	}
	var e map[string]json.RawMessage
	if !utf8.Valid(data) {
		return errors.New("invalid_utf8")
	}
	if json.Unmarshal(data, &e) != nil {
		return errors.New("invalid_sse_json")
	}
	if p.result.Terminal != "" {
		if p.kind == "responses" && sha256.Sum256(data) == p.terminalHash {
			return nil
		}
		p.issue("event_after_terminal")
		return nil
	}
	if p.kind == "chat" {
		return p.chat(e)
	}
	if p.kind == "anthropic" {
		return p.anthropic(event, e)
	}
	if p.kind == "gemini" {
		return p.gemini(e)
	}
	t := str(e["type"])
	if t == "" {
		t = event
	}
	if event != "" && event != "message" && event != t {
		p.issue("sse_event_type_mismatch")
	}
	requiresOutputIndex := strings.HasPrefix(t, "response.output_") || strings.HasPrefix(t, "response.content_part") || strings.Contains(t, "function_call_arguments") || strings.Contains(t, "custom_tool_call_input")
	if requiresOutputIndex {
		if _, ok := e["output_index"]; !ok && str(e["item_id"]) == "" {
			return errors.New("missing_output_index")
		}
	}
	index := num(e["output_index"])
	for _, field := range []string{"output_index", "content_index"} {
		if raw, ok := e[field]; ok {
			var n int
			if string(raw) == "null" || json.Unmarshal(raw, &n) != nil {
				return errors.New("invalid_item_index")
			}
		}
	}
	if index < 0 || index >= 256 || num(e["content_index"]) < 0 || num(e["content_index"]) >= 256 {
		return errors.New("item_index_limit")
	}
	if _, ok := e["output_index"]; !ok {
		if i, found := p.ids[str(e["item_id"])]; found {
			index = i
		} else if str(e["item_id"]) != "" {
			return errors.New("unresolved_item_id")
		}
	}
	switch t {
	case "response.created", "response.in_progress", "response.queued":
		var r map[string]json.RawMessage
		if json.Unmarshal(e["response"], &r) == nil {
			p.info(r)
		}
	case "response.completed", "response.failed", "response.incomplete":
		p.terminalHash = sha256.Sum256(data)
		p.result.Terminal = strings.TrimPrefix(t, "response.")
		var r map[string]json.RawMessage
		if json.Unmarshal(e["response"], &r) != nil {
			return errors.New("invalid_terminal_response")
		}
		p.info(r)
		if raw, ok := r["output"]; ok {
			if err := p.output(raw, t == "response.completed"); err != nil {
				return err
			}
		} else if t == "response.completed" {
			return errors.New("completed_response_missing_output")
		}
		if raw := r["error"]; nonNull(raw) {
			p.result.Error = FilterJSON(raw)
		}
		p.result.ProtocolComplete = t == "response.completed" && str(r["status"]) == "completed" && len(p.result.Error) == 0
	case "error":
		p.terminalHash = sha256.Sum256(data)
		p.result.Terminal = "error"
		p.result.Error = FilterJSON(data)
	case "response.output_item.added", "response.output_item.done":
		if p.final[index] {
			return nil
		}
		if err := p.mergeItem(index, e["item"], t == "response.output_item.done"); err != nil {
			return err
		}
	case "response.content_part.added", "response.content_part.done":
		if p.final[index] {
			return nil
		}
		var part map[string]json.RawMessage
		if json.Unmarshal(e["part"], &part) != nil {
			return errors.New("invalid_content_part")
		}
		p.part(index, num(e["content_index"]), part, t == "response.content_part.done")
	case "response.output_text.delta", "response.output_text.done", "response.refusal.delta", "response.refusal.done":
		if p.final[index] {
			return nil
		}
		ci := num(e["content_index"])
		field := "output_text"
		value := "text"
		if strings.Contains(t, "refusal") {
			field, value = "refusal", "refusal"
		}
		key := fmt.Sprintf("%d/%d/%s", index, ci, field)
		if p.finalFields[key] {
			return nil
		}
		c := p.content(index, ci, field)
		if strings.HasSuffix(t, ".done") {
			c.Text = str(e[value])
			delete(p.buffers, key)
			p.finalFields[key] = true
		} else {
			p.appendText(key, &c.Text, str(e["delta"]))
		}
	case "response.function_call_arguments.delta", "response.function_call_arguments.done", "response.custom_tool_call_input.delta", "response.custom_tool_call_input.done":
		if p.final[index] {
			return nil
		}
		i := p.item(index)
		field := "arguments"
		target := &i.Arguments
		i.Type = "function_call"
		if strings.Contains(t, "custom_tool") {
			field, target, i.Type = "input", &i.Input, "custom_tool_call"
		}
		i.Role = ""
		if i.ID == "" {
			i.ID = str(e["item_id"])
		}
		key := fmt.Sprintf("%d/%s", index, field)
		if p.finalFields[key] {
			return nil
		}
		if strings.HasSuffix(t, ".done") {
			*target = str(e[field])
			delete(p.buffers, key)
			p.finalFields[key] = true
		} else {
			p.appendText(key, target, str(e["delta"]))
		}
	case "response.metadata":
		return nil
	case "response.reasoning_summary_text.delta", "response.reasoning_summary_text.done", "response.reasoning_summary_part.added", "response.reasoning_summary_part.done":
		p.issue("reasoning_summary_unsupported")
	default:
		p.issue("unsupported_response_event")
	}
	return nil
}

func (p *Parser) appendText(key string, target *string, delta string) {
	b := p.buffers[key]
	if b == nil {
		b = &strings.Builder{}
		b.WriteString(*target)
		p.buffers[key] = b
	}
	b.WriteString(delta)
	*target = b.String()
}

func (p *Parser) content(index, ci int, typ string) *Content {
	i := p.item(index)
	for n := range i.Content {
		if i.Content[n].Index == ci && i.Content[n].Type == typ {
			return &i.Content[n]
		}
	}
	i.Content = append(i.Content, Content{Index: ci, Type: typ})
	return &i.Content[len(i.Content)-1]
}

func (p *Parser) part(index, ci int, v map[string]json.RawMessage, done bool) {
	t := str(v["type"])
	if t != "output_text" && t != "refusal" {
		p.issue("unsupported_content_type")
		return
	}
	key := fmt.Sprintf("%d/%d/%s", index, ci, t)
	if p.finalFields[key] && !done {
		return
	}
	text := str(v["text"])
	if t == "refusal" {
		text = str(v["refusal"])
	}
	c := p.content(index, ci, t)
	if done || c.Text == "" {
		c.Text = text
	}
	if done {
		p.finalFields[key] = true
		delete(p.buffers, key)
	}
}

func (p *Parser) mergeItem(index int, raw json.RawMessage, done bool) error {
	var v map[string]json.RawMessage
	if json.Unmarshal(raw, &v) != nil {
		return errors.New("invalid_output_item")
	}
	t := str(v["type"])
	if t == "reasoning" {
		return nil
	}
	if t != "message" && t != "function_call" && t != "custom_tool_call" {
		p.issue("unsupported_output_item")
		return nil
	}
	i := p.item(index)
	i.Type = t
	for key, target := range map[string]*string{"id": &i.ID, "role": &i.Role, "call_id": &i.CallID, "name": &i.Name, "arguments": &i.Arguments, "input": &i.Input} {
		if r, ok := v[key]; ok && (done || *target == "") {
			*target = str(r)
		}
	}
	if t != "message" {
		i.Role = ""
	}
	if i.ID != "" {
		p.ids[i.ID] = index
	}
	if raw, ok := v["content"]; ok {
		var parts []map[string]json.RawMessage
		if json.Unmarshal(raw, &parts) != nil {
			return errors.New("invalid_item_content")
		}
		if len(parts) > 256 {
			return errors.New("content_part_limit")
		}
		if done {
			i.Content = nil
		}
		for ci, part := range parts {
			p.part(index, ci, part, done)
		}
	}
	if done {
		p.final[index] = true
	}
	return nil
}

func (p *Parser) output(raw json.RawMessage, replace bool) error {
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) != nil {
		return errors.New("invalid_output")
	}
	if len(items) > 256 {
		return errors.New("output_item_limit")
	}
	// Successful final output replaces deltas. On failure, retain observed
	// partial items that the error snapshot may have omitted.
	if replace {
		p.items = map[int]*Item{}
		p.ids = map[string]int{}
		p.final = map[int]bool{}
		p.finalFields = map[string]bool{}
		p.buffers = map[string]*strings.Builder{}
	}
	for i, v := range items {
		if !replace {
			var fields map[string]json.RawMessage
			if json.Unmarshal(v, &fields) != nil {
				return errors.New("invalid_output_item")
			}
			if known, ok := p.ids[str(fields["id"])]; ok {
				i = known
			}
		}
		var previous *Item
		if !replace && p.items[i] != nil {
			copy := *p.items[i]
			copy.Content = append([]Content(nil), copy.Content...)
			previous = &copy
		}
		err := p.mergeItem(i, v, true)
		if previous != nil {
			p.preservePartial(previous, p.items[i])
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// Failed/incomplete snapshots may lag the stream. Prefer the longer observed
// prefix; keep conflicting observations separately so no invented text is made.
func (p *Parser) preservePartial(old, current *Item) {
	conflict := false
	merge := func(before string, after *string) {
		switch {
		case strings.HasPrefix(before, *after):
			*after = before
		case strings.HasPrefix(*after, before):
		default:
			conflict = true
		}
	}
	if old.Type != current.Type || (old.ID != "" && current.ID != "" && old.ID != current.ID) {
		conflict = true
	} else {
		for _, pair := range []struct {
			before string
			after  *string
		}{
			{old.ID, &current.ID}, {old.Role, &current.Role}, {old.CallID, &current.CallID}, {old.Name, &current.Name},
		} {
			if *pair.after == "" {
				*pair.after = pair.before
			} else if pair.before != "" && pair.before != *pair.after {
				conflict = true
			}
		}
		merge(old.Arguments, &current.Arguments)
		merge(old.Input, &current.Input)
		for _, c := range old.Content {
			found := false
			for j := range current.Content {
				if current.Content[j].Index == c.Index && current.Content[j].Type == c.Type {
					merge(c.Text, &current.Content[j].Text)
					found = true
					break
				}
			}
			if !found {
				current.Content = append(current.Content, c)
			}
		}
	}
	if conflict {
		p.result.ObservedItems = append(p.result.ObservedItems, *old)
		p.issue("failed_snapshot_conflict")
	}
}

func (p *Parser) anthropic(event string, e map[string]json.RawMessage) error {
	t := str(e["type"])
	if t == "" {
		t = event
	}
	switch t {
	case "message":
		p.info(e)
		var content []map[string]json.RawMessage
		if json.Unmarshal(e["content"], &content) != nil {
			return errors.New("invalid_anthropic_message_content")
		}
		for index, block := range content {
			item := p.item(index)
			typ := str(block["type"])
			switch typ {
			case "text":
				item.Content = append(item.Content, Content{Index: 0, Type: "output_text", Text: str(block["text"])})
			case "tool_use":
				item.Type, item.ID, item.Name, item.Input = "tool_use", str(block["id"]), str(block["name"]), string(block["input"])
			default:
				p.issue("unsupported_anthropic_content_type")
			}
		}
		p.result.Terminal = "json"
		p.result.ProtocolComplete = len(p.items) > 0
	case "message_start":
		var message map[string]json.RawMessage
		if json.Unmarshal(e["message"], &message) == nil {
			p.info(message)
		}
	case "content_block_start":
		index := num(e["index"])
		var block map[string]json.RawMessage
		if json.Unmarshal(e["content_block"], &block) != nil {
			return errors.New("invalid_anthropic_content_block")
		}
		item := p.item(index)
		typ := str(block["type"])
		if typ == "text" {
			item.Content = append(item.Content, Content{Index: 0, Type: "output_text", Text: str(block["text"])})
		} else if typ == "tool_use" {
			item.Type, item.ID, item.Name, item.Input = "tool_use", str(block["id"]), str(block["name"]), string(block["input"])
		} else {
			p.issue("unsupported_anthropic_content_type")
		}
	case "content_block_delta":
		index := num(e["index"])
		var delta map[string]json.RawMessage
		if json.Unmarshal(e["delta"], &delta) != nil {
			return errors.New("invalid_anthropic_delta")
		}
		item := p.item(index)
		switch str(delta["type"]) {
		case "text_delta":
			content := p.content(index, 0, "output_text")
			p.appendText(fmt.Sprintf("anthropic/%d/text", index), &content.Text, str(delta["text"]))
		case "input_json_delta":
			p.appendText(fmt.Sprintf("anthropic/%d/input", index), &item.Input, str(delta["partial_json"]))
		default:
			p.issue("unsupported_anthropic_delta")
		}
	case "message_delta":
		var delta map[string]json.RawMessage
		if json.Unmarshal(e["delta"], &delta) == nil {
			if reason := str(delta["stop_reason"]); reason != "" {
				for _, item := range p.items {
					item.FinishReason = reason
				}
			}
		}
	case "message_stop":
		p.result.Terminal = "stop"
		p.result.ProtocolComplete = true
	case "error":
		p.result.Terminal = "error"
		p.result.Error = FilterJSON(e["error"])
	default:
		p.issue("unsupported_anthropic_event")
	}
	return nil
}

func (p *Parser) gemini(e map[string]json.RawMessage) error {
	if id := str(e["responseId"]); id != "" {
		p.result.ResponseID = id
	}
	if model := str(e["modelVersion"]); model != "" {
		p.result.Model = model
	}
	if raw := e["error"]; nonNull(raw) {
		p.result.Error = FilterJSON(raw)
		p.result.Terminal = "error"
		return nil
	}
	var candidates []map[string]json.RawMessage
	if json.Unmarshal(e["candidates"], &candidates) != nil {
		return errors.New("invalid_gemini_candidates")
	}
	if len(candidates) > 256 {
		return errors.New("gemini_candidate_limit")
	}
	for index, candidate := range candidates {
		item := p.item(index)
		var content map[string]json.RawMessage
		if json.Unmarshal(candidate["content"], &content) == nil {
			item.Role = str(content["role"])
			var parts []map[string]json.RawMessage
			if json.Unmarshal(content["parts"], &parts) == nil {
				for partIndex, part := range parts {
					if text := str(part["text"]); text != "" {
						contentPart := p.content(index, partIndex, "output_text")
						p.appendText(fmt.Sprintf("gemini/%d/%d", index, partIndex), &contentPart.Text, text)
					}
					if raw := part["functionCall"]; nonNull(raw) {
						var call map[string]json.RawMessage
						if json.Unmarshal(raw, &call) == nil {
							item.ToolCalls = append(item.ToolCalls, ToolCall{Index: partIndex, Name: str(call["name"]), Arguments: string(call["args"])})
						}
					}
				}
			}
		}
		item.FinishReason = str(candidate["finishReason"])
	}
	if len(p.items) > 0 {
		p.result.ProtocolComplete = true
	}
	return nil
}

func (p *Parser) info(v map[string]json.RawMessage) {
	if s := str(v["id"]); s != "" {
		p.result.ResponseID = s
	}
	if s := str(v["model"]); s != "" {
		p.result.Model = s
	}
}

func (p *Parser) chat(e map[string]json.RawMessage) error {
	p.info(e)
	if raw := e["error"]; nonNull(raw) {
		p.result.Error = FilterJSON(raw)
		p.result.Terminal = "error"
		return nil
	}
	var choices []struct {
		Index   int                        `json:"index"`
		Delta   map[string]json.RawMessage `json:"delta"`
		Message map[string]json.RawMessage `json:"message"`
		Finish  *string                    `json:"finish_reason"`
	}
	if json.Unmarshal(e["choices"], &choices) != nil {
		return errors.New("invalid_chat_choices")
	}
	if len(choices) > 256 {
		return errors.New("chat_choice_limit")
	}
	for _, c := range choices {
		if c.Index < 0 || c.Index >= 256 {
			return errors.New("chat_choice_index_limit")
		}
		i := p.item(c.Index)
		if c.Finish != nil {
			i.FinishReason = *c.Finish
		}
		d := c.Delta
		full := false
		if c.Message != nil {
			d, full = c.Message, true
		}
		if role := str(d["role"]); role != "" {
			i.Role = role
		}
		for _, f := range []string{"content", "refusal"} {
			if raw, ok := d[f]; ok && string(raw) != "null" {
				var s string
				if json.Unmarshal(raw, &s) != nil {
					p.issue("unsupported_chat_content")
					continue
				}
				typ := "output_text"
				if f == "refusal" {
					typ = "refusal"
				}
				part := p.content(c.Index, 0, typ)
				key := fmt.Sprintf("chat/%d/%s", c.Index, f)
				if full {
					part.Text = s
					delete(p.buffers, key)
				} else {
					p.appendText(key, &part.Text, s)
				}
			}
		}
		if raw, ok := d["function_call"]; ok { // Legacy Chat Completions schema.
			var f map[string]json.RawMessage
			if json.Unmarshal(raw, &f) != nil {
				return errors.New("invalid_function_call")
			}
			if len(i.ToolCalls) == 0 {
				i.ToolCalls = append(i.ToolCalls, ToolCall{Type: "function"})
			}
			p.appendText(fmt.Sprintf("chat/%d/legacy/name", c.Index), &i.ToolCalls[0].Name, str(f["name"]))
			p.appendText(fmt.Sprintf("chat/%d/legacy/args", c.Index), &i.ToolCalls[0].Arguments, str(f["arguments"]))
		}
		if raw, ok := d["tool_calls"]; ok {
			var calls []struct {
				Index    int    `json:"index"`
				ID       string `json:"id"`
				Type     string `json:"type"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
				Custom *struct {
					Name  string `json:"name"`
					Input string `json:"input"`
				} `json:"custom"`
			}
			if json.Unmarshal(raw, &calls) != nil {
				return errors.New("invalid_tool_calls")
			}
			if len(calls) > 256 {
				return errors.New("tool_call_limit")
			}
			if full {
				i.ToolCalls = nil
			}
			for n, call := range calls {
				idx := call.Index
				if full {
					idx = n
				}
				if idx < 0 || idx >= 256 {
					return errors.New("tool_call_index_limit")
				}
				found := -1
				for j := range i.ToolCalls {
					if i.ToolCalls[j].Index == idx {
						found = j
						break
					}
				}
				if found < 0 {
					i.ToolCalls = append(i.ToolCalls, ToolCall{Index: idx})
					found = len(i.ToolCalls) - 1
				}
				target := &i.ToolCalls[found]
				if call.ID != "" {
					target.ID = call.ID
				}
				if call.Type != "" {
					target.Type = call.Type
				}
				name, value := call.Function.Name, call.Function.Arguments
				targetValue := &target.Arguments
				field := "args"
				// Later deltas commonly omit type; use the type from the first chunk.
				if target.Type == "" {
					if call.Custom != nil {
						target.Type = "custom"
					} else {
						target.Type = "function"
					}
				}
				switch target.Type {
				case "custom":
					name, value = "", ""
					if call.Custom != nil {
						name, value = call.Custom.Name, call.Custom.Input
					}
					targetValue, field = &target.Input, "input"
				case "function":
					if call.Custom != nil {
						p.issue("conflicting_chat_tool_type")
					}
				default:
					p.issue("unsupported_chat_tool_type")
					continue
				}
				nameKey := fmt.Sprintf("chat/%d/tool/%d/name", c.Index, idx)
				argsKey := fmt.Sprintf("chat/%d/tool/%d/%s", c.Index, idx, field)
				if full {
					target.Name, *targetValue = name, value
					delete(p.buffers, nameKey)
					delete(p.buffers, argsKey)
				} else {
					p.appendText(nameKey, &target.Name, name)
					p.appendText(argsKey, targetValue, value)
				}
			}
		}
	}
	return nil
}

// JSON handles a bounded non-streaming body. HTTP errors remain error captures
// and are never classified as completed conversations.
func (p *Parser) JSON(b []byte, status int) {
	if len(b) > p.maxBytes {
		p.err = errors.New("json_body_limit")
		return
	}
	if !utf8.Valid(b) {
		p.err = errors.New("invalid_utf8")
		return
	}
	var v map[string]json.RawMessage
	if json.Unmarshal(b, &v) != nil || v == nil {
		p.err = errors.New("invalid_json_body")
		return
	}
	if status >= 400 || nonNull(v["error"]) {
		p.result.Error = FilterJSON(b)
		p.result.Terminal = "http_error"
		return
	}
	if p.kind == "chat" {
		p.err = p.chat(v)
		p.chatDone = p.err == nil
		p.result.Terminal = "json"
		return
	}
	if p.kind == "anthropic" {
		p.err = p.anthropic("message", v)
		if p.err == nil {
			p.result.ProtocolComplete = len(p.items) > 0 && len(p.result.Error) == 0
		}
		p.result.Terminal = "json"
		return
	}
	if p.kind == "gemini" {
		p.err = p.gemini(v)
		p.result.Terminal = "json"
		return
	}
	p.info(v)
	p.result.Terminal = str(v["status"])
	p.result.ProtocolComplete = p.result.Terminal == "completed"
	p.err = p.output(v["output"], true)
}

func (p *Parser) Finish(stream bool) Result {
	if stream && !p.ended {
		if err := p.decoder.End(); p.err == nil {
			p.err = err
		}
	}
	p.ended = true
	if p.err != nil {
		p.issue(p.err.Error())
	}
	if p.kind == "chat" {
		p.result.ProtocolComplete = p.chatDone && len(p.items) > 0 && len(p.result.Error) == 0
		for _, i := range p.items {
			if i.FinishReason == "" || i.FinishReason == "length" || i.FinishReason == "content_filter" {
				p.result.ProtocolComplete = false
			}
		}
	}
	p.result.ParserComplete = len(p.result.Issues) == 0
	p.result.Items = make([]Item, 0, len(p.items))
	for _, i := range p.items {
		sort.Slice(i.Content, func(a, b int) bool { return i.Content[a].Index < i.Content[b].Index })
		sort.Slice(i.ToolCalls, func(a, b int) bool { return i.ToolCalls[a].Index < i.ToolCalls[b].Index })
		p.result.Items = append(p.result.Items, *i)
	}
	sort.Slice(p.result.Items, func(a, b int) bool { return p.result.Items[a].Index < p.result.Items[b].Index })
	return p.result
}

func str(b json.RawMessage) string { var s string; _ = json.Unmarshal(b, &s); return s }
func num(b json.RawMessage) int    { var n int; _ = json.Unmarshal(b, &n); return n }

func nonNull(b json.RawMessage) bool {
	return len(b) > 0 && !bytes.Equal(bytes.TrimSpace(b), []byte("null"))
}
