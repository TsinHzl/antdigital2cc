package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"testing"
	"time"
)

const prompt = `{"model":"custom-model","max_tokens":100,"stream":true,"messages":[{"role":"user","content":"hello"}]}`

func serve(t *testing.T, upstream http.HandlerFunc) string {
	t.Helper()
	back := httptest.NewServer(upstream)
	t.Cleanup(back.Close)
	front := httptest.NewServer(proxy(back.URL, "local", "remote"))
	t.Cleanup(front.Close)
	return front.URL
}

func send(t *testing.T, base, path, body, key string) *http.Response {
	t.Helper()
	method := "POST"
	if body == "" {
		method = "GET"
	}
	r, err := http.NewRequest(method, base+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(key, "Bearer ") {
		r.Header.Set("Authorization", key)
	} else {
		r.Header.Set("X-Api-Key", key)
	}
	r.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(r)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func read(t *testing.T, r io.Reader) string {
	t.Helper()
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestMessages(t *testing.T) {
	base := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.RequestURI != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer remote" || r.Header.Get("X-Api-Key") != "" {
			t.Error("wrong upstream route or credential")
		}
		var in struct {
			Model      string
			Messages   []map[string]any
			Tools      []map[string]any
			ToolChoice string `json:"tool_choice"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			t.Error(err)
			return
		}
		m := in.Messages
		if in.Model != "custom-model" || len(m) != 6 || m[0]["content"] != "rules" || m[2]["tool_calls"] == nil ||
			m[3]["tool_call_id"] != "y" || m[4]["tool_call_id"] != "x" || m[4]["content"] != "ok" ||
			m[5]["content"] != "continue" || len(in.Tools) != 1 || in.Tools[0]["function"] == nil || in.ToolChoice != "required" {
			t.Errorf("wrong conversion: %+v", in)
		}
		io.WriteString(w, `{"id":"a","choices":[{"message":{"content":"test","tool_calls":[{"id":"z","function":{"name":"run","arguments":"{\"n\":1}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":7,"completion_tokens":2}}`)
	})
	body := `{"model":"custom-model","max_tokens":10,"system":[{"type":"text","text":"rules"}],
	"tools":[{"name":"run","input_schema":{"type":"object"}}],"tool_choice":{"type":"any"},
	"messages":[{"role":"user","content":"start"},{"role":"assistant","content":[
	{"type":"tool_use","id":"x","name":"run","input":{}},{"type":"tool_use","id":"y","name":"run","input":{}}]},
	{"role":"user","content":[{"type":"tool_result","tool_use_id":"y","content":"done"},
	{"type":"tool_result","tool_use_id":"x","content":[{"type":"text","text":"ok"}]},{"type":"text","text":"continue"}]}]}`
	resp := send(t, base, "/v1/messages?beta=true", body, "local")
	got := read(t, resp.Body)
	for _, want := range []string{`"stop_reason":"tool_use"`, `"input":{"n":1}`, `"id":"z"`, `"input_tokens":7`, `"text":"test"`} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %s in %s", want, got)
		}
	}
}

func TestUserImages(t *testing.T) {
	const red = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAIAAACQd1PeAAAADElEQVR4nGP4z8AAAAMBAQDJ/pLvAAAAAElFTkSuQmCC"
	const blue = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAIAAACQd1PeAAAADElEQVR4nGNgYPgPAAEDAQAIicLsAAAAAElFTkSuQmCC"
	const image = `{"type":"image","source":{"type":"base64","media_type":"image/png","data":"%s"}}`
	const prefix = "data:image/png;base64,"
	body := fmt.Sprintf(`{"model":"custom-model","max_tokens":100,"stream":true,"messages":[
		{"role":"user","content":[`+image+`,{"type":"text","text":"compare"},`+image+`]},
		{"role":"assistant","content":"red and blue"},
		{"role":"user","content":[{"type":"text","text":"which"},{"type":"text","text":"first?"}]}]}`, red, blue)
	base := serve(t, func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Model    string
			Stream   bool
			Messages []obj
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			t.Error(err)
			return
		}
		want := []obj{
			{"role": "user", "content": []any{
				obj{"type": "image_url", "image_url": obj{"url": prefix + red}},
				obj{"type": "text", "text": "compare"},
				obj{"type": "image_url", "image_url": obj{"url": prefix + blue}},
			}},
			{"role": "assistant", "content": "red and blue"},
			{"role": "user", "content": "which\nfirst?"},
		}
		if !in.Stream || in.Model != "custom-model" || !reflect.DeepEqual(in.Messages, want) {
			t.Error("unexpected image order, text history, model or stream flag")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, first+"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	})
	resp := send(t, base, "/v1/messages", body, "local")
	if resp.StatusCode != 200 || !strings.Contains(read(t, resp.Body), "message_stop") {
		t.Fatalf("image stream failed: %d", resp.StatusCode)
	}
}

func TestInvalidUserImages(t *testing.T) {
	base := serve(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("invalid image reached upstream")
	})
	for _, source := range []string{
		`{"type":"url","url":"https://example.invalid/image.png"}`,
		`{"type":"base64","media_type":"image/png","data":"%%%invalid"}`,
		`{"type":"base64","media_type":"image/jpeg","data":"iVBORw0KGgo="}`,
		`{"type":"base64","media_type":"text/plain","data":"aGk="}`,
	} {
		body := strings.Replace(prompt, `"hello"`, `[{"type":"image","source":`+source+`}]`, 1)
		resp := send(t, base, "/v1/messages", body, "local")
		if resp.StatusCode != 400 || !strings.Contains(read(t, resp.Body), "图片") {
			t.Errorf("expected image error, got %d", resp.StatusCode)
		}
	}
}

func TestToolImages(t *testing.T) {
	const png = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAIAAACQd1PeAAAADElEQVR4nGP4z8AAAAMBAQDJ/pLvAAAAAElFTkSuQmCC"
	const image = `{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + png + `"}}`
	const body = `{"model":"custom-model","max_tokens":100,"messages":[
		{"role":"user","content":"inspect"},
		{"role":"assistant","content":[
			{"type":"tool_use","id":"a","name":"Read","input":{}},
			{"type":"tool_use","id":"b","name":"Read","input":{}}]},
		{"role":"user","content":[
			{"type":"tool_result","tool_use_id":"b","content":[` + image + `]},
			{"type":"tool_result","tool_use_id":"a","is_error":true,"content":[
				{"type":"text","text":"before"},` + image + `,{"type":"text","text":"after"}]},
			{"type":"text","text":"continue"}]}]}`
	base := serve(t, func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Messages []obj }
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			t.Error(err)
			return
		}
		pic := obj{"type": "image_url", "image_url": obj{"url": "data:image/png;base64," + png}}
		want := []obj{
			{"role": "tool", "tool_call_id": "b", "content": []any{pic}},
			{"role": "tool", "tool_call_id": "a", "content": []any{
				obj{"type": "text", "text": "Tool error: "},
				obj{"type": "text", "text": "before"}, pic, obj{"type": "text", "text": "after"},
			}},
			{"role": "user", "content": "continue"},
		}
		if len(in.Messages) != 5 || !reflect.DeepEqual(in.Messages[2:], want) {
			t.Error("incorrect tool result IDs, image order or error marker")
		}
		io.WriteString(w, `{"id":"s","choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`)
	})
	resp := send(t, base, "/v1/messages", body, "local")
	if resp.StatusCode != 200 {
		t.Fatalf("tool images: %d %s", resp.StatusCode, read(t, resp.Body))
	}
	bad := strings.Replace(body, png, "%%%invalid", 1)
	resp = send(t, base, "/v1/messages", bad, "local")
	if resp.StatusCode != 400 || !strings.Contains(read(t, resp.Body), "图片") {
		t.Errorf("expected invalid tool image error, got %d", resp.StatusCode)
	}
}

func TestMidConversationSystem(t *testing.T) {
	base := serve(t, func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Model    string
			Messages []struct{ Role, Content string }
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			t.Error(err)
			return
		}
		m := in.Messages
		if in.Model != "deepseek-v4.1-flash-1214" || len(m) != 3 ||
			m[0].Role != "system" || m[0].Content != "rules" ||
			m[1].Role != "user" || m[1].Content != "hi" ||
			m[2].Role != "system" || m[2].Content != "reminder" {
			t.Errorf("unexpected upstream request: %+v", in)
		}
		io.WriteString(w, `{"id":"s","choices":[{"message":{"content":"hello"},"finish_reason":"stop"}]}`)
	})
	body := `{"model":"deepseek-v4.1-flash-1214","max_tokens":100,"system":"rules","messages":[
		{"role":"user","content":[{"type":"text","text":"hi"}]},
		{"role":"system","content":[{"type":"text","text":"reminder"}]}]}`
	resp := send(t, base, "/v1/messages?beta=true", body, "local")
	got := read(t, resp.Body)
	if resp.StatusCode != 200 || !strings.Contains(got, `"text":"hello"`) {
		t.Fatalf("status %d: %s", resp.StatusCode, got)
	}
}

func TestModelsAndErrors(t *testing.T) {
	base := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer remote" || r.Header.Get("X-Api-Key") != "" {
			t.Error("wrong upstream credential")
		}
		switch r.RequestURI {
		case "/v1/models?limit=2":
			io.WriteString(w, `{"data":[{"id":"custom-model"}],"has_more":false}`)
		case "/v1/chat/completions":
			http.Error(w, "secret", 429)
		default:
			t.Errorf("unexpected request %s", r.RequestURI)
		}
	})
	for _, tc := range []struct {
		path, body, key, want string
		status                int
	}{
		{"/v1/models?apiKey=no&limit=2", "", "local", "custom-model", 200},
		{"/v1/models?limit=2", "", "Bearer local", "custom-model", 200},
		{"/v1/models", "", "Bearer bad", "authentication_error", 401},
		{"/v1/messages", strings.Repeat("a", limit+1), "local", "request_too_large", 413},
		{"/v1/models", "", "bad", "authentication_error", 401},
		{"/v1/messages", `{}`, "local", "invalid_request_error", 400},
		{"/v1/messages", `{"model":"m","max_tokens":10,"messages":[{"role":"system","content":[{"type":"image"}]}]}`, "local", "invalid_request_error", 400},
		{"/v1/messages", strings.Replace(prompt, `"hello"`, `[{"type":"image"}]`, 1), "local", "invalid_request_error", 400},
		{"/v1/messages", prompt, "local", "rate_limit_error", 429},
	} {
		resp := send(t, base, tc.path, tc.body, tc.key)
		got := read(t, resp.Body)
		if resp.StatusCode != tc.status || !strings.Contains(got, tc.want) || strings.Contains(got, "secret") {
			t.Errorf("%s: %d %s", tc.path, resp.StatusCode, got)
		}
	}
}

const first = "data: {\"id\":\"s\",\"choices\":[{\"delta\":{\"content\":\"hello\"}}]}\r\n\r\n"

func TestUpstreamStatus(t *testing.T) {
	for _, tc := range []struct {
		upstream, status int
		retry            string
	}{
		{302, 502, ""}, {500, 500, ""}, {429, 429, "12"}, {503, 503, "12"},
	} {
		t.Run(http.StatusText(tc.upstream), func(t *testing.T) {
			base := serve(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/chat/completions" {
					t.Error("followed redirect")
					w.WriteHeader(500)
					return
				}
				w.Header().Set("Retry-After", "12")
				w.Header().Set("Location", "/unexpected")
				http.Error(w, "secret", tc.upstream)
			})
			resp := send(t, base, "/v1/messages", prompt, "local")
			body := read(t, resp.Body)
			if resp.StatusCode != tc.status || resp.Header.Get("Retry-After") != tc.retry ||
				resp.Header.Get("Location") != "" || strings.Contains(body, "secret") {
				t.Fatalf("got %d %v %s", resp.StatusCode, resp.Header, body)
			}
		})
	}
}

