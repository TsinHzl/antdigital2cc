# antdigital2cc

在本机或服务器运行代理，让 Claude Code 通过 [蚂蚁数科 MaaS](https://maas.antdigital.com/docs/quick-access) 调用你指定的模型。代理将 Anthropic Messages 转换为 Chat Completions，支持流式回复、多轮工具调用和思考文案展示。

## 首次启动

在运行代理的机器上准备 Go 1.22+、Bash、`jq` 和 `lsof`，在使用模型的电脑上安装 Claude Code。在代理所在机器的仓库根目录运行：

```sh
./start.sh
```

首次按提示选择部署方式，之后直接执行 `./start.sh` 即可沿用：

- 选择 `1` 或直接回车：仅本机访问，监听 `127.0.0.1:6789`。
- 选择 `2`：允许远程访问，监听 `0.0.0.0:6789`。请先限制来源 IP，参见[服务器部署](#部署在服务器上远程使用)。

按提示补齐缺少的密钥。两者必须不同，不能包含空白字符。输入时终端不显示字符，按回车确认。旧配置已有有效密钥时，只需补选部署方式。

| 密钥 | 来源与用途 |
| --- | --- |
| `MAAS_API_KEY` | 从[蚂蚁数科控制台获取](https://maas.antdigital.com/docs/console/api-key)，仅供代理调用 MaaS，不要填到客户端。 |
| `PROXY_API_KEY` | 自行生成并保存的随机密钥，填入客户端的 `key` 或 `ANTHROPIC_AUTH_TOKEN`。 |

脚本按**非空环境变量 → `app/config.json` → 终端询问**的顺序读取密钥。手动输入的值会以明文保存到仓库内的 `app/config.json`，权限为 `600`，已加入 `.gitignore`。环境变量只临时覆盖配置，不会自动保存。请勿分享该文件或把它发给模型。

看到 `服务已启动：http://<监听地址>:6789` 表示代理已监听，不代表上游密钥或模型已验证。

## 本机部署：接入 Claude Code

在仓库根目录执行以下命令。将示例模型 `deepseek-v4.1-flash-1214` 替换为账号可用、支持流式输出和工具调用的模型 ID。代理原样转发模型名，不自动映射或回退。

```sh
(
unset MAAS_API_KEY ANTHROPIC_API_KEY
export ANTHROPIC_BASE_URL=http://127.0.0.1:6789
if [ -z "${PROXY_API_KEY:-}" ]; then
    PROXY_API_KEY=$(jq -er '.PROXY_API_KEY | select(type == "string" and length > 0)' app/config.json) || exit 1
fi
export ANTHROPIC_AUTH_TOKEN="$PROXY_API_KEY"
export ANTHROPIC_MODEL="deepseek-v4.1-flash-1214"
export ANTHROPIC_DEFAULT_OPUS_MODEL="$ANTHROPIC_MODEL"
export ANTHROPIC_DEFAULT_SONNET_MODEL="$ANTHROPIC_MODEL"
export ANTHROPIC_DEFAULT_HAIKU_MODEL="$ANTHROPIC_MODEL"
export CLAUDE_CODE_SUBAGENT_MODEL="$ANTHROPIC_MODEL"
claude
)
```

以上设置只在括号内生效，不修改全局配置。若启动代理时仅通过环境变量提供本地密钥，请在运行 Claude Code 的终端也设置相同的 `PROXY_API_KEY`。发送 `hi` 可以验证完整链路。**对话和工具结果会发送到 MaaS，可能产生费用。**

## 部署在服务器上远程使用

**服务器端**：先在安全组和防火墙中将 TCP 6789 的来源限制为客户端出口 IP，再执行 `./start.sh`，首次选 `2`。确认启动提示为 `http://0.0.0.0:6789`。

**本地电脑**：客户端的 `base_url` 或 `ANTHROPIC_BASE_URL` 使用服务器实际地址，不要填 `0.0.0.0` 或 `127.0.0.1`。客户端的 `key` 或 `ANTHROPIC_AUTH_TOKEN` 使用服务器上的 `PROXY_API_KEY`，不要复制整个配置文件。

检查连通性时，将下方的 `服务器地址` 替换为实际 IP 或域名，在本地电脑执行：

```sh
curl --noproxy '*' -i http://服务器地址:6789/v1/models
```

未携带密钥时返回 `401 本地代理密钥无效` 表示已连到代理，不代表上游已验证。若连接被拒，先在服务器执行 `lsof -nP -iTCP:6789 -sTCP:LISTEN`，确认不是只监听 `127.0.0.1`。

**安全提醒：** 代理只提供 HTTP。限制来源 IP 不能加密密钥和对话。公网使用请通过 HTTPS 反向代理或 SSH 隧道接入，避免直接发送明文密钥。已泄露的密钥请立即更换。

## 日常操作

| 操作 | 命令 | 行为 |
| --- | --- | --- |
| 启动或重启 | `./start.sh` | 先编译，成功后停止旧实例并在后台启动新实例。编译失败不影响旧服务。 |
| 停止 | `./stop.sh` | 核对端口和程序路径，无法确认是当前仓库的服务时拒绝停止。 |
| 查看日志 | `tail -f antdigital2cc.log` | 查看本次运行的日志。重启会替换日志文件。 |

切换部署方式时，将 `app/config.json` 中的 `PROXY_BIND` 改为 `127.0.0.1`（本机）或 `0.0.0.0`（服务器），再执行 `./start.sh`。非空环境变量 `PROXY_BIND` 只覆盖本次启动，不修改已保存的选择。非交互启动且两处都未设置时，仅监听本机，不保存默认值。

更新密钥时，修改 `app/config.json` 中对应的值，再执行 `./start.sh`。如果改了 `PROXY_API_KEY`，请重新启动 Claude Code。

## 深度思考与自动折叠

当 MaaS 在流式响应中返回 `reasoning_content` 时，Claude Code 终端会先显示 `💭 Thinking`，再以低亮度斜体逐行显示思考文案。实际亮度和斜体效果取决于终端与字体。开始回答、调用工具或结束思考时，代理用原生 `thinking` 块替换预览。支持该行为的客户端会自动折叠，可按 `Ctrl+O` 查看详情。

如果没有看到预览，请先确认上游模型是否返回该字段。代理不强制开启思考。其他客户端和非流式请求只返回原生块。后续对话中，客户端回传的思考内容会单独放回 `reasoning_content`，不混入正文。

## 接口与限制

- 使用 `POST /v1/messages` 发送文本、用户粘贴的图片和客户端工具调用，支持 JSON 与 SSE。暂不支持服务端工具。
- 用户直接附图和 `Read` 等工具结果中的图片都会转发到 MaaS，请勿读取或发送敏感截图。图片以 Base64 传入，支持 PNG、JPEG、GIF 和 WebP，可与文字交替排列。请求总大小仍限 32 MiB，不支持外部图片链接。
- 工具返回的图片保留在对应的 `tool` 消息中，需要上游接口和模型支持工具消息中的图片输入。
- 使用 `GET /v1/models` 查询[账号可用模型](https://maas.antdigital.com/docs/get-model-list)。并非所有列出的模型都支持对话和工具。
- 调用本地接口时使用 `x-api-key` 或 `Authorization: Bearer`，值为本地代理密钥。
- 请求和单次响应各限 32 MiB，上游超时 10 分钟。代理不转发缓存和思考控制字段，未实现 `count_tokens`，由客户端估算；上游未返回用量时显示 0。

## 本地验证

```sh
go test -race ./...
go vet ./...
TEST_CLAUDE_CLI=1 go test -race -count=1 -run '^TestClaudeCLI$' -v
```

最后一项调用本机的 Claude Code，在临时目录中连接本地测试上游，不需要 MaaS 密钥。该测试检查最终答复是否混入思考预览，不验证交互终端的折叠效果。
