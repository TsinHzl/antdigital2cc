#!/bin/bash
set -euo pipefail
cd -P -- "$(dirname -- "$0")"
command -v lsof >/dev/null || { printf '未找到 lsof。\n' >&2; exit 1; }

pid=$(lsof -nP -iTCP@127.0.0.1:6789 -sTCP:LISTEN -t) || {
    [[ $? == 1 && -z $pid ]] || exit 1
}
if [[ -z $pid ]]; then
    printf '服务未运行。\n'
    exit 0
fi
if [[ ! $pid =~ ^[0-9]+$ ]] ||
   ! lsof -nP -a -p "$pid" -d txt -Fn | grep -Fx "n$PWD/antdigital2cc" >/dev/null; then
    printf '无法确认 6789 端口由当前仓库的服务占用，已取消停止。\n' >&2
    exit 1
fi

kill -TERM "$pid"
for ((i = 0; i < 50; i++)); do
    if ! kill -0 "$pid" 2>/dev/null; then
        printf '服务已停止（PID %s）。\n' "$pid"
        exit 0
    fi
    sleep 0.1
done
printf '服务未在等待时间内退出（PID %s），未强制终止。\n' "$pid" >&2
exit 1
