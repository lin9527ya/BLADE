#!/bin/sh
# BLADE 守护启动脚本（Linux / macOS / Docker ENTRYPOINT）
#
# 用法：
#   ./start.sh                       前台运行（Ctrl-C 停止）
#   nohup ./start.sh >blade.log 2>&1 &   后台常驻
#   ./start.sh -addr :9000           额外参数原样透传给 blade
#
# 它只做一件事：把 blade 跑起来，进程退出后按退出码决定要不要再拉起。
#
#   0      用户正常停止        → 退出循环
#   75     程序请求重启        → 立刻重跑（页面点了"一键更新"或"回滚"）
#   其他   崩溃                → 退避后重跑（1→2→4…最多 60 秒）
#
# 刻意不在这里做下载、SHA256 校验或换装：那些逻辑在 sh 和 bat 上要写两套，
# 而它们恰恰是最不能出错的一环——一旦换上跑不起来的二进制，本脚本会忠实地
# 反复拉起它，用户只能上机器手工救。所以校验/换装全部留在 Go 里（selfupdate 包），
# 由 blade 自己在启动时完成，脚本保持傻瓜化。
set -u

cd "$(dirname "$0")" || exit 1

# 默认直接运行镜像/目录内的 blade。Docker 部署会设置 BLADE_RUNTIME_DIR（挂载
# blade_runtime 命名卷）：首次启动把镜像内 blade 复制到运行卷，之后容器内一键更新
# 写入运行卷中的 blade；同镜像重建容器仍保留已更新程序，镜像变化时按镜像二进制摘要
# 重置回镜像版本，避免旧运行卷盖住新镜像。
IMAGE_BIN=./blade
[ -x "$IMAGE_BIN" ] || { echo "[blade] 找不到可执行文件 $IMAGE_BIN" >&2; exit 1; }

sha256_of() {
	h=""
	if command -v sha256sum >/dev/null 2>&1; then
		h="$(sha256sum "$1" 2>/dev/null)" || return 0
		printf '%s' "${h%% *}"
	elif command -v shasum >/dev/null 2>&1; then
		h="$(shasum -a 256 "$1" 2>/dev/null)" || return 0
		printf '%s' "${h%% *}"
	elif command -v python3 >/dev/null 2>&1; then
		h="$(python3 -c 'import hashlib,sys; print(hashlib.sha256(open(sys.argv[1],"rb").read()).hexdigest())' "$1" 2>/dev/null)" || return 0
		printf '%s' "$h"
	fi
}

BIN="$IMAGE_BIN"
RUNTIME_DIR="${BLADE_RUNTIME_DIR:-}"
if [ -n "$RUNTIME_DIR" ]; then
	if mkdir -p "$RUNTIME_DIR" 2>/dev/null; then
		RUNTIME_BIN="$RUNTIME_DIR/blade"
		BASE_STAMP="$RUNTIME_DIR/.image.sha256"
		image_hash="$(sha256_of "$IMAGE_BIN")"
		keep_runtime=0
		if [ -n "$image_hash" ] && [ -x "$RUNTIME_BIN" ] && [ -f "$BASE_STAMP" ] && [ "$(cat "$BASE_STAMP" 2>/dev/null || true)" = "$image_hash" ]; then
			keep_runtime=1
		fi
		if [ "$keep_runtime" -eq 1 ]; then
			BIN="$RUNTIME_BIN"
			echo "[blade] 使用持久化运行卷中的程序：$BIN（镜像二进制未变化）"
		else
			# 首次启动 / 镜像更新 / 运行卷损坏：用镜像内 blade 重置，并清掉旧暂存件。
			rm -f "$RUNTIME_DIR/blade.new" "$RUNTIME_DIR/blade.new.sha256" "$RUNTIME_DIR/blade.old" "$RUNTIME_DIR/blade.upgrade.json" 2>/dev/null || true
			if cp -f "$IMAGE_BIN" "$RUNTIME_BIN.tmp" 2>/dev/null && chmod 0755 "$RUNTIME_BIN.tmp" 2>/dev/null && mv -f "$RUNTIME_BIN.tmp" "$RUNTIME_BIN" 2>/dev/null; then
				BIN="$RUNTIME_BIN"
				if [ -n "$image_hash" ]; then
					printf '%s\n' "$image_hash" > "$BASE_STAMP.tmp" 2>/dev/null && mv -f "$BASE_STAMP.tmp" "$BASE_STAMP" 2>/dev/null || true
				fi
				echo "[blade] 已同步镜像内程序到持久化运行卷：$BIN"
			else
				rm -f "$RUNTIME_BIN.tmp" 2>/dev/null || true
				echo "[blade] 持久化运行卷不可写，回退到镜像内程序 $IMAGE_BIN" >&2
				BIN="$IMAGE_BIN"
			fi
		fi
	else
		echo "[blade] 无法创建持久化运行卷目录 $RUNTIME_DIR，回退到镜像内程序 $IMAGE_BIN" >&2
	fi
fi

RESTART_CODE=75
MAX_DELAY=60

child=0
stopping=0

# 转发停止信号给 blade 本体。
#
# Docker 下这是必需的：docker stop 只把 SIGTERM 发给 PID 1（也就是本脚本），
# 不会发给子进程。不转发的话 blade 收不到信号、做不了优雅关闭，10 秒后被 SIGKILL
# 硬杀，正在跑的任务直接断在半路。
forward() {
	stopping=1
	if [ "$child" -ne 0 ]; then
		kill -TERM "$child" 2>/dev/null || true
	fi
}
trap forward INT TERM

delay=1
while :; do
	"$BIN" "$@" &
	child=$!

	# 信号会打断 wait 并让它返回 >128。此时子进程其实还在做优雅关闭，
	# 必须再 wait 一次才能拿到它真正的退出码。
	wait "$child"
	code=$?
	if [ "$code" -gt 128 ]; then
		wait "$child"
		code=$?
	fi
	child=0

	if [ "$stopping" -eq 1 ]; then
		echo "[blade] 已停止"
		exit 0
	fi

	case "$code" in
		0)
			echo "[blade] 正常退出"
			exit 0
			;;
		"$RESTART_CODE")
			# 更新/回滚已就绪：重跑后 blade 会在启动时完成换装（见 selfupdate.Bootstrap）。
			echo "[blade] 请求重启（应用新版本）…"
			delay=1
			;;
		*)
			echo "[blade] 异常退出 (code=$code)，${delay}s 后重启" >&2
			sleep "$delay"
			delay=$((delay * 2))
			[ "$delay" -gt "$MAX_DELAY" ] && delay=$MAX_DELAY
			;;
	esac
done
