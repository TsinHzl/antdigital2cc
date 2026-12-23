package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
)

type obj = map[string]any

type request struct {
	Model         string
	MaxTokens     int `json:"max_tokens"`
	Stream        bool
	System        json.RawMessage
	Temperature   *float64
	TopP          *float64 `json:"top_p"`
	StopSequences []string `json:"stop_sequences"`
	Messages      []struct {
		Role    string
		Content json.RawMessage
	}
	Tools []struct {
		Type, Name, Description string
		Schema                  json.RawMessage `json:"input_schema"`
	}
	Choice *struct {
		Type, Name string
		Serial     bool `json:"disable_parallel_tool_use"`
	} `json:"tool_choice"`
}

type block struct {
	Type, Text, ID, Name string
	Thinking             string
	Input, Content       json.RawMessage
	Ref                  string `json:"tool_use_id"`
	IsError              bool   `json:"is_error"`
	Source               *struct {
		Type, Data string
		MediaType  string `json:"media_type"`
	}
}

var invalid = errors.New("消息或工具格式无效")

func (b block) imagePart() (obj, error) {
	s := b.Source
	if s == nil || s.Type != "base64" || s.Data == "" {
		return nil, errors.New("图片需要非空的 Base64 数据，不支持外部链接")
	}
	switch s.MediaType {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
	default:
		return nil, errors.New("图片仅支持 PNG、JPEG、GIF 和 WebP")
	}
	raw, err := base64.StdEncoding.Strict().DecodeString(s.Data)
	if err != nil || strings.ContainsAny(s.Data, "\r\n") || http.DetectContentType(raw) != s.MediaType {
		return nil, errors.New("图片 Base64 编码无效或文件头与声明格式不符")
	}
	return obj{"type": "image_url", "image_url": obj{"url": "data:" + s.MediaType + ";base64," + s.Data}}, nil
}

func blocks(raw json.RawMessage) ([]block, error) {
	if len(raw) > 0 && raw[0] == '"' {
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return nil, invalid
		}
		return []block{{Type: "text", Text: s}}, nil
	}
	var parts []block
	if json.Unmarshal(raw, &parts) != nil || parts == nil {
		return nil, invalid
	}
	return parts, nil
}

func text(raw json.RawMessage) (string, error) {
	parts, err := blocks(raw)
	if err != nil {
		return "", err
	}
	return blockText(parts)
}

func blockText(parts []block) (string, error) {
	var lines []string
	for _, b := range parts {
		if b.Type != "text" {
			return "", invalid
		}
		lines = append(lines, b.Text)
	}
	return strings.Join(lines, "\n"), nil
}

func (in request) convert() ([]byte, error) {
	if strings.TrimSpace(in.Model) == "" || in.MaxTokens < 1 || len(in.Messages) == 0 {
		return nil, errors.New("需要 model、正整数 max_tokens 和非空 messages")
	}
	messages, err := in.history()
	if err != nil {
		return nil, err
	}
	out := obj{"model": in.Model, "messages": messages, "max_tokens": in.MaxTokens, "stream": in.Stream}
	if in.Stream {
		out["stream_options"] = obj{"include_usage": true}
	}
	if in.Temperature != nil {
		out["temperature"] = *in.Temperature
	}
	if in.TopP != nil {
		out["top_p"] = *in.TopP
	}
	if len(in.StopSequences) > 0 {
		out["stop"] = in.StopSequences
	}
	if err := in.tools(out); err != nil {
		return nil, err
	}
	return json.Marshal(out)
}

func (in request) tools(out obj) error {
	var tools []obj
	for _, t := range in.Tools {
		if t.Name == "" || len(t.Schema) == 0 || t.Schema[0] != '{' || (t.Type != "" && t.Type != "custom") {
			return invalid
		}
		fn := obj{"name": t.Name, "description": t.Description, "parameters": t.Schema}
		tools = append(tools, obj{"type": "function", "function": fn})
	}
	if len(tools) > 0 {
		out["tools"] = tools
	}
	if c := in.Choice; c != nil {
		switch c.Type {
		case "auto", "none":
			out["tool_choice"] = c.Type
		case "any":
			if len(tools) == 0 {
				return invalid
			}
			out["tool_choice"] = "required"
		case "tool":
			found := false
			for _, t := range in.Tools {
				if t.Name == c.Name {
					found = true
					break
				}
			}
			if !found {
				return invalid
			}
			out["tool_choice"] = obj{"type": "function", "function": obj{"name": c.Name}}
		default:
			return invalid
		}
		if c.Serial {
			out["parallel_tool_calls"] = false
		}
	}
	return nil
}

func (in request) history() ([]obj, error) {
	var messages []obj
	if len(in.System) > 0 {
		s, err := text(in.System)
		if err != nil {
			return nil, err
		}
		messages = append(messages, obj{"role": "system", "content": s})
	}
	pending := map[string]bool{}
	for _, m := range in.Messages {
		parts, err := blocks(m.Content)
		if err != nil || len(parts) == 0 {
			return nil, invalid
		}
		switch m.Role {
		case "system":
			s, err := blockText(parts)
			if err != nil || len(pending) != 0 {
				return nil, invalid
			}
			messages = append(messages, obj{"role": "system", "content": s})
		case "assistant":
			if len(pending) != 0 {
				return nil, invalid
			}
			msg, err := assistant(parts, pending)
			if err != nil {
				return nil, err
			}
			messages = append(messages, msg)
		case "user":
			rows, err := user(parts, pending)
			if err != nil {
				return nil, err
			}
			messages = append(messages, rows...)
		default:
			return nil, invalid
		}
	}
	if len(pending) != 0 {
		return nil, invalid
	}
	return messages, nil
}

