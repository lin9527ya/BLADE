# BLADE Docker 部署文档

本文面向**全新机器上的 Docker / Docker Compose 部署**，覆盖镜像拉取、本地构建、配置、验证、预装能力、安全边界、升级备份与排障。裸机 / systemd / 公网隐身部署见 [`README.md`](README.md)，VPS 一页检查表见 [`VPS-CHECKLIST.md`](VPS-CHECKLIST.md)。

> 统一入口：**先复制仓库（compose、`deploy/`、`skills/` 都来自仓库）再启动容器**：
>
> ```bash
> git clone https://github.com/lin9527ya/BLADE.git
> cd BLADE
> ```

---

## 1. 前置条件

| 项目 | 要求 |
|---|---|
| 操作系统 / 架构 | Linux **amd64**。当前发布镜像 `linya9527/blade:0.9.53-dev` 是单架构 `linux/amd64`；**arm64 机器**需本地构建或另行发布多架构镜像 |
| 容器运行时 | Docker Engine + Docker Compose v2（`docker compose version` 可用） |
| 权限 | 当前用户可访问 Docker daemon（在 `docker` 组，或使用 sudo/root）；`install.sh` 在 Linux 上可自动安装 Docker |
| 必填文件 | `.env`（至少设置 `POSTGRES_PASSWORD`、`POSTGRES_APP_PASSWORD`）；仓库内的 `docker-compose.yml`、`deploy/postgres-roles.sh`、`deploy/seccomp-blade.json`、`skills/` |
| 网络 | 可拉取 Docker Hub 镜像；可出站访问 LLM 与扫描目标；SearXNG 需要出网 |
| 端口 | 宿主 `127.0.0.1:19898`（管理端）和 `127.0.0.1:8888`（SearXNG）默认只绑 loopback；可通过 `.env` 改端口 |
| 资源建议 | 常规使用 4 vCPU / 8 GB 内存 / 80 GB 磁盘；可调 `BLADE_MEM_LIMIT`、`POSTGRES_MEM_LIMIT`、`SEARXNG_MEM_LIMIT` |

不需要安装：Go、Node/npm、PostgreSQL、SearXNG（拉取模式全部在容器内）。

---

## 2. 快速开始（全新机器）

### 2.1 一键脚本（推荐）

```bash
./install.sh
```

选择 **1) 全部 Docker 安装**。脚本会：

1. 检测 Docker / Compose；Linux 上缺失时询问后用 sudo 自动安装，并校验 `docker info`。
2. 没有 `.env` 时从 `.env.example` 生成，并询问：
   - Postgres 超级用户密码（可回车随机）
   - Postgres 应用账号 `blade_app` 密码（可回车随机）
   - `ANTHROPIC_API_KEY`（可留空，之后在 UI 配置）
3. 选择镜像来源：
   - **没有 Go/npm**，或 `.env`/环境变量已设置 `BLADE_IMAGE`：自动走拉取模式，执行  
     `docker compose pull blade && docker compose up -d --no-build`（全栈：postgres + blade + searxng）。
   - 有 Go 1.26+ / npm / rsync 且未设置 `BLADE_IMAGE`：执行 `./build.sh --docker` 后本地构建启动。
4. 启动完成后打开：<http://localhost:19898>（如改了 `BLADE_DOCKER_PORT`，用对应宿主端口）。

> 当前会话刚被加入 `docker` 组时，可能仍无权访问 daemon；脚本会提示重新登录或 `newgrp docker` 后重跑。

### 2.2 手动拉取发布镜像

```bash
cp .env.example .env
# 编辑 .env：
#   POSTGRES_PASSWORD=<随机强密码>
#   POSTGRES_APP_PASSWORD=<另一个随机强密码，勿与上面相同>
#   BLADE_IMAGE=linya9527/blade:0.9.53-dev
# 可选：ANTHROPIC_API_KEY / OPENAI_API_KEY / BLADE_LLM_* / SEARXNG_* / 端口
chmod 600 .env

docker compose pull blade
docker compose up -d --no-build   # 全栈启动：postgres + postgres-roles + blade + searxng
```

> 不要只执行 `docker compose up -d --no-build blade` 或 `up -d blade`：`searxng` 是伴生服务，只起 blade 会让 `web_search` 连接失败。

### 2.3 本机源码构建模式