func TestForcedChoice(t *testing.T) {
	base := serve(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("invalid choice reached upstream")
	})
	for _, extra := range []string{
		`"tool_choice":{"type":"any"}`,
		`"tools":[{"name":"run","input_schema":{}}],"tool_choice":{"type":"tool","name":"missing"}`,
	} {
		body := strings.TrimSuffix(prompt, "}") + "," + extra + "}"
		if resp := send(t, base, "/v1/messages", body, "local"); resp.StatusCode != 400 {
			t.Errorf("got %d for %s", resp.StatusCode, extra)
		}
	}
}

func TestUpstreamMessages(t *testing.T) {
	const ok = `{"id":"s","error":null,"choices":[{"message":{"content":"hello"},"finish_reason":"stop"}]}`
	const stop = `{"id":"s","error":null,"choices":[{"delta":{},"finish_reason":"stop"}]}`
	for _, tc := range []struct {
		name, raw string
		stream    bool
		status    int
		want      string
	}{
		{"null error", ok, false, 200, `"text":"hello"`},
		{"real error", strings.Replace(ok, "null", `{}`, 1), false, 502, "api_error"},
		{"missing message", `{"id":"s","choices":[{"finish_reason":"stop"}]}`, false, 502, "api_error"},
		{"null message", `{"id":"s","choices":[{"message":null,"finish_reason":"stop"}]}`, false, 502, "api_error"},
		{"empty stream", "", true, 502, "api_error"},
		{"broken first frame", "data: broken\n\n", true, 502, "api_error"},
		{"first error", "data: {\"error\":{}}\n\n", true, 502, "api_error"},
		{"null stream error", first + "data: " + stop + "\n\ndata: [DONE]\n\n", true, 200, "event: message_stop"},
		{"empty answer", "data: " + stop + "\n\ndata: [DONE]\n\n", true, 200, `"text":""`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := serve(t, func(w http.ResponseWriter, r *http.Request) {
				io.WriteString(w, tc.raw)
			})
			body := prompt
			if !tc.stream {
				body = strings.Replace(body, `"stream":true`, `"stream":false`, 1)
			}
			resp := send(t, base, "/v1/messages", body, "local")
			got := read(t, resp.Body)
			if resp.StatusCode != tc.status || !strings.Contains(got, tc.want) ||
				(tc.status == 502 && !json.Valid([]byte(got))) {
				t.Fatalf("got %d %s", resp.StatusCode, got)
			}
		})
	}
}

