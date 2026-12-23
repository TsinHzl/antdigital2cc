package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
)

type fragments struct {
	id, name, args strings.Builder
}

type events struct {
	w       http.ResponseWriter
	failed  bool
	started bool
	hasText bool
	finish  string
	calls   map[int]*fragments
	usage   obj
}

func (s *events) emit(kind string, data obj) {
	if s.failed {
		return
	}
	data["type"] = kind
	raw, err := json.Marshal(data)
	if err == nil {
		_, err = fmt.Fprintf(s.w, "event: %s\ndata: %s\n\n", kind, raw)
	}
	if err != nil || http.NewResponseController(s.w).Flush() != nil {
		s.failed = true
	}
}

func stream(w http.ResponseWriter, r io.Reader, model string) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	s := events{w: w, calls: map[int]*fragments{}}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 4096), limit)
	var lines []string
	for sc.Scan() {
		line := sc.Text()
		if data, ok := strings.CutPrefix(line, "data:"); ok {
			lines = append(lines, strings.TrimPrefix(data, " "))
		}
		if line != "" || len(lines) == 0 {
			continue
		}
		data := strings.Join(lines, "\n")
		lines = nil
		if data == "[DONE]" {
			if s.end() == nil {
				return
			}
			break
		}
		if err := s.chunk(data, model); err != nil || s.failed {
			break
		}
	}
	log.Printf("流式响应中断：读取失败=%t 写入失败=%t", sc.Err() != nil, s.failed)
	s.emit("error", obj{"error": obj{"type": "api_error", "message": "MaaS 流中断或格式无效"}})
}

func (s *events) chunk(data, model string) error {
	var c completion
	if json.Unmarshal([]byte(data), &c) != nil || c.Error != nil || len(c.Choices) > 1 {
		return invalid
	}
	if c.Usage != nil {
		s.usage = c.usage()
	}
	if len(c.Choices) == 0 {
		return nil
	}
	if s.finish != "" {
		return invalid
	}
	if !s.started {
		if c.ID == "" {
			return invalid
		}
		s.started = true
		s.emit("message_start", obj{"message": c.message(model)})
	}
	d := c.Choices[0].Delta
	if d.Content != "" {
		if !s.hasText {
			s.hasText = true
			s.emit("content_block_start", obj{"index": 0, "content_block": obj{"type": "text", "text": ""}})
		}
		s.emit("content_block_delta", obj{"index": 0, "delta": obj{"type": "text_delta", "text": d.Content}})
	}
	for _, part := range d.Calls {
		if s.calls[part.Index] == nil {
			s.calls[part.Index] = &fragments{}
		}
		c := s.calls[part.Index]
		c.id.WriteString(part.ID)
		c.name.WriteString(part.Function.Name)
		c.args.WriteString(part.Function.Arguments)
	}
	s.finish = c.Choices[0].Finish
	return nil
}

func (s *events) end() error {
	calls := make([]call, len(s.calls))
	for i := range calls {
		if s.calls[i] == nil {
			return invalid
		}
		calls[i].ID = s.calls[i].id.String()
		calls[i].Function.Name = s.calls[i].name.String()
		calls[i].Function.Arguments = s.calls[i].args.String()
	}
	reason, tools, err := finish(s.finish, calls)
	if err != nil {
		return err
	}
	index := 0
	if s.hasText {
		s.emit("content_block_stop", obj{"index": index})
		index++
	}
	for _, tool := range tools {
		args := string(tool["input"].(json.RawMessage))
		tool["input"] = obj{}
		s.emit("content_block_start", obj{"index": index, "content_block": tool})
		s.emit("content_block_delta", obj{"index": index, "delta": obj{"type": "input_json_delta", "partial_json": args}})
		s.emit("content_block_stop", obj{"index": index})
		index++
	}
	if s.usage == nil {
		s.usage = obj{"output_tokens": 0}
	}
	s.emit("message_delta", obj{"delta": obj{"stop_reason": reason, "stop_sequence": nil}, "usage": s.usage})
	s.emit("message_stop", obj{})
	return nil
}