不设置 `BLADE_IMAGE`（或删除/注释 `.env` 中的 `BLADE_IMAGE`），需要 Go 1.26+、npm、rsync：

```bash
cp .env.example .env
# 填 POSTGRES_PASSWORD、POSTGRES_APP_PASSWORD；保持 BLADE_IMAGE 未设置，BLADE_TAG 默认 local
./build.sh --docker            # 产出 dist/<arch>/blade（前端已内嵌）
docker compose up -d --build   # 构建镜像 blade:${BLADE_TAG:-local} 并启动全栈
```

> 本地构建的镜像名默认是 `blade:local`；发布模式镜像是 `linya9527/blade:0.9.53-dev`。修改代码后要重新 `./build.sh --docker && docker compose up -d --build`。

### 2.4 首启配置

1. 打开 <http://localhost:19898>，首次进入 `/setup` 设置管理员密码（或在未暴露公网前调用 `/api/auth/init`）。
2. 登录后在 UI 配置 LLM Profile（Anthropic / OpenAI-compatible），或在 `.env` 填 `ANTHROPIC_API_KEY` / `OPENAI_API_KEY` / `BLADE_LLM_*`。
3. 未配置 LLM 时 `docker compose logs blade` 会看到 `no LLM provider configured — engine idle`，这是提示不是进程错误；配置后即可创建/运行任务。
4. 自检：

```bash
curl -fsS http://127.0.0.1:19898/api/health
docker compose ps
docker compose logs --tail=100 blade
```

---

## 3. `.env` 配置说明

| 变量 | 默认 / 示例 | 作用 |
|---|---|---|
| `BLADE_IMAGE` | 注释为空；拉取模式填 `linya9527/blade:0.9.53-dev` | 非空时使用远程镜像；**设置后不要用 `--build` 期待覆盖它** |
| `BLADE_TAG` | `local` | 本地构建模式镜像 `blade:<tag>` |
| `BLADE_DOCKER_PORT` | `19898` | 宿主 loopback 映射端口（容器内固定 `:19898`） |
| `POSTGRES_USER` / `POSTGRES_DB` | `blade` / `blade` | 超级用户与数据库名 |
| `POSTGRES_PASSWORD` | 必填，示例值不可用于生产 | 超级用户密码；只用于 `postgres` 与一次性 `postgres-roles` |
| `POSTGRES_APP_USER` | `blade_app` | 控制面使用的最小权限应用账号 |
| `POSTGRES_APP_PASSWORD` | 必填 | 应用账号密码；必须与超级用户密码不同 |
| `ANTHROPIC_API_KEY` / `OPENAI_API_KEY` | 留空 | 可选，也可在 UI 配置 |
| `BLADE_LLM_PROVIDER` / `BLADE_LLM_MODEL` / `BLADE_LLM_BASE_URL` / `BLADE_LLM_PROXY` | 留空 | 可选 LLM 覆盖项 |
| `SEARXNG_IMAGE_PREFIX` / `SEARXNG_TAG` | `docker.io/` / `2026.12.16-8394d4f5b` | SearXNG 镜像源前缀与版本 |
| `SEARXNG_PORT` | `8888` | 宿主 loopback 上的 SearXNG 映射端口（容器内 `8080`） |
| `SEARXNG_HTTP_PROXY` / `SEARXNG_HTTPS_PROXY` | 留空 | SearXNG 出站代理；出口 IP 被搜索引擎 403 时配置 |
| `BLADE_MEM_LIMIT` / `POSTGRES_MEM_LIMIT` / `SEARXNG_MEM_LIMIT` | `8g` / `1g` / `1g` | 容器内存上限 |
| `BLADE_PIDS_LIMIT` | `4096` | blade 容器进程数上限 |
| `BLADE_AGENT_USER` | `blade-worker` | agent 降权用户；compose 默认开启 |
| `BLADE_REQUIRE_SANDBOX_HARDENING` | `1` | 启动时校验 worker 的 `CapEff=0 / NoNewPrivs=1 / Seccomp=2`，不满足则拒绝启动 |
| `BLADE_AGENT_PER_TASK_UID` | 默认开启 | 每任务独立 UID/GID；设为 `0` 可关闭（不推荐）；`BLADE_AGENT_UID_BASE` 可调基数（默认 200000） |

