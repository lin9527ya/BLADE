#!/usr/bin/env bash
# BLADE 安装脚本：① 全部 Docker  ② 本地编译运行
set -euo pipefail
cd "$(cd "$(dirname "$0")" && pwd)"

info(){ printf '\033[36m[*]\033[0m %s\n' "$*"; }
ok(){   printf '\033[32m[+]\033[0m %s\n' "$*"; }
warn(){ printf '\033[33m[!]\033[0m %s\n' "$*"; }
die(){  printf '\033[31m[x]\033[0m %s\n' "$*" >&2; exit 1; }
ask(){  local p="$1" d="${2:-}" a; read -rp "$p${d:+ [$d]}: " a; echo "${a:-$d}"; }
# 本地编译使用的版本号：优先 BLADE_BUILD_VERSION，否则使用完整 git describe。
# tag 提交显示 0.7.1；tag 之后的提交显示 0.7.1-<提交数>-g<hash>。
build_version(){
  if [ -n "${BLADE_BUILD_VERSION:-}" ]; then printf '%s' "${BLADE_BUILD_VERSION#v}"; return; fi
  if command -v git >/dev/null 2>&1 && git rev-parse --is-inside-work-tree >/dev/null 2>&1; then
    local v
    v="$(git describe --tags --always --dirty 2>/dev/null || true)"
    if [ -n "$v" ]; then printf '%s' "${v#v}"; return; fi
  fi
  printf 'dev'
}
rand(){ head -c 18 /dev/urandom | base64 | tr -dc 'A-Za-z0-9' | head -c 24; }

# ── docker 环境检测 / 自动安装 ───────────────────
ensure_docker(){
  if command -v docker >/dev/null 2>&1 && docker compose version >/dev/null 2>&1 && docker info >/dev/null 2>&1; then
    ok "已检测到 docker 与 docker compose"; return
  fi
  if command -v docker >/dev/null 2>&1 && docker compose version >/dev/null 2>&1; then
    warn "已检测到 docker，但当前用户无权访问 Docker daemon"
    die "请重新登录（或执行 newgrp docker）后重跑本脚本；或使用 sudo 运行"
  fi
  warn "未检测到 docker / docker compose"
  case "$(uname -s)" in
    Linux)
      if [ "$(ask '自动安装 Docker? (y/n)' y)" = y ]; then
        if [ "$(id -u)" -eq 0 ]; then
          curl -fsSL https://get.docker.com | sh
        else
          command -v curl >/dev/null 2>&1 || die "缺少 curl，无法自动安装 Docker"
          curl -fsSL https://get.docker.com | sudo sh
          sudo usermod -aG docker "$USER" || true
        fi
        if command -v docker >/dev/null 2>&1 && docker compose version >/dev/null 2>&1 && docker info >/dev/null 2>&1; then
          ok "Docker 安装完成"
        else
          warn "Docker 已安装，但当前会话还不能访问 Docker daemon"
          die "请重新登录（或执行 newgrp docker）后重跑本脚本"
        fi
      else
        die "请自行安装 docker 后重试"
      fi ;;
    Darwin) die "macOS 请安装 Docker Desktop：https://www.docker.com/products/docker-desktop/" ;;
    *)      die "请自行安装 docker 后重试" ;;
  esac
}