func TestInvalidStreamToolIndex(t *testing.T) {
	for _, index := range []string{"", `"index":null,`, `"index":-1,`} {
		base := serve(t, func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, first)
			fmt.Fprintf(w, `data: {"choices":[{"delta":{"tool_calls":[{%s"id":"a","function":{"name":"run","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}

data: [DONE]

`, index)
		})
		got := read(t, send(t, base, "/v1/messages", prompt, "local").Body)
		if !strings.Contains(got, "event: error") || strings.Contains(got, "tool_use") || strings.Contains(got, "message_stop") {
			t.Errorf("index %q: %s", index, got)
		}
	}
}

func TestPreviewControls(t *testing.T) {
	s := events{}
	raw := "a\x1b\r\b\tb\u009b\nc"
	got := s.thinkingPreview(raw)
	want := "\x1b[2;3m💭 Thinking\x1b[0m\n\x1b[2;3ma\tb\x1b[0m\n\x1b[2;3mc"
	if got != want || s.buffer.String() != raw {
		t.Fatalf("preview %q, original %q", got, s.buffer.String())
	}
}

func TestThinkingHistory(t *testing.T) {
	base := serve(t, func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Messages []struct {
				Content   string
				Reasoning string `json:"reasoning_content"`
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			t.Error(err)
			return
		}
		if len(in.Messages) != 3 || in.Messages[1].Reasoning != "sample" || in.Messages[1].Content != "answer" {
			t.Error("thinking lost or mixed into answer")
		}
		io.WriteString(w, `{"id":"s","choices":[{"message":{"reasoning_content":"next","content":"ok"},"finish_reason":"stop"}]}`)
	})
	body := `{"model":"m","max_tokens":10,"messages":[{"role":"user","content":"hi"},
		{"role":"assistant","content":[{"type":"thinking","thinking":"sample"},{"type":"text","text":"answer"}]},
		{"role":"user","content":"again"}]}`
	resp := send(t, base, "/v1/messages", body, "local")
	var msg struct {
		Content []struct{ Type, Thinking, Text string }
	}
	if err := json.NewDecoder(resp.Body).Decode(&msg); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 || len(msg.Content) != 2 || msg.Content[0].Type != "thinking" ||
		msg.Content[0].Thinking != "next" || msg.Content[1].Text != "ok" {
		t.Fatalf("unexpected response: %+v", msg)
	}
}

