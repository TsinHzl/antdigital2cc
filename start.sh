#!/bin/bash
set +x
set -euo pipefail
cd -P -- "$(dirname -- "$0")"
umask 077

command -v jq >/dev/null || { printf '未找到 jq，无法读写配置。\n' >&2; exit 1; }
config=app/config.json
saved='{}'
save_keys=0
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

read_key() {
    local name=$1 prompt=$2 other=${3:-} value
    value=${!name:-}
    while [[ -z $value || $value == *[[:space:][:cntrl:]]* || $value == "$other" ]]; do
        if [[ ! -t 0 ]]; then
            printf '当前不是交互终端，请预先设置有效且不同的 MAAS_API_KEY 和 PROXY_API_KEY。\n' >&2
            exit 1
        fi
        if [[ -n $value && $value == "$other" ]]; then
            printf '本地代理密钥不能与 MaaS 密钥相同。\n' >&2
        fi
        if [[ $save_keys == 0 ]]; then
            printf '输入的密钥将以明文保存到 %s（权限 600）。\n' "$config" >&2
        fi
        if ! IFS= read -r -s -p "${prompt}（输入隐藏，回车确认）：" value; then
            printf '\n已取消启动。\n' >&2
            exit 1
        fi
        save_keys=1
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

read_key MAAS_API_KEY '请输入蚂蚁数科提供的 MAAS_API_KEY'
read_key PROXY_API_KEY '请设置本地 PROXY_API_KEY，供 Claude Code 的 ANTHROPIC_AUTH_TOKEN 使用' "$MAAS_API_KEY"
if [[ $save_keys == 1 ]]; then
    mkdir -p app
    config_tmp=$(mktemp app/.config.json.XXXXXX)
    trap 'rm -f "$config_tmp"' EXIT
    chmod 600 "$config_tmp"
    MAAS_API_KEY="$saved_maas" PROXY_API_KEY="$saved_proxy" jq '
        .MAAS_API_KEY = env.MAAS_API_KEY | .PROXY_API_KEY = env.PROXY_API_KEY
    ' <<< "$saved" > "$config_tmp"
    mv -f "$config_tmp" "$config"
    trap - EXIT
    printf '已保存本次输入的密钥：%s\n' "$config"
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
        printf '服务已启动：http://%s:6789（PID %s）\n' "${PROXY_BIND:-127.0.0.1}" "$pid"
        exit 0
    fi
    sleep 0.1
done
if kill -0 "$pid" 2>/dev/null; then
    kill -TERM "$pid"
fi
printf '服务启动失败，请查看 %s/antdigital2cc.log。\n' "$PWD" >&2
exit 1