> `.env` 含数据库口令，不要提交到 Git，建议 `chmod 600 .env`；不要把管理员密码或 API Key 贴到日志/工单里。

---

## 4. Compose 服务与数据目录

| 服务 | 说明 |
|---|---|
| `postgres` | PostgreSQL 16（镜像 digest 固定）；数据在命名卷 `pgdata`；只暴露容器内 5432 |
| `postgres-roles` | 一次性初始化：创建 `blade_app`、`pg_trgm`、转移对象属主；正常结束时 `Exited (0)` |
| `blade` | 控制面 + 前端 + MITM 录制代理（容器内 `:19898`、`127.0.0.1:9899`）；宿主默认映射 `127.0.0.1:19898:19898` |
| `searxng` | 自建 SearXNG 伴生搜索；容器内 `:8080`，宿主默认映射 `127.0.0.1:8888:8080`；由 blade 启动时生成配置 |

持久化位置：

- 命名卷：`pgdata`（PostgreSQL）、`console_tls`（`/app/.blade-tls`）、`blade_runtime`（`/app/runtime`，容器内页面自更新的持久化运行目录）。
- 宿主 bind mount：`./data` → `/app/data`、`./skills` → `/app/skills`、`./data/searxng` → `/etc/searxng`。
- `.env` 位于仓库根目录；`data/searxng/settings.yml`、`limiter.toml` 由 BLADE 生成为 `0600`，`blade-worker` 不可读。
- JWT 签名密钥以数据库为权威（重启/重建后可继续登录）；备份数据库 + `./data` + `./skills` + `.env` 即可迁移。

---

## 5. 镜像内能力与边界

### 5.1 已预装

- 侦察/扫描：`nmap`、`nuclei`（含 `/opt/nuclei-templates` 固定模板）、`ffuf`、`httpx`、`subfinder`、`katana`、`naabu`、`dnsx`、`gobuster`、`dirsearch`、`whatweb`、`masscan`、`sqlmap`、`hydra`
- 后渗透/协议：`ssh`、`sshpass`、`scp`、`smbclient`、`mysql`、`proxychains4`、`chisel`、`nxc`/`netexec`、`impacket`（`impacket-*` 包装）
- 移动端/分析：`adb`、`jadx`、`apktool`、`frida`、`objection`、`idevice_id`/`ideviceinfo`/`iproxy`、`killwxapkg`、`radare2`
- 浏览器：Chromium 156 / Playwright / Playwright MCP / Playwright CLI / `puppeteer-core` / `wscat`；`PLAYWRIGHT_BROWSERS_PATH=/ms-playwright`，`/usr/local/bin/chromium` 可用
- 基础：`curl`、`jq`、`git`、`ripgrep`、`python3`、`ruby`、`php`、`node`/`npm`、`tcpdump`、`file`、`strings`/`objdump`/`readelf`、`yara`、`binwalk`、`john`、`hashcat` 等

### 5.2 未预装的可选工具（按需在任务工作区安装或使用替代）

镜像**不预装** `nikto`、`feroxbuster`、`arjun`、`graphw00f`、`graphql-voyager`、`gdb`、`pwsh`、`wedecode`/`unveilr`、`hermes-dec`/`hbctool`、`uv`/`uvx`、`kiterunner`、`wsrepl` 等。替代方案：

- `nikto` → `whatweb` + `nuclei` 模板 + 手工 HTTP
- `feroxbuster` → `ffuf` / `gobuster` / `dirsearch`
- `arjun` → `ffuf` / `gobuster` 参数 fuzz 或自带 `python3`
- `graphw00f` / `graphql-voyager` → `curl` introspection / 平台 `api_contract`
- `gdb` → `radare2` / `objdump` / `readelf` / `strings`（容器 seccomp 本就禁止 ptrace）
- `pwsh` → 用 `python3` / `bash` / `ruby` / `perl` / `php` / `node` 改写 PoC
- `wedecode`/`unveilr` → 平台 `mobile_decompile_audit` + `killwxapkg`
- `hermes-dec`/`hbctool` → 内置 `ExtractHermesStrings` + `jadx`/`apktool`/`radare2`
- `uv`/`uvx` → `python3 -m pip` / `python3 -m venv` / `npx --no-install`