const thinkingFrames = `data: {"id":"s","choices":[{"delta":{"reasoning_content":"sample "}}]}

data: {"choices":[{"delta":{"reasoning_content":"note\n\n"}}]}

data: {"choices":[{"delta":{"reasoning_content":"第二行"}}]}

`

func TestThinkingStream(t *testing.T) {
	base := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, thinkingFrames+first+`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"a","function":{"name":"run","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}

data: [DONE]

`)
	})
	for _, tc := range []struct{ ua, want string }{
		{"claude-cli/2.1.345 (external, cli)", "0:text 0:thinking 0:stop 1:text 1:stop 2:tool_use 2:stop"},
		{"other", "0:thinking 0:stop 1:text 1:stop 2:tool_use 2:stop"},
	} {
		t.Run(tc.ua, func(t *testing.T) {
			req, err := http.NewRequest("POST", base+"/v1/messages", strings.NewReader(prompt))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("X-Api-Key", "local")
			req.Header.Set("User-Agent", tc.ua)
			resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			checkThinking(t, resp.Body, tc.want)
		})
	}
}

func checkThinking(t *testing.T, body io.Reader, want string) {
	t.Helper()
	var blocks []string
	var preview, thinking, answer string
	sc := bufio.NewScanner(body)
	for sc.Scan() {
		raw, ok := strings.CutPrefix(sc.Text(), "data: ")
		if !ok {
			continue
		}
		var e struct {
			Type  string
			Index int
			Block struct{ Type string } `json:"content_block"`
			Delta struct{ Text, Thinking string }
		}
		if err := json.Unmarshal([]byte(raw), &e); err != nil {
			t.Fatal(err)
		}
		switch e.Type {
		case "content_block_start":
			blocks = append(blocks, fmt.Sprintf("%d:%s", e.Index, e.Block.Type))
		case "content_block_stop":
			blocks = append(blocks, fmt.Sprintf("%d:stop", e.Index))
		case "content_block_delta":
			thinking += e.Delta.Thinking
			if e.Index == 0 {
				preview += e.Delta.Text
			} else {
				answer += e.Delta.Text
			}
		}
	}
	wantPreview := ""
	if strings.HasPrefix(want, "0:text") {
		wantPreview = "\x1b[2;3m💭 Thinking\x1b[0m\n\x1b[2;3msample note\x1b[0m\n\n\x1b[2;3m第二行\x1b[0m"
	}
	if sc.Err() != nil || strings.Join(blocks, " ") != want || thinking != "sample note\n\n第二行" ||
		preview != wantPreview || answer != "hello" {
		t.Fatalf("events %v, preview %q, thinking %q, answer %q, err %v", blocks, preview, thinking, answer, sc.Err())
	}
}