# ── ① 全部 Docker ───────────────────────────────
install_docker(){
  ensure_docker
  if [ ! -f .env ]; then
    cp .env.example .env 2>/dev/null || true
    local pw apppw key
    pw="$(ask 'Postgres 超级用户密码（回车随机生成）' "$(rand)")"
    apppw="$(ask 'Postgres 应用账号密码（回车随机生成，控制面使用）' "$(rand)")"
    key="$(ask 'ANTHROPIC_API_KEY（可留空，后续在 UI 配）' '')"
    sed -i.bak "s|^POSTGRES_PASSWORD=.*|POSTGRES_PASSWORD=${pw}|" .env
    sed -i.bak "s|^POSTGRES_APP_PASSWORD=.*|POSTGRES_APP_PASSWORD=${apppw}|" .env
    sed -i.bak "s|^ANTHROPIC_API_KEY=.*|ANTHROPIC_API_KEY=${key}|" .env
    rm -f .env.bak
    ok "已生成 .env（POSTGRES_PASSWORD 已设置）"
  else
    info "沿用已存在的 .env"
    if ! grep -q '^POSTGRES_APP_PASSWORD=.' .env; then
      local apppw
      apppw="$(ask '检测到旧 .env 缺少应用账号密码，请输入（回车随机生成）' "$(rand)")"
      sed -i.bak "s|^POSTGRES_APP_PASSWORD=.*|POSTGRES_APP_PASSWORD=${apppw}|" .env
      if ! grep -q '^POSTGRES_APP_PASSWORD=' .env; then
        printf 'POSTGRES_APP_USER=blade_app\nPOSTGRES_APP_PASSWORD=%s\n' "$apppw" >> .env
      fi
      rm -f .env.bak
    fi
  fi
  arch="$(go env GOARCH 2>/dev/null || uname -m)"
  case "$arch" in x86_64|amd64) arch=amd64 ;; aarch64|arm64) arch=arm64 ;; esac
  env_image="$(grep -E '^BLADE_IMAGE=' .env 2>/dev/null | tail -n 1 | cut -d= -f2- | tr -d '[:space:]' || true)"
  use_pull=0
  if [ -n "${BLADE_IMAGE:-}" ] || [ -n "${env_image}" ]; then
    use_pull=1
  elif command -v go >/dev/null 2>&1 && command -v npm >/dev/null 2>&1; then
    use_pull=0
  elif [ -f "dist/${arch}/blade" ]; then
    use_pull=0
  else
    use_pull=1
  fi
  if [ "$use_pull" -eq 1 ]; then
    image="${BLADE_IMAGE:-${env_image:-linya9527/blade:0.9.53-dev}}"
    if grep -qE '^BLADE_IMAGE=' .env 2>/dev/null; then
      sed -i.bak "s|^BLADE_IMAGE=.*|BLADE_IMAGE=${image}|" .env
    else
      printf '\nBLADE_IMAGE=%s\n' "${image}" >> .env
    fi
    rm -f .env.bak
    info "拉取远程镜像 ${image} 并启动容器（不进行本地构建）…"
    docker compose pull blade
    docker compose up -d --no-build
  else
    if command -v go >/dev/null 2>&1 && command -v npm >/dev/null 2>&1; then
      info "构建本地 Docker 镜像（前端 + Go 单二进制）…"
      ./build.sh --docker
    else
      info "复用已存在的 dist/${arch}/blade"
    fi
    info "构建并启动容器…"
    docker compose up -d --build
  fi
  ok "启动完成 → http://localhost:19898"
  info "查看日志：docker compose logs -f blade"
}

# ── ② 本地编译运行 ──────────────────────────────
install_local(){
  echo "数据库安装方式："
  echo "  1) 连接已有 PostgreSQL"
  echo "  2) 用 Docker 起一个 PostgreSQL（需要 docker）"
  case "$(ask '选择' 1)" in
    2)
      ensure_docker
      local pw; pw="$(ask 'Postgres 密码（回车随机）' "$(rand)")"
      # 只绑 loopback（P42）：数据库端口是全网扫描前几名，不需要对外。
      docker run -d --name blade-pg -p 127.0.0.1:5432:5432 \
        -e POSTGRES_USER=blade -e POSTGRES_PASSWORD="$pw" -e POSTGRES_DB=blade \
        -v blade-pg:/var/lib/postgresql/data postgres:16-alpine
      DB_HOST=127.0.0.1 DB_PORT=5432 DB_USER=blade DB_PASS="$pw" DB_NAME=blade DB_SSL=disable ;;
    *)
      DB_HOST="$(ask '数据库地址' 127.0.0.1)"
      DB_PORT="$(ask '端口' 5432)"
      DB_USER="$(ask '账号' blade)"
      DB_PASS="$(ask '密码' '')"
      DB_NAME="$(ask '数据库名' blade)"
      DB_SSL="$(ask 'sslmode (disable/require)' disable)" ;;
  esac

  # 生成 config.json（**0600**：里面有数据库口令，别让同机其它用户读到）
  ( umask 077; cat > config.json <<JSON
{
  "database": {
    "host": "${DB_HOST}",
    "port": ${DB_PORT},
    "user": "${DB_USER}",
    "password": "${DB_PASS}",
    "dbname": "${DB_NAME}",
    "sslmode": "${DB_SSL}"
  }
}
JSON
  )
  ok "已生成 config.json"

  # go 环境检查
  command -v go >/dev/null 2>&1 || die "未检测到 Go，请先安装 Go（>=1.26）：https://go.dev/dl/"
  ok "Go: $(go version)"
  local version
  version="$(build_version)"
  ok "本地版本: ${version}"

  # 内嵌前端需要 node 出静态产物
  if command -v npm >/dev/null 2>&1; then
    info "构建前端静态产物…"
    ( cd web && npm ci && npm run build:static )
    rm -rf server/webui/dist && cp -r web/out server/webui/dist
    info "编译内嵌单二进制…"
    CGO_ENABLED=0 go build -tags embedui -trimpath -ldflags "-s -w -X main.version=${version}" -o blade ./cmd/blade
  else
    warn "未检测到 npm：将编译**不内嵌前端**的后端（前端需另跑 npm run dev）"
    CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${version}" -o blade ./cmd/blade
  fi
  ok "编译完成 → ./blade（${version}）"

  info "启动…（Ctrl-C 退出）"
  ./blade
}

echo "=============================="
echo "  BLADE 安装"
echo "  1) 全部 Docker 安装"
echo "  2) 本地运行（go 编译）"
echo "=============================="
case "$(ask '选择' 1)" in
  1) install_docker ;;
  2) install_local ;;
  *) die "无效选择" ;;
esac
