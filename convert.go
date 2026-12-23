package main

import (
	"encoding/json"
	"errors"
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
}

var invalid = errors.New("消息或工具格式无效，仅支持文本与客户端工具")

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

func user(parts []block, pending map[string]bool) ([]obj, error) {
	var rows []obj
	var lines []string
	for _, b := range parts {
		switch b.Type {
		case "text":
			if len(pending) != 0 {
				return nil, invalid
			}
			lines = append(lines, b.Text)
		case "tool_result":
			if !pending[b.Ref] {
				return nil, invalid
			}
			delete(pending, b.Ref)
			s := ""
			if len(b.Content) > 0 {
				var err error
				s, err = text(b.Content)
				if err != nil {
					return nil, err
				}
			}
			if b.IsError {
				s = "Tool error: " + s
			}
			rows = append(rows, obj{"role": "tool", "tool_call_id": b.Ref, "content": s})
		default:
			return nil, invalid
		}
	}
	if len(lines) != 0 {
		rows = append(rows, obj{"role": "user", "content": strings.Join(lines, "\n")})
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