func TestStreamingTools(t *testing.T) {
	release := make(chan struct{})
	base := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, first)
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		io.WriteString(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"a","function":{"name":"one","arguments":"{\"a\":"}},{"index":1,"id":"b","function":{"name":"two","arguments":"{\"b\":"}}]}}]}

data: {"choices":[{"delta":{"tool_calls":[{"index":1,"function":{"arguments":"2}"}},{"index":0,"function":{"arguments":"1}"}}]},"finish_reason":"tool_calls"}]}

data: {"choices":[],"usage":{"prompt_tokens":8,"completion_tokens":4}}

data: [DONE]

`)
	})
	resp := send(t, base, "/v1/messages", prompt, "local")
	sc := bufio.NewScanner(resp.Body)
	var events, data []string
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "event: ") {
			events = append(events, strings.TrimPrefix(line, "event: "))
		}
		if strings.Contains(line, `"text":"hello"`) {
			close(release)
		}
		if strings.HasPrefix(line, "data: ") {
			data = append(data, line)
		}
	}
	want := "message_start " + strings.Repeat("content_block_start content_block_delta content_block_stop ", 3) + "message_delta message_stop"
	if sc.Err() != nil || strings.Join(events, " ") != want || len(data) != 12 ||
		!strings.Contains(data[5], `{\"a\":1}`) || !strings.Contains(data[8], `{\"b\":2}`) ||
		!strings.Contains(data[10], `"output_tokens":4`) || !strings.Contains(data[10], `"stop_reason":"tool_use"`) {
		t.Fatalf("%v %v %v", sc.Err(), events, data)
	}
}

func TestTruncatedStream(t *testing.T) {
	base := serve(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, first)
	})
	got := read(t, send(t, base, "/v1/messages", prompt, "local").Body)
	if !strings.Contains(got, "event: error") || strings.Contains(got, "message_stop") {
		t.Fatal(got)
	}
}

func TestCancel(t *testing.T) {
	var logs strings.Builder
	previous := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() {
		log.SetOutput(previous)
		if strings.Contains(logs.String(), "流式响应中断") {
			t.Error("client cancellation logged as stream failure")
		}
	})
	done := make(chan struct{})
	base := serve(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, first)
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
			close(done)
		case <-time.After(5 * time.Second):
		}
	})
	send(t, base, "/v1/messages", prompt, "local").Body.Close()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("upstream not cancelled")
	}
}

func TestClaudeCLI(t *testing.T) {
	if os.Getenv("TEST_CLAUDE_CLI") != "1" {
		t.Skip("opt-in local CLI test")
	}
	base := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			io.WriteString(w, `{"data":[],"has_more":false}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, thinkingFrames, first, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "claude", "--setting-sources", "", "--strict-mcp-config",
		"--no-session-persistence", "--model", "deepseek-v4.1-flash-1214", "--effort", "high", "-p", "hi")
	cmd.Dir = t.TempDir()
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + cmd.Dir, "CLAUDE_CONFIG_DIR=" + cmd.Dir,
		"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1", "ANTHROPIC_BASE_URL=" + base, "ANTHROPIC_API_KEY=local"}
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "hello") || strings.Contains(string(out), "sample note") {
		t.Fatalf("CLI: %v %s", err, out)
	}
}
