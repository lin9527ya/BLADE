# VPS 配置清单（一页）

> 适用：BLADE 发布包 + 容器化 PostgreSQL，公网**零入站**（Cloudflare Tunnel / Tailscale）。
> 这是"要什么、配什么、怎么验"的勾选表；完整步骤与原理见 [`deploy/README.md`](README.md) §八。

## 1. 机器规格

| 场景 | CPU / 内存 | 磁盘 |
|---|---|---|
| 轻量（1–2 任务、3 worker） | 2 vCPU / 2 GB | 30–40 GB SSD |
| **常规（推荐）** | **4 vCPU / 8 GB** | **80 GB SSD** |
| 重度（多任务、大字典/大流量采集） | 8 vCPU / 16 GB | 150 GB+ |

- OS：Debian 12 / Ubuntu 22.04+（amd64 或 arm64）
- 出站：**TCP 443/80 必须通**（LLM、GitHub 更新、扫描目标），DNS 可用，NTP 同步
- 入站：**默认一个不开**（见 §5 的两个例外）

## 2. 软件依赖

> Release 是静态二进制：VPS 上**不需要 Go / Node 构建链**（浏览器自动化除外）。

### 2.1 BLADE 运行必需

| 组件 | 要求 |
|---|---|
| BLADE | Release 里的 `blade-<ver>-linux-amd64.zip`（静态二进制） |
| PostgreSQL | 16（Docker `postgres:16-alpine` 即可），**只绑 `127.0.0.1:5432`** |
| Docker + compose | 可选：用来跑 PG（`install.sh` 可自动安装）；或直接使用 Docker Compose 全栈部署（见 §2.5）；用系统 PG 则不需要 |
| 基础命令 | `curl`（健康检查/初始化）、`unzip`（解包）、`openssl`（生成密码/证书排查）、`ca-certificates`、`tzdata` |
| 访问层 | cloudflared（推荐）或 Tailscale / SSH 隧道 |
| 系统 | systemd、bash/coreutils（系统自带，agent 的 Bash 依赖 `/bin/sh`） |

### 2.2 Agent 工具链（按打法安装）

**裸机 Release 不打包渗透工具**：agent 通过 Bash 调用，**缺什么只会在运行时失败**；Docker 镜像已预装常用工具与 Chromium（见 §2.5），下面仅适用于裸机部署。

**基础件**（几乎每个任务都会用到）：

```bash
sudo apt-get update
sudo apt-get install -y wget git python3 python3-pip python3-venv \
  ripgrep file tar dnsutils iputils-ping netcat-openbsd whois vim
```

**浏览器自动化**（browser MCP / `playwright-cli` 技能）：

```bash
curl -fsSL https://deb.nodesource.com/setup_20.x | sudo bash -
sudo apt-get install -y nodejs
sudo npm install -g @playwright/mcp @playwright/cli playwright
sudo env PLAYWRIGHT_BROWSERS_PATH=/opt/ms-playwright playwright install --with-deps chromium
sudo chmod -R a+rX /opt/ms-playwright
```

systemd unit 增加 `Environment=PLAYWRIGHT_BROWSERS_PATH=/opt/ms-playwright`。启用可选降权
（`BLADE_AGENT_USER`）后 HOME 会改写成 worker 家目录，装在某个用户 `~/.cache` 下的浏览器会找不到。

**扫描/利用工具**（按需选装，不要一次全塞）：

- 侦察：`nmap`、`subfinder`、`dnsx`、`httpx`、`naabu` 或 `masscan`、`tlsx`
- Web：`nuclei`（务必带 `nuclei-templates`）、`ffuf`、`gobuster` / `dirsearch`、`whatweb`、`nikto`、`katana`
- 利用/口令：`sqlmap`、`hydra`、`impacket`（pip）
- 字典：SecLists 放 `/opt/wordlists`，agent 可直接引用
- 代理：不认 `http_proxy` 的工具（如 nmap）配 `proxychains4`

