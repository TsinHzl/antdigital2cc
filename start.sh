#!/bin/bash
set +x
set -euo pipefail
cd -P -- "$(dirname -- "$0")"
umask 077

command -v jq >/dev/null || { printf '未找到 jq，无法读写配置。\n' >&2; exit 1; }
config=app/config.json
saved='{}'
save_keys=0
selected_bind=''
if [[ -L app || ( -e app && ( ! -d app || ! -O app ) ) ]]; then
    printf '配置目录不安全，已取消启动：app\n' >&2
    exit 1
fi
if [[ -d app ]]; then
    unsafe=$(find app -prune \( -perm -020 -o -perm -002 \) -print)
    if [[ -n $unsafe ]]; then
        printf '配置目录允许组或其他用户写入，已取消启动：app\n' >&2
        exit 1
    fi
fi
if [[ -L $config || ( -e $config && ( ! -f $config || ! -O $config ) ) ]]; then
    printf '配置路径不安全，已取消启动：%s\n' "$config" >&2
    exit 1
fi
if [[ -f $config ]]; then
    chmod 600 "$config"
    if ! saved=$(jq -cse '
        select(length == 1) | .[0] | select(type == "object")
        | select((has("PROXY_BIND") | not) or
            .PROXY_BIND == "127.0.0.1" or .PROXY_BIND == "0.0.0.0")
        | select(all(.MAAS_API_KEY, .PROXY_API_KEY;
            . == null or (type == "string" and (test("[[:cntrl:]]") | not))))
    ' "$config" 2>/dev/null); then
        printf '配置格式无效，请检查 %s；原文件未覆盖。\n' "$config" >&2
        exit 1
    fi
fi
saved_maas=$(jq -r '.MAAS_API_KEY // ""' <<< "$saved")
saved_proxy=$(jq -r '.PROXY_API_KEY // ""' <<< "$saved")
MAAS_API_KEY=${MAAS_API_KEY:-$saved_maas}
PROXY_API_KEY=${PROXY_API_KEY:-$saved_proxy}

PROXY_BIND=${PROXY_BIND:-$(jq -r '.PROXY_BIND // ""' <<< "$saved")}
if [[ -z $PROXY_BIND && -t 0 ]]; then
    printf '%s\n' '请选择部署方式（保存后下次不再询问）：' \
        '  1. 本地部署（仅本机访问）' \
        '  2. 服务器部署（允许远程访问，HTTP 不加密，请限制来源 IP）' >&2
    while true; do
        if ! IFS= read -r -p '请输入 1 或 2，直接回车默认选 1：' choice; then
            printf '\n已取消启动。\n' >&2
            exit 1
        fi
        case "$choice" in
            1|'') selected_bind=127.0.0.1; break ;;
            2) selected_bind=0.0.0.0; break ;;
            *) printf '选项无效，请输入 1 或 2。\n' >&2 ;;
        esac
    done
    PROXY_BIND=$selected_bind
fi
export PROXY_BIND=${PROXY_BIND:-127.0.0.1}

read_key() {
    local name=$1 prompt=$2 other=${3:-} value
    value=${!name:-}
    while [[ -z $value || $value == *[[:space:][:cntrl:]]* || $value == "$other" ]]; do
        if [[ ! -t 0 ]]; then
            printf '当前不是交互终端，请预先设置有效且不同的 MAAS_API_KEY 和 PROXY_API_KEY。\n' >&2
            exit 1
        fi
        if [[ -n $value && $value == "$other" ]]; then
            printf 'PROXY_API_KEY 不能与 MAAS_API_KEY 相同，请另设一个代理密钥。\n' >&2
        fi
        if [[ $save_keys == 0 ]]; then
            printf '输入的密钥将以明文保存到 %s（权限 600）。\n' "$config" >&2
        fi
        if ! IFS= read -r -s -p "${prompt}（输入隐藏，回车确认）：" value; then
            printf '\n已取消启动。\n' >&2
            exit 1
        fi
        save_keys=1
        prompt="请重新输入 $name"
        case "$name" in
            MAAS_API_KEY) saved_maas=$value ;;
            PROXY_API_KEY) saved_proxy=$value ;;
        esac
        printf '\n' >&2
        if [[ -z $value || $value == *[[:space:][:cntrl:]]* ]]; then
            printf '密钥不能为空或包含空白、控制字符，请重新输入。\n' >&2
        fi
    done
    printf -v "$name" '%s' "$value"
}

read_key MAAS_API_KEY '【MAAS_API_KEY｜平台密钥】
来源：从蚂蚁数科 MaaS 控制台获取，不是自己设置的密码。
用途：代理用它调用 MaaS 模型。不要把它填到本地客户端。
获取地址：https://maas.antdigital.com/docs/console/api-key
请输入 MAAS_API_KEY'
read_key PROXY_API_KEY '【PROXY_API_KEY｜代理访问密钥】
来源：由你自己设置，建议使用密码管理器生成并保存一串随机字符。
用途：本地客户端用它连接代理。客户端的 key 或 ANTHROPIC_AUTH_TOKEN 填这个值。
要求：不能与 MAAS_API_KEY 相同，不能包含空格或换行。
请设置 PROXY_API_KEY' "$MAAS_API_KEY"
if [[ $save_keys == 1 || -n $selected_bind ]]; then
    mkdir -p app
    config_tmp=$(mktemp app/.config.json.XXXXXX)
    trap 'rm -f "$config_tmp"' EXIT
    chmod 600 "$config_tmp"
    MAAS_API_KEY="$saved_maas" PROXY_API_KEY="$saved_proxy" \
        jq --arg bind "$selected_bind" --argjson keys "$save_keys" '
        if $keys == 1 then
            .MAAS_API_KEY = env.MAAS_API_KEY | .PROXY_API_KEY = env.PROXY_API_KEY
        else . end
        | if $bind != "" then .PROXY_BIND = $bind else . end
    ' <<< "$saved" > "$config_tmp"
    mv -f "$config_tmp" "$config"
    trap - EXIT
    printf '已保存本次交互设置：%s\n' "$config"
fi
command -v lsof >/dev/null || { printf '未找到 lsof。\n' >&2; exit 1; }

tmp=$(mktemp -d "$PWD/.antdigital2cc.XXXXXX")
trap 'rm -f "$tmp/antdigital2cc" "$tmp/log"; rmdir "$tmp"' EXIT
printf '正在编译 antdigital2cc…\n'
go build -o "$tmp/antdigital2cc" .
./stop.sh
mv -f "$tmp/antdigital2cc" ./antdigital2cc
touch "$tmp/log"
mv -f "$tmp/log" ./antdigital2cc.log

MAAS_API_KEY="$MAAS_API_KEY" PROXY_API_KEY="$PROXY_API_KEY" nohup "$PWD/antdigital2cc" </dev/null >./antdigital2cc.log 2>&1 &
pid=$!
for ((i = 0; i < 50; i++)); do
    kill -0 "$pid" 2>/dev/null || break
    if lsof -nP -a -p "$pid" -iTCP:6789 -sTCP:LISTEN -t >/dev/null; then
        printf '服务已启动：http://%s:6789（PID %s）\n' "$PROXY_BIND" "$pid"
        exit 0
    fi
    sleep 0.1
done
if kill -0 "$pid" 2>/dev/null; then
    kill -TERM "$pid"
fi
printf '服务启动失败，请查看 %s/antdigital2cc.log。\n' "$PWD" >&2
exit 1