`skills/` 是只读 bind mount；不要在 `skills/` 目录里 `npm install` / `pip install`，需要临时依赖时放到任务工作区（OUTDIR）或挂载外部目录。NetExec 的 `certipy`/NFS 可选模块未装，`smb`/`winrm`/`mssql`/`ldap` 核心协议可用。

### 5.3 浏览器、任务 HOME 与隔离

- 默认 `BLADE_AGENT_USER=blade-worker`，worker 以 uid 999 运行；每个任务默认独立 UID/GID（`data/tasks/<id>/home` 作为可写 HOME/缓存/TMPDIR），不同任务不共享 HOME。
- 动态任务 UID 会向容器 `/etc/passwd`、`/etc/group` 追加 `blade-task-<id>` 条目，保证 `ssh`/`ssh-keygen` 等依赖 `getpwuid` 的工具可用；容器重建后按需重建。
- 无 `DISPLAY` 时 browser MCP 自动使用 `--headless --no-sandbox`；`shm_size: 1gb` 已配置。`Playwright`/`puppeteer-core` 全局可用，`RECON_PLAYWRIGHT=/usr/local/lib/node_modules/playwright`、`CHROMIUM=/usr/local/bin/chromium` 已注入。
- 容器 seccomp 拒绝 `ptrace`、`unshare`、`mount`、`bpf`、`keyctl`、`io_uring` 等；本地 gdb/r2 调试、strace、本地 frida attach、依赖 user namespace 的子工具不可用，frida 连接远端设备仍可用。
- 容器默认 `cap_drop: ALL`：`masscan`/`nmap -sS` 需要 `CAP_NET_RAW`，请用 `nmap -sT` 或独立执行节点，不要为了扫描给主服务加能力。

### 5.4 外部字典与宿主挂载示例

外部字典（SecLists / rockyou）不内置；挂载到 `/opt/wordlists` 并确保 worker 可读，可写本地 `docker-compose.override.yml`：

```yaml
services:
  blade:
    volumes:
      - /opt/wordlists:/opt/wordlists:ro
```

Android 真机/模拟器：取消 `docker-compose.yml` 中 `ADB_SERVER_SOCKET: tcp:host.docker.internal:5037` 注释（或 override），按需挂载 `/dev/bus/usb:/dev/bus/usb`，宿主机运行 `adb -a -P 5037 nodaemon server`。iOS 需挂载宿主机 usbmuxd socket 到容器（Linux 常见为 `/run/usbmuxd:/var/run/usbmuxd`，按实际路径调整）。

容器内 `127.0.0.1` 是容器自身：宿主本地 LLM / 靶场 / MCP 请使用 `host.docker.internal`（compose 已默认配置 `extra_hosts: host.docker.internal:host-gateway`），并确保宿主服务监听可达地址。

---

## 6. 安全默认值

- `postgres`、`postgres-roles`、`blade`、`searxng` 均配置 `cap_drop: ALL`、`no-new-privileges:true` 与 `deploy/seccomp-blade.json`；`blade` / `postgres` / `searxng` 只加回运行所需的最小 capability（见 `docker-compose.yml`）。
- `blade` 容器内 root 仅用于启动后 setuid 降权；worker 子进程 `CapEff=0`、`NoNewPrivs=1`、`Seccomp=2`，由 `BLADE_REQUIRE_SANDBOX_HARDENING=1` 启动时强制校验。
- 控制面连接 `blade_app` 非超级用户；超级用户口令只在 `postgres` 和一次性 `postgres-roles` 中可见。
- `data` 目录、任务受保护子目录、`jwt.key`/`config.json`/`.env`/SearXNG 配置权限由 BLADE 启动时自动收紧；不要手工 `chmod -R 777 data`。
- 不要修改 compose 把 `127.0.0.1:19898` 改成 `0.0.0.0:19898`；公网访问请走 Cloudflare Tunnel 或 SSH 隧道，参考 [`README.md`](README.md) 与 [`VPS-CHECKLIST.md`](VPS-CHECKLIST.md)。

---

## 7. 升级、备份与恢复

### 7.1 升级

**拉取模式（推荐）**：

```bash
# 先备份（见 7.2）
docker compose pull blade
docker compose up -d --no-build     # 只重建有变化的服务；启动时幂等迁移 schema
docker compose ps
docker compose logs --tail=100 blade
curl -fsS http://127.0.0.1:${BLADE_DOCKER_PORT:-19898}/api/health
```