安装位置统一放 `/usr/local/bin`，确保 `blade` 用户与可选的 `blade-worker` 都能在 PATH 里执行。
尽量用不需要 root 的用法（nmap 用 `-sT`）；masscan/SYN 扫描需要 `CAP_NET_RAW`，建议放到独立
执行节点，不要给主服务提权。

### 2.3 主机加固与运维

| 组件 | 用途 |
|---|---|
| ufw / fail2ban / unattended-upgrades | `deploy/vps-hardening.sh` 自动安装并配置 |
| jq / rsync / lsof / htop | API/JSON 排查、备份、连接与资源查看 |

### 2.5 Docker Compose 部署（可选，全新机器推荐拉取镜像）

> 完整 Docker 部署文档（前置条件、`.env` 变量表、镜像拉取/本地构建、升级备份、验收与排障）见 **[DOCKER.md](DOCKER.md)**。

全新机器没有 Go/npm 时可直接拉取发布镜像（镜像已含侦察/扫描/后渗透工具、Chromium/Playwright、nuclei 模板等）：

```bash
cp .env.example .env
# 必填：POSTGRES_PASSWORD、POSTGRES_APP_PASSWORD；可填 ANTHROPIC_API_KEY/OPENAI_API_KEY 或稍后在 UI 配置
# 拉取模式：在 .env 设置 BLADE_IMAGE=linya9527/blade:0.9.53-dev
docker compose pull blade
docker compose up -d --no-build   # 必须全栈启动（含 postgres、searxng）；只起 blade 会导致 web_search 不可用
```

- 本地构建模式（需要 Go 1.26+、npm、rsync）：不设 `BLADE_IMAGE`，执行 `./build.sh --docker && docker compose up -d --build`；`./install.sh` 在无 Go/npm 或设置 `BLADE_IMAGE` 时会自动走拉取模式。
- 镜像默认降权 `BLADE_AGENT_USER=blade-worker`；每个任务使用独立可写 `data/tasks/<id>/home`，`skills/` 只读，运行期不要假设能修改 skill 目录或全局 npm/pip。
- 浏览器位于 `/ms-playwright`，无 `DISPLAY` 时 browser MCP 自动使用 `--headless --no-sandbox`；compose 已配置 `shm_size: 1gb`。`/app/skills`、`/app/data` 为 bind mount。
- 容器内 `127.0.0.1` 是容器自身：本地 LLM/靶场/MCP 使用 `host.docker.internal`（compose 已默认加入 `extra_hosts`）；Android 真机需取消 `ADB_SERVER_SOCKET` 注释、按需挂载 `/dev/bus/usb` 并在宿主机运行 `adb -a -P 5037 nodaemon server`；iOS 需挂载 usbmuxd socket。
- 镜像预装工具见 `deploy/README.md`，`nxc`/`netexec`、`impacket`、`objection`、`dirsearch`、`wscat` 等已包含；Metasploit/Ghidra/BloodHound、`nikto`、`feroxbuster`、`arjun`、`graphw00f`、`graphql-voyager`、`gdb`、`pwsh`、`wedecode`/`unveilr`、`hermes-dec`/`hbctool`、`uv`/`uvx`、`kiterunner`、`wsrepl` 等不预装：优先用 `whatweb`/`nuclei`/`ffuf`/`gobuster`/`radare2`/`wscat` 等已有工具替代，确需时只在任务工作区（勿改只读 `skills/`）或独立执行节点安装，替代清单见 `deploy/README.md`。外部字典（SecLists/rockyou）不内置，可挂载到 `/opt/wordlists` 并确保 worker 可读，`skills/src-wordlist/wordlists/` 自带小字典可直接用。
- 容器 seccomp 拒绝 `ptrace`/`unshare`/`mount` 等：本地 gdb/r2 调试、strace、本地 frida attach 不可用；`masscan`/`nmap -sS` 需要 `CAP_NET_RAW`，默认 `cap_drop: ALL` 下使用 `nmap -sT` 或独立执行节点。
- SearXNG `data/searxng/settings.yml` 与 `limiter.toml` 为 root-only `0600`（`settings.yml` 含 `secret_key`，worker 不可读）；启动配置已显式将 `ahmia`/`torch` 标为 `inactive` 并生成 `limiter.toml`；出口 IP 被搜索引擎 403/超时或缺少反代头时仍需按网络环境配置 `SEARXNG_HTTP_PROXY`/`SEARXNG_HTTPS_PROXY`/反代头。
- 更新：拉取模式执行 `docker compose pull blade && docker compose up -d --no-build`；本地构建模式执行 `./build.sh --docker && docker compose up -d --build`。`0.9.x-dev`/dirty 构建会禁用页面一键更新；正式版本页面自更新写入 `blade_runtime` 命名卷（同镜像重建保留，镜像更新后自动重置为镜像版本，工具链仍来自镜像），Docker 部署优先用 compose 更新。
- 备份：`docker exec blade-postgres-1 pg_dump ...`（或 `pg_dump` 连数据库）+ 备份 `./data`、`./skills`、`.env`；`.env` 含数据库口令，不要提交到仓库。