func assistant(parts []block, pending map[string]bool) (obj, error) {
	var lines []string
	var calls []obj
	var thinking strings.Builder
	for _, b := range parts {
		switch b.Type {
		case "thinking":
			thinking.WriteString(b.Thinking)
		case "text":
			lines = append(lines, b.Text)
		case "tool_use":
			if b.ID == "" || b.Name == "" || pending[b.ID] || len(b.Input) == 0 || b.Input[0] != '{' {
				return nil, invalid
			}
			pending[b.ID] = true
			fn := obj{"name": b.Name, "arguments": string(b.Input)}
			calls = append(calls, obj{"id": b.ID, "type": "function", "function": fn})
		default:
			return nil, invalid
		}
	}
	m := obj{"role": "assistant", "content": strings.Join(lines, "\n")}
	if thinking.Len() > 0 {
		m["reasoning_content"] = thinking.String()
	}
	if len(calls) != 0 {
		m["tool_calls"] = calls
	}
	return m, nil
}

func messageContent(parts []block, prefix string) (any, error) {
	if !slices.ContainsFunc(parts, func(b block) bool { return b.Type == "image" }) {
		s, err := blockText(parts)
		if err != nil {
			return nil, err
		}
		return prefix + s, nil
	}
	var content []obj
	if prefix != "" {
		content = append(content, obj{"type": "text", "text": prefix})
	}
	for _, b := range parts {
		switch b.Type {
		case "text":
			content = append(content, obj{"type": "text", "text": b.Text})
		case "image":
			image, err := b.imagePart()
			if err != nil {
				return nil, err
			}
			content = append(content, image)
		default:
			return nil, invalid
		}
	}
	return content, nil
}

func user(parts []block, pending map[string]bool) ([]obj, error) {
	var rows []obj
	for len(parts) > 0 && parts[0].Type == "tool_result" {
		b := parts[0]
		if !pending[b.Ref] {
			return nil, invalid
		}
		var result []block
		if len(b.Content) > 0 {
			var err error
			result, err = blocks(b.Content)
			if err != nil {
				return nil, err
			}
		}
		prefix := ""
		if b.IsError {
			prefix = "Tool error: "
		}
		content, err := messageContent(result, prefix)
		if err != nil {
			return nil, err
		}
		delete(pending, b.Ref)
		rows = append(rows, obj{"role": "tool", "tool_call_id": b.Ref, "content": content})
		parts = parts[1:]
	}
	if len(parts) > 0 {
		if len(pending) != 0 {
			return nil, invalid
		}
		content, err := messageContent(parts, "")
		if err != nil {
			return nil, err
		}
		rows = append(rows, obj{"role": "user", "content": content})
	}
	return rows, nil
}

type call struct {
	Index    *int
	ID       string
	Function struct{ Name, Arguments string }
}

type content struct {
	Content   string
	Reasoning string `json:"reasoning_content"`
	Calls     []call `json:"tool_calls"`
}

type completion struct {
	ID      string
	Error   *json.RawMessage
	Choices []struct {
		Message *content
		Delta   content
		Finish  string `json:"finish_reason"`
	}
	Usage *struct {
		Input  int `json:"prompt_tokens"`
		Output int `json:"completion_tokens"`
	}
}

func (c completion) usage() obj {
	if c.Usage == nil {
		return obj{"input_tokens": 0, "output_tokens": 0}
	}
	return obj{"input_tokens": c.Usage.Input, "output_tokens": c.Usage.Output}
}

func (c completion) message(model string) obj {
	return obj{"type": "message", "id": c.ID, "role": "assistant", "model": model,
		"content": []obj{}, "stop_reason": nil, "stop_sequence": nil, "usage": c.usage()}
}

func finish(reason string, calls []call) (string, []obj, error) {
	if reason == "length" {
		return "max_tokens", nil, nil
	}
	if reason == "stop" && len(calls) == 0 {
		return "end_turn", nil, nil
	}
	if (reason != "tool_calls" && reason != "stop") || len(calls) == 0 {
		return "", nil, invalid
	}
	var tools []obj
	seen := map[string]bool{}
	for _, c := range calls {
		args := strings.TrimSpace(c.Function.Arguments)
		if c.ID == "" || seen[c.ID] || c.Function.Name == "" || !strings.HasPrefix(args, "{") || !json.Valid([]byte(args)) {
			return "", nil, invalid
		}
		seen[c.ID] = true
		tools = append(tools, obj{"type": "tool_use", "id": c.ID, "name": c.Function.Name, "input": json.RawMessage(args)})
	}
	return "tool_use", tools, nil
}

func thinkingBlock(value string) obj {
	return obj{"type": "thinking", "thinking": value, "signature": ""}
}

func response(raw []byte, model string) (obj, error) {
	var c completion
	if json.Unmarshal(raw, &c) != nil || c.ID == "" || len(c.Choices) != 1 || c.Error != nil {
		return nil, invalid
	}
	choice := c.Choices[0]
	if choice.Message == nil {
		return nil, invalid
	}
	reason, tools, err := finish(choice.Finish, choice.Message.Calls)
	if err != nil {
		return nil, err
	}
	var parts []obj
	if choice.Message.Reasoning != "" {
		parts = append(parts, thinkingBlock(choice.Message.Reasoning))
	}
	if s := choice.Message.Content; s != "" || (len(parts) == 0 && len(tools) == 0) {
		parts = append(parts, obj{"type": "text", "text": s})
	}
	msg := c.message(model)
	msg["content"], msg["stop_reason"] = append(parts, tools...), reason
	return msg, nil
}
