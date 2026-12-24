package protocol

import (
	"encoding/json"
	"strings"
	"testing"
)

func protocolEvent(value string) string { return "data: " + value + "\n\n" }

func TestResponsesParserHandlesFragmentedSSEAndDoneSnapshots(t *testing.T) {
	stream := protocolEvent(`{"type":"response.output_item.added","output_index":0,"item":{"id":"msg_1","type":"message","role":"assistant","content":[]}}`) +
		protocolEvent(`{"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"你好"}`) +
		protocolEvent(`{"type":"response.output_text.done","output_index":0,"content_index":0,"text":"你好"}`) +
		protocolEvent(`{"type":"response.completed","response":{"id":"resp_1","model":"test","status":"completed","output":[{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"output_text","text":"你好"}]}]}}`)
	parser := NewParser("responses", 4096, 1<<20)
	for _, b := range []byte(stream) {
		parser.Write([]byte{b})
	}
	result := parser.Finish(true)
	if !result.ParserComplete || !result.ProtocolComplete || len(result.Items) != 1 || result.Items[0].Content[0].Text != "你好" {
		t.Fatalf("unexpected result: %+v", result)
	}
}

func TestChatParserAggregatesChoicesAndToolArguments(t *testing.T) {
	stream := protocolEvent(`{"id":"chat1","model":"test","choices":[{"index":0,"delta":{"content":"hi","tool_calls":[{"index":0,"id":"call1","type":"function","function":{"name":"calc","arguments":"{"}}]},"finish_reason":null}]}`) +
		protocolEvent(`{"choices":[{"index":0,"delta":{"content":"!","tool_calls":[{"index":0,"function":{"arguments":"\"x\":1}"}}]},"finish_reason":"tool_calls"}]}`) +
		protocolEvent(`[DONE]`)
	parser := NewParser("chat", 4096, 1<<20)
	parser.Write([]byte(stream))
	result := parser.Finish(true)
	if !result.ParserComplete || !result.ProtocolComplete || len(result.Items) != 1 {
		t.Fatalf("unexpected result: %+v", result)
	}
	if got := result.Items[0].Content[0].Text; got != "hi!" {
		t.Fatalf("content = %q", got)
	}
	if got := result.Items[0].ToolCalls[0].Arguments; got != `{"x":1}` {
		t.Fatalf("arguments = %q", got)
	}
}

func TestParserPreservesErrorJSON(t *testing.T) {
	parser := NewParser("responses", 4096, 1<<20)
	parser.JSON([]byte(`{"error":{"message":"quota"}}`), 429)
	result := parser.Finish(false)
	if result.ProtocolComplete || !result.ParserComplete {
		t.Fatalf("unexpected error result: %+v", result)
	}
	var payload map[string]any
	if err := json.Unmarshal(result.Error, &payload); err != nil || payload["error"].(map[string]any)["message"] != "quota" {
		t.Fatalf("error payload was not preserved: %s", result.Error)
	}
	if strings.Contains(string(result.Error), "authorization") {
		t.Fatal("unexpected credential field in synthetic payload")
	}
}

func TestAnthropicParserHandlesMessageJSON(t *testing.T) {
	parser := NewParser("anthropic", 4096, 1<<20)
	parser.JSON([]byte(`{"id":"msg_1","model":"claude-test","content":[{"type":"text","text":"hello"}],"stop_reason":"end_turn"}`), 200)
	result := parser.Finish(false)
	if !result.ParserComplete || !result.ProtocolComplete || result.ResponseID != "msg_1" || len(result.Items) != 1 {
		t.Fatalf("unexpected result: %+v", result)
	}
}

func TestAnthropicParserHandlesStreamingMessage(t *testing.T) {
	stream := protocolEvent(`{"type":"message_start","message":{"id":"msg_1","model":"claude-test"}}`) +
		protocolEvent(`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`) +
		protocolEvent(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hello"}}`) +
		protocolEvent(`{"type":"message_delta","delta":{"stop_reason":"end_turn"}}`) +
		protocolEvent(`{"type":"message_stop"}`)
	parser := NewParser("anthropic", 4096, 1<<20)
	parser.Write([]byte(stream))
	result := parser.Finish(true)
	if !result.ParserComplete || !result.ProtocolComplete || len(result.Items) != 1 || result.Items[0].Content[0].Text != "hello" {
		t.Fatalf("unexpected result: %+v", result)
	}
}

func TestGeminiParserHandlesCandidateJSON(t *testing.T) {
	parser := NewParser("gemini", 4096, 1<<20)
	parser.JSON([]byte(`{"responseId":"gem_1","modelVersion":"gemini-test","candidates":[{"content":{"role":"model","parts":[{"text":"hello"}]},"finishReason":"STOP"}]}`), 200)
	result := parser.Finish(false)
	if !result.ParserComplete || !result.ProtocolComplete || result.ResponseID != "gem_1" || len(result.Items) != 1 {
		t.Fatalf("unexpected result: %+v", result)
	}
}

func TestResponsesReasoningSummaryIsMarkedIncomplete(t *testing.T) {
	parser := NewParser("responses", 4096, 1<<20)
	parser.Write([]byte(protocolEvent(`{"type":"response.reasoning_summary_text.delta","output_index":0,"content_index":0,"delta":"thinking"}`)))
	result := parser.Finish(true)
	if result.ParserComplete || !strings.Contains(strings.Join(result.Issues, ","), "reasoning_summary_unsupported") {
		t.Fatalf("reasoning gap was not recorded: %+v", result)
	}
}