### 2.4 不需要安装

- Go、Node/npm 构建链（浏览器自动化除外）
- nginx（Cloudflare Tunnel 可直接指向 `127.0.0.1:9898`）
- mitmproxy / tshark（流量捕获与 MITM 是内置的：`-proxy 127.0.0.1:9899`）
- PostgreSQL 客户端（备份用 `docker exec blade-pg pg_dump ...`）

**最小可用**：PostgreSQL + curl + unzip + ca-certificates + cloudflared/Tailscale + ufw/fail2ban。
能登录、能跑纯 HTTP/逻辑类任务；没有浏览器和扫描器时，浏览器技能与外部扫描会失败。

## 3. 目录与账号

```
/opt/blade/
├── blade            # 发布包二进制
├── start.sh         # 守护循环（退出码 75 = 自更新重启）
├── skills/          # 技能目录（随发布包/仓库）
├── data/            # 抓包、产物、工作区（持续增长，见 §6）
└── config.json      # 数据库 DSN，0600
```

```bash
sudo useradd --system --home /opt/blade --shell /usr/sbin/nologin blade
sudo chown -R blade:blade /opt/blade
```

## 4. 必配项（逐项勾）

| # | 项 | 值 / 命令 | 说明 |
|---|---|---|---|
| 1 | `config.json` | `{"database":{"host":"127.0.0.1","port":5432,"user":"blade","password":"…","dbname":"blade","sslmode":"disable"}}`，`chmod 600`，属主 `blade` | 密码用 `openssl rand -hex 24` 生成 |
| 2 | PostgreSQL | `docker run -d --name blade-pg -p 127.0.0.1:5432:5432 -e POSTGRES_USER=blade -e POSTGRES_PASSWORD="$PW" -e POSTGRES_DB=blade -v blade-pg:/var/lib/postgresql/data --restart unless-stopped postgres:16-alpine` | 端口绝不能公网可达 |
| 3 | systemd | `deploy/blade.service` → `/etc/systemd/system/`，`systemctl enable --now blade` | `User=blade`、`RestartForceExitStatus=75`、`BLADE_CONFIG=/opt/blade/config.json` |
| 4 | 监听面 | 裸机：`-addr` 保持 `127.0.0.1:9898`；`-proxy` 保持 `127.0.0.1:9899`。Docker：容器内是 `-addr :9898`（端口映射要求），宿主侧只发布 `127.0.0.1:9898` | 裸机**不要**改成 `:9898`；Docker 不要把容器内改成 loopback（会不可达） |
| 5 | 初始化 | **开公网入口之前**：`curl -X POST 127.0.0.1:9898/api/auth/init -H 'Content-Type: application/json' -d '{"password":"<强密码>"}'` | `/api/auth/init` 免认证，暴露后再初始化 = 接管窗口 |
| 6 | 防火墙 | `sudo deploy/vps-hardening.sh --hostname srv-01` + 云厂商安全组 | ufw 管 v4/v6；两层都要配 |
| 7 | 访问层 | Cloudflare Tunnel + Zero Trust Access（邮箱 OTP / Service Token），或 Tailscale `--ssh --shields-up` | 域名会进 CT 日志，Access 才是那道门 |
| 8 | LLM | 登录后在 UI 配 LLM Profile（Anthropic / OpenAI-compatible），Docker 也可在 `.env` 填 `ANTHROPIC_API_KEY`/`OPENAI_API_KEY` | 未配置时日志提示 `no LLM provider configured — engine idle`；key 存库或 `.env`，确认能出站访问 |
| 9 | 工具 | 裸机按 §2.2 安装实际要用的扫描器、浏览器与字典/templates；Docker 镜像已预装常用工具（见 §2.5） | agent 通过 Bash 调用，缺工具只会在运行时失败；外部字典仍需挂载/准备 |
| 10 | 授权边界 | 设置 `intercept_scope_mode`（建议 `ask`/`deny`）；按需配拦截规则、凭据预算 | 默认 `ask` 才会真正拦范围外目标 |
| 11 | 可选降权 | 裸机：`useradd --system --create-home --home-dir /var/lib/blade-worker blade-worker`；unit 改 `User=root` + `Environment=BLADE_AGENT_USER=blade-worker`。Docker：compose 默认已设 `BLADE_AGENT_USER=blade-worker` | 降权要求 root 启动，与裸机默认 unit 的 `User=blade` 冲突；`data/` 属主启动时自动交给 worker，任务使用独立 `data/tasks/<id>/home`；动态任务 UID 会向 `/etc/passwd`、`/etc/group` 追加 `blade-task-<id>`（供 OpenSSH getpwuid） |
| 12 | 主机标识 | 中性主机名；PTR 用厂商默认/中性值，**不要**写成 console 域名 | 别把 IP 和业务域名绑在一起 |