**本地构建模式**：

```bash
./build.sh --docker
docker compose up -d --build
```

- 页面「一键更新」对 `0.9.53-dev` / 本地 dirty 构建禁用；Docker 部署请用 `docker compose pull` 或重新构建。
- **Docker 内页面一键更新（正式版本可用）**：新 `blade` 由 `start.sh` 放入 `blade_runtime` 命名卷的 `/app/runtime/blade`。同镜像重建容器会保留已更新程序；执行 `docker compose pull` / 本地重建镜像后，`start.sh` 检测镜像内 `/app/blade` 摘要变化，会把运行卷重置回新镜像的版本，因此**拉取新镜像始终以镜像为准**。容器内更新不会更新 Playwright/nmap 等镜像工具链，正式升级仍优先用镜像更新。
- 拉取模式升级不会改变 `./data`、`./skills`、`.env`、`pgdata` 和 `blade_runtime`；变更前先备份数据库。
- 如更换 `.env` 中镜像 tag，先确认新 tag 的架构/内容；升级后看 `docker compose ps` 与日志。

### 7.2 备份

```bash
mkdir -p backup
chmod 700 backup

# 1) PostgreSQL 逻辑备份（在容器内用超级用户连接本地库）
docker compose exec -T postgres sh -c \
  'PGPASSWORD="$POSTGRES_PASSWORD" pg_dump -h 127.0.0.1 -U "$POSTGRES_USER" -d "$POSTGRES_DB" -Fc' \
  > "backup/blade-db-$(date +%Y%m%d-%H%M%S).dump"

# 2) 工作区与配置（data 含流量/证据/JWT 副本/任务目录；skills 与 .env 按需）
sudo tar -czf "backup/blade-data-$(date +%Y%m%d-%H%M%S).tar.gz" data skills .env
```

- 备份文件含密钥/业务数据，权限保持 `600` 并异地保存。
- `pgdata` 命名卷不需要在运行中直接复制；用 `pg_dump` 得到一致快照。若使用自定义 `console_tls` 卷，可按需用临时容器打包该卷。
- `blade_runtime` 只需在“不准备拉新镜像、但要保留容器内自更新后的程序”时额外备份；正常情况下拉取/重建镜像即可恢复。
- `docker compose down` 默认保留命名卷与 bind 目录；`docker compose down -v` 会删除 `pgdata`/`console_tls`/`blade_runtime` 命名卷（**不可恢复**），但不会删除 `./data`、`./skills`。

### 7.3 恢复

```bash
docker compose stop blade
# 解压 data/skills/.env 到仓库根目录（先确认目标路径）
sudo tar -xzf backup/blade-data-<时间戳>.tar.gz -C .

docker compose up -d postgres
# 等待 postgres healthy 后再恢复数据库：
docker compose exec -T postgres sh -c \
  'PGPASSWORD="$POSTGRES_PASSWORD" pg_restore -h 127.0.0.1 -U "$POSTGRES_USER" -d "$POSTGRES_DB" --clean --if-exists' \
  < backup/blade-db-<时间戳>.dump

docker compose up -d --no-build
curl -fsS http://127.0.0.1:${BLADE_DOCKER_PORT:-19898}/api/health
```

恢复后检查任务列表、证据引用、SearXNG 搜索和最近日志；建议先在测试项目/临时目录验证备份可恢复。

---

## 8. 排障

