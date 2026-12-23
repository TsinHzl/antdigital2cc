package main

import (
	"bufio"
	"context"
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
	index   int
	active  string
	preview bool
	buffer  strings.Builder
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

func stream(ctx context.Context, w http.ResponseWriter, r io.Reader, model string, preview bool) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	s := events{w: w, preview: preview, calls: map[int]*fragments{}}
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
	if ctx.Err() != nil {
		return
	}
	if !s.started {
		w.Header().Del("Cache-Control")
		fail(w, 502, "MaaS 流中断或格式无效")
		return
	}
	log.Printf("流式响应中断：读取失败=%t 写入失败=%t", sc.Err() != nil, s.failed)
	s.emit("error", obj{"error": obj{"type": "api_error", "message": "MaaS 流中断或格式无效"}})
}

const (
	thinkingDim   = "\x1b[2;3m"
	thinkingReset = "\x1b[0m"
)

func (s *events) thinkingPreview(value string) string {
	var out strings.Builder
	if s.buffer.Len() == 0 {
		out.WriteString(thinkingDim + "💭 Thinking" + thinkingReset + "\n")
	}
	lineStart := s.buffer.Len() == 0 || strings.HasSuffix(s.buffer.String(), "\n")
	s.buffer.WriteString(value)
	for _, ch := range value {
		if (ch < ' ' && ch != '\n' && ch != '\t') || (ch >= 0x7f && ch <= 0x9f) {
			continue
		}
		if ch == '\n' {
			if !lineStart {
				out.WriteString(thinkingReset)
			}
			out.WriteByte('\n')
			lineStart = true
			continue
		}
		if lineStart {
			out.WriteString(thinkingDim)
			lineStart = false
		}
		out.WriteRune(ch)
	}
	return out.String()
}

func (s *events) closeBlock() {
	if s.active == "" {
		return
	}
	if s.active == "thinking" && s.preview {
		if !strings.HasSuffix(s.buffer.String(), "\n") {
			s.emit("content_block_delta", obj{"index": s.index, "delta": obj{"type": "text_delta", "text": thinkingReset}})
		}
		// Claude Code 在 stop 前用同索引的原生块替换临时文本预览。
		s.emit("content_block_start", obj{"index": s.index, "content_block": thinkingBlock("")})
		s.emit("content_block_delta", obj{"index": s.index, "delta": obj{
			"type": "thinking_delta", "thinking": s.buffer.String(),
		}})
		s.buffer.Reset()
	}
	s.emit("content_block_stop", obj{"index": s.index})
	s.index++
	s.active = ""
}

func (s *events) appendBlock(kind, value string) {
	if value == "" {
		return
	}
	start := s.active != kind
	if start {
		s.closeBlock()
		s.active = kind
	}
	if kind == "thinking" && s.preview {
		kind = "text"
		value = s.thinkingPreview(value)
	}
	if start {
		block := obj{"type": "text", "text": ""}
		if kind == "thinking" {
			block = thinkingBlock("")
		}
		s.emit("content_block_start", obj{"index": s.index, "content_block": block})
	}
	s.emit("content_block_delta", obj{"index": s.index, "delta": obj{"type": kind + "_delta", kind: value}})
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
	d := c.Choices[0].Delta
	for _, part := range d.Calls {
		if part.Index == nil || *part.Index < 0 {
			return invalid
		}
	}
	if !s.started {
		if c.ID == "" {
			return invalid
		}
		s.started = true
		s.emit("message_start", obj{"message": c.message(model)})
	}
	s.appendBlock("thinking", d.Reasoning)
	s.appendBlock("text", d.Content)
	if len(d.Calls) > 0 || c.Choices[0].Finish != "" {
		s.closeBlock()
	}
	for _, part := range d.Calls {
		i := *part.Index
		if s.calls[i] == nil {
			s.calls[i] = &fragments{}
		}
		frag := s.calls[i]
		frag.id.WriteString(part.ID)
		frag.name.WriteString(part.Function.Name)
		frag.args.WriteString(part.Function.Arguments)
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
	index := s.index
	if index == 0 && len(tools) == 0 {
		s.emit("content_block_start", obj{"index": 0, "content_block": obj{"type": "text", "text": ""}})
		s.emit("content_block_stop", obj{"index": 0})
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