## 5. 零入站的两个例外

1. **反弹 shell / 任意 TCP 回连**：零入站下 VPS 收不到回连。需要这类打法时另配回连节点/公网监听器（Cloudflare Tunnel 只代理 HTTP，不解决任意 TCP）。
2. **出站 IP = 扫描源**：平台的扫描流量从 VPS 的 IP 出去，目标侧看到的是它。需要与 console 解耦时，用全局代理换出口，或拆成独立执行节点。

## 6. 备份、磁盘与更新

- **备份**：`pg_dump`（含 JWT 签名密钥与全部业务数据）+ `/opt/blade/data` + `config.json` + `skills/`
- **磁盘**：`data/` 里的抓包与产物持续增长；用平台的存储清理或外部监控，别等磁盘满
- **更新**：裸机用页面一键更新（`start.sh` 退出码 75）或替换二进制后 `systemctl restart blade`；Docker 用 `docker compose pull blade && docker compose up -d --no-build`（或本地重建后 `up -d --build`）；启动即幂等迁移，升级前先备份

## 7. 上线验收（过了才算完成）

- [ ] `ss -tlnp`：没有 `0.0.0.0:9898` / `*:9898` / 公网 5432
- [ ] 另一台机器 `nmap -Pn -p- <VPS IP>`：无开放端口（计划内的除外）
- [ ] `curl -m 5 http://<VPS IP>:9898/api/health`：连不上
- [ ] `curl https://<域名>/api/health`：只回 `{"ok":true}`，无 service/version
- [ ] IPv6：`ss -tlnp6` 无非 loopback 监听；`nmap -6 -p-` 同样无开放端口
- [ ] PTR 中性；域名只解析到 Cloudflare；`crt.sh` 无多余子域
- [ ] 上线 48 小时后复查 Shodan/FOFA/Quake/Censys/ZoomEye：仍"查无此机"
- [ ] 初始化已完成、Access 策略已生效、LLM 调用可用

> ①–⑩ 的完整命令与判据见 [`deploy/README.md` §六](README.md#六部署后自检照这个清单核一遍)。
