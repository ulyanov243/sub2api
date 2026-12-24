package audit

import (
	"encoding/json"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/plus/audit/protocol"
)

const auditParserVersion = "parser-v1"

func parseResponseSummary(record Record) (result Record) {
	result = record
	defer func() {
		if recover() != nil {
			result.Issues = appendUniqueIssue(result.Issues, "parser:parser_failed")
			result.ParserVersion = auditParserVersion
			result.ParserComplete = false
			result.ProtocolComplete = false
			result.ConversationComplete = false
		}
	}()
	kind := parserKind(record.Protocol)
	if kind == "" || len(record.ResponseBody) == 0 {
		return record
	}
	parser := protocol.NewParser(kind, 256*1024, 8*1024*1024)
	if record.Stream {
		parser.Write(record.ResponseBody)
	} else {
		parser.JSON(record.ResponseBody, record.Status)
	}
	parsed := parser.Finish(record.Stream)
	if record.ResponseTruncated {
		parsed.ParserComplete = false
		parsed.Issues = appendUniqueIssue(parsed.Issues, "response_body_truncated")
	}
	encoded, err := json.Marshal(parsed)
	if err != nil {
		return record
	}
	record.ParserVersion = auditParserVersion
	record.ResponseSummary = encoded
	record.ProtocolComplete = parsed.ProtocolComplete
	record.ParserComplete = parsed.ParserComplete
	record.ConversationComplete = record.RequestComplete && record.ResponseComplete && parsed.ProtocolComplete && parsed.ParserComplete && record.Status < 400
	for _, issue := range parsed.Issues {
		record.Issues = appendUniqueIssue(record.Issues, "parser:"+issue)
	}
	return record
}

func parserKind(protocolName string) string {
	switch {
	case strings.Contains(protocolName, "chat_completions"):
		return "chat"
	case strings.Contains(protocolName, "responses"):
		return "responses"
	case strings.Contains(protocolName, "anthropic"):
		return "anthropic"
	case strings.Contains(protocolName, "gemini"):
		return "gemini"
	default:
		return ""
	}
}

func appendUniqueIssue(issues []string, issue string) []string {
	for _, existing := range issues {
		if existing == issue {
			return issues
		}
	}
	return append(issues, issue)
}
