package audit

import (
	"encoding/json"
	"testing"
)

func TestParseResponseSummaryAddsProtocolStateWithoutBlockingCapture(t *testing.T) {
	record := Record{
		Protocol:         "openai.responses",
		Stream:           true,
		RequestComplete:  true,
		ResponseComplete: true,
		Status:           200,
		ResponseBody:     []byte("data: {\"type\":\"response.completed\",\"response\":{\"id\":\"r1\",\"model\":\"m\",\"status\":\"completed\",\"output\":[]}}\n\n"),
	}
	parsed := parseResponseSummary(record)
	if parsed.ParserVersion != auditParserVersion || !parsed.ParserComplete || !parsed.ProtocolComplete || !parsed.ConversationComplete {
		t.Fatalf("unexpected parser state: %+v", parsed)
	}
	var summary map[string]any
	if err := json.Unmarshal(parsed.ResponseSummary, &summary); err != nil || summary["response_id"] != "r1" {
		t.Fatalf("unexpected response summary: %s", parsed.ResponseSummary)
	}
}

func TestParseResponseSummaryMarksTruncatedResponsePartial(t *testing.T) {
	record := Record{
		Protocol:          "openai.chat_completions",
		ResponseBody:      []byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"partial\"}}]}\n\n"),
		Stream:            true,
		RequestComplete:   true,
		ResponseComplete:  true,
		Status:            200,
		ResponseTruncated: true,
	}
	parsed := parseResponseSummary(record)
	if parsed.ParserComplete || parsed.ConversationComplete {
		t.Fatalf("truncated response was marked complete: %+v", parsed)
	}
}
