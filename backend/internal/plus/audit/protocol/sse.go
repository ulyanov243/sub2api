package protocol

import (
	"bytes"
	"errors"
)

// SSEDecoder accepts arbitrary byte fragments, including fragments inside UTF-8
// characters. It only decodes JSON after a whole event has arrived.
type SSEDecoder struct {
	limit      int
	line, data []byte
	event      string
	size       int
	afterCR    bool
	firstLine  bool
	onEvent    func(string, []byte) error
	err        error
}

func NewSSEDecoder(limit int, onEvent func(string, []byte) error) *SSEDecoder {
	return &SSEDecoder{limit: limit, onEvent: onEvent, firstLine: true}
}

func (s *SSEDecoder) Write(p []byte) (int, error) {
	if s.err != nil {
		return len(p), s.err
	}
	for _, b := range p {
		if s.afterCR {
			s.afterCR = false
			if b == '\n' {
				continue
			}
		}
		if b == '\r' || b == '\n' {
			s.err = s.endLine()
			s.afterCR = b == '\r'
			if s.err != nil {
				return len(p), s.err
			}
			continue
		}
		s.size++
		if s.size > s.limit {
			s.line, s.data = nil, nil
			s.err = errors.New("sse_event_limit")
			return len(p), s.err
		}
		s.line = append(s.line, b)
	}
	return len(p), nil
}

func (s *SSEDecoder) endLine() error {
	line := s.line
	s.line = nil
	if s.firstLine {
		line = bytes.TrimPrefix(line, []byte{0xef, 0xbb, 0xbf})
		s.firstLine = false
	}
	if len(line) == 0 {
		var err error
		if len(s.data) > 0 {
			err = s.onEvent(s.event, s.data[:len(s.data)-1])
		}
		s.data, s.event, s.size = nil, "", 0
		return err
	}
	if line[0] == ':' {
		s.size -= len(line)
		return nil
	}
	field, value, _ := bytes.Cut(line, []byte(":"))
	value = bytes.TrimPrefix(value, []byte(" "))
	switch string(field) {
	case "data":
		s.data = append(s.data, value...)
		s.data = append(s.data, '\n')
	case "event":
		s.event = string(value)
	}
	// Count data separators as well as the line bytes to bound empty data lines.
	s.size++
	if s.size > s.limit {
		return errors.New("sse_event_limit")
	}
	return nil
}

func (s *SSEDecoder) End() error {
	if s.err != nil {
		return s.err
	}
	// An event without its terminating blank line is not dispatched by SSE.
	if len(s.line) != 0 || len(s.data) != 0 || s.event != "" {
		return errors.New("sse_unterminated_event")
	}
	return nil
}
