# antdigital2cc

使用 Go 1.22+ 将 Claude Code 的 Anthropic Messages 请求转为[蚂蚁数科 MaaS](https://maas.antdigital.com/docs/quick-access) 的 Chat Completions 请求。只监听 `127.0.0.1:6789`，无需外部依赖。

## 启动代理

在代理终端通过密钥管理器注入 `MAAS_API_KEY` 和独立的随机 `PROXY_API_KEY`。不要将真实密钥写入仓库。

```sh
go build -o antdigital2cc .
./antdigital2cc
```

## 接入 Claude Code

在另一终端仅注入相同的 `PROXY_API_KEY`。将 `MAAS_MODEL_ID` 设为账号可用、支持流式输出和工具调用的模型 ID。代理不读取此变量，不改写模型名或自动回退。

```sh
export ANTHROPIC_BASE_URL=http://127.0.0.1:6789
unset ANTHROPIC_API_KEY
export ANTHROPIC_AUTH_TOKEN="${PROXY_API_KEY:?请先设置本地代理密钥}"
export ANTHROPIC_MODEL="${MAAS_MODEL_ID:?请先选择模型}"
export ANTHROPIC_DEFAULT_OPUS_MODEL="$ANTHROPIC_MODEL"
export ANTHROPIC_DEFAULT_SONNET_MODEL="$ANTHROPIC_MODEL"
export ANTHROPIC_DEFAULT_HAIKU_MODEL="$ANTHROPIC_MODEL"
export CLAUDE_CODE_SUBAGENT_MODEL="$ANTHROPIC_MODEL"
claude
```

可分别指定以上各档模型。通过 `GET /v1/models` 查询[账号模型列表](https://maas.antdigital.com/docs/get-model-list)，列表不保证每个模型都支持对话和工具。代理接受 `x-api-key` 或 `Authorization: Bearer`，只向 MaaS 发送上游密钥。请求内容和工具结果会发送至 MaaS 并可能产生费用。

支持 `POST /v1/messages` 的文本、客户端工具、普通 JSON 和 SSE。工具参数按索引合并，完整校验后发送。暂不支持图片、原生思考块或服务端工具；不转发缓存及思考控制字段。未实现 `count_tokens`，由客户端估算；上游未返回用量时显示 0。请求及单次响应上限各 32 MiB，上游超时 10 分钟。

## 本地验证

```sh
go test -race ./...
go vet ./...
TEST_CLAUDE_CLI=1 go test -run '^TestClaudeCLI$' -v
```

最后一项需要本机安装支持 `--bare` 的 Claude Code，使用临时目录和本地测试上游，不需要 MaaS 密钥。