| 现象 | 处理 |
|---|---|
| `请在 .env 设置 POSTGRES_PASSWORD` / `POSTGRES_APP_PASSWORD` | 没有 `.env` 或字段为空；`cp .env.example .env`，填两个不同强密码；不要用示例口令 |
| `docker compose pull` 报 denied / no matching manifest | 确认 tag 存在且当前是 `linux/amd64`；arm64 需本地构建或发布多架构镜像；检查 Docker Hub 网络/限流 |
| `docker compose up -d --no-build` 找不到本地镜像 | 未设置 `BLADE_IMAGE` 且本地没有 `blade:local`；设置 `BLADE_IMAGE=linya9527/blade:0.9.53-dev` 并 `pull`，或走本地 `up -d --build` |
| `blade` 一直 unhealthy | `docker compose logs --tail=200 blade`；看是否缺 LLM（正常提示但不会让 health 失败）、seccomp 文件路径缺失、数据库口令不匹配或端口冲突 |
| `port is already allocated` | 修改 `.env` 的 `BLADE_DOCKER_PORT` / `SEARXNG_PORT` 后 `docker compose up -d --no-build` |
| `no LLM provider configured — engine idle` | 在 UI 配置 LLM Profile，或在 `.env` 填 `ANTHROPIC_API_KEY` / `OPENAI_API_KEY` / `BLADE_LLM_*` 后重建 |
| SearXNG 日志 403 / 超时 / `X-Forwarded-For ...` | 403 多为出口 IP 被搜索引擎限制，配置 `SEARXNG_HTTP_PROXY`/`SEARXNG_HTTPS_PROXY`；`X-Forwarded-For` 为无反代头直接访问的提示，不影响 `/search` 200；`ahmia`/`torch` 已 `inactive`，`limiter.toml` 自动生成 |
| browser MCP / Chromium 启动失败 | 确认使用完整镜像（含 `/ms-playwright`），不要覆盖 `PLAYWRIGHT_BROWSERS_PATH`；`shm_size: 1gb` 保持；无 `DISPLAY` 自动 headless/no-sandbox |
| agent 里 `ssh` 报 `No user exists for uid ...` | 动态 per-task UID 会写 `blade-task-<id>` 到 `/etc/passwd`；确认容器以 root 启动且 `/etc/passwd` 可写（不可用只读 rootfs 替代默认 compose） |
| skill 里 `npm install` / `pip install` 失败 | `skills/` 只读；使用镜像预装依赖，或复制脚本到任务 OUTDIR 安装；不要把依赖装进 `skills/` |
| 字典不存在 | 外部字典不内置；把 SecLists/rockyou 挂载到 `/opt/wordlists` 并确认 worker 可读，或使用 `skills/src-wordlist/wordlists/` |
| 页面一键更新后重建容器版本变化 | `blade_runtime` 卷按镜像二进制摘要自动同步：同镜像重建保留更新、镜像更新重置为新镜像版本；若需要完全以镜像为准可删除 `blade_runtime` 卷后 `docker compose up -d --no-build`（会丢弃容器内更新） |
| 容器 OOM / 浏览器崩溃 | 调高 `BLADE_MEM_LIMIT`（默认 `8g`）/`POSTGRES_MEM_LIMIT`/`SEARXNG_MEM_LIMIT`，确认宿主有足够内存；保持 `shm_size: 1gb` |
| 想清理旧镜像 | `docker image prune -f`；不要用 `docker system prune -a --volumes` 误删数据库卷 |

---

## 9. 部署验收清单

```bash
# 配置渲染与语法
docker compose config >/dev/null && echo compose-config-ok

# 服务状态（postgres/blade healthy；postgres-roles Exited 0 正常；searxng Up）
docker compose ps -a

# 管理端健康
curl -fsS "http://127.0.0.1:${BLADE_DOCKER_PORT:-19898}/api/health"

# 容器内工具/浏览器（降权 worker）
docker compose exec blade sh -c 'chromium --version; nxc --version; nuclei -version'
docker compose exec blade su -s /bin/sh blade-worker -c 'curl --version >/dev/null; chromium --version'

# SearXNG 搜索与配置权限
curl -fsS "http://127.0.0.1:${SEARXNG_PORT:-8888}/search?q=test&format=json" >/dev/null && echo searxng-ok
docker compose exec blade sh -c 'stat -c "%a %n" /app/data/searxng/settings.yml /app/data/searxng/limiter.toml'

# 日志无 fatal/panic（首次未配 LLM 时 engine idle 属正常提示）
docker compose logs --tail=200 blade
```

- [ ] `.env` 两个数据库口令已替换为强随机值且不同
- [ ] 已设置 `/setup` 管理员密码与 LLM
- [ ] `docker compose ps` 中 `blade` / `postgres` healthy，`postgres-roles` Exited 0
- [ ] `/api/health`、SearXNG `/search?format=json` 均返回 200
- [ ] 浏览器 / `nxc` / `nuclei` 在 worker 下可用
- [ ] 数据目录与备份路径已规划，`.env` 权限为 600
- [ ] 确认管理端只监听 `127.0.0.1`，公网访问走 Tunnel/SSH/反代 + 防火墙
