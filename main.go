package main

import (
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

const limit = 32 << 20

func main() {
	local := strings.TrimSpace(os.Getenv("PROXY_API_KEY"))
	key := strings.TrimSpace(os.Getenv("MAAS_API_KEY"))
	if local == "" || key == "" || local == key {
		log.Fatal("请分别设置不同的 PROXY_API_KEY 和 MAAS_API_KEY")
	}
	addr := "127.0.0.1:6789"
	if host := strings.TrimSpace(os.Getenv("PROXY_BIND")); host != "" {
		addr = net.JoinHostPort(host, "6789")
	}
	s := &http.Server{
		Addr:              addr,
		Handler:           proxy("https://maas-api.antdigital.com", local, key),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       time.Minute,
		WriteTimeout:      11 * time.Minute,
		IdleTimeout:       time.Minute,
	}
	log.Printf("监听 http://%s", s.Addr)
	log.Fatal(s.ListenAndServe())
}

func proxy(base, local, key string) http.Handler {
	client := &http.Client{
		Timeout:       10 * time.Minute,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/models", func(w http.ResponseWriter, r *http.Request) {
		q := url.Values{}
		for _, k := range []string{"limit", "after_id", "before_id"} {
			if v := r.URL.Query().Get(k); v != "" {
				q.Set(k, v)
			}
		}
		forward(w, r, client, base+"/v1/models", key, q, nil, request{})
	})
	mux.HandleFunc("POST /v1/messages", func(w http.ResponseWriter, r *http.Request) {
		var in request
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			fail(w, 413, "请求超过 32 MiB")
			return
		}
		if err != nil || json.Unmarshal(raw, &in) != nil {
			fail(w, 400, "请求 JSON 无效")
			return
		}
		body, err := in.convert()
		if err != nil {
			fail(w, 400, err.Error())
			return
		}
		forward(w, r, client, base+"/v1/chat/completions", key, nil, bytes.NewReader(body), in)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := r.Header.Get("X-Api-Key")
		if bearer, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); token == "" && ok {
			token = bearer
		}
		if token == "" || subtle.ConstantTimeCompare([]byte(token), []byte(local)) != 1 {
			fail(w, 401, "本地代理密钥无效")
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func forward(w http.ResponseWriter, r *http.Request, client *http.Client, endpoint, key string, q url.Values, body io.Reader, in request) {
	req, err := http.NewRequestWithContext(r.Context(), r.Method, endpoint, body)
	if err != nil {
		fail(w, 500, "构造请求失败")
		return
	}
	req.URL.RawQuery = q.Encode()
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		if r.Context().Err() == nil {
			fail(w, 502, "无法连接 MaaS 或请求超时")
		}
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		status := resp.StatusCode
		if status < 400 || status > 599 {
			status = 502
		}
		if status == 429 || status == 503 {
			if retry := resp.Header.Get("Retry-After"); retry != "" {
				w.Header().Set("Retry-After", retry)
			}
		}
		fail(w, status, "MaaS 请求失败："+http.StatusText(status))
		return
	}
	reader := io.LimitReader(resp.Body, limit+1)
	if in.Stream {
		ua := r.UserAgent()
		preview := (strings.HasPrefix(ua, "claude-cli/") || strings.HasPrefix(ua, "claude-code/")) &&
			(strings.Contains(ua, ", cli)") || strings.Contains(ua, ", cli,"))
		stream(r.Context(), w, reader, in.Model, preview)
		return
	}
	raw, err := io.ReadAll(reader)
	if err != nil || len(raw) > limit || !json.Valid(raw) {
		fail(w, 502, "MaaS 返回无效 JSON")
		return
	}
	if body == nil {
		write(w, 200, json.RawMessage(raw))
		return
	}
	msg, err := response(raw, in.Model)
	if err != nil {
		fail(w, 502, "MaaS 消息格式无效")
		return
	}
	write(w, 200, msg)
}

func write(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(value); err != nil {
		log.Print("写入响应失败")
	}
}

func fail(w http.ResponseWriter, status int, message string) {
	kind := map[int]string{401: "authentication_error", 403: "permission_error", 404: "not_found_error",
		413: "request_too_large", 429: "rate_limit_error", 529: "overloaded_error"}[status]
	if kind == "" {
		kind = "api_error"
		if status < 500 {
			kind = "invalid_request_error"
		}
	}
	log.Printf("请求失败：%d %s", status, message)
	write(w, status, obj{"type": "error", "error": obj{"type": kind, "message": message}})
}
