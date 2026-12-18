<div align="center">

# BLADE

AI 自主渗透测试系统（Go 后端 + Next.js 前端）

</div>

---

## 截图预览

| 仪表盘（总览 / Token 消耗 / 活动流） | 任务列表 |
| :---: | :---: |
| ![仪表盘](screenshots/dashboard.png) | ![任务](screenshots/tasks.png) |

| 任务 · 执行过程（会话 / 工具调用） | 探索链路 |
| :---: | :---: |
| ![执行过程](screenshots/sessions.png) | ![探索链路](screenshots/graph.png) |

| 发现 | 资产 |
| :---: | :---: |
| ![发现](screenshots/findings.png) | ![资产](screenshots/assets.png) |

| 资产覆盖图（力导向布局 · 已测高亮 · 节点折叠展开） |
| :---: |
| ![资产覆盖图](screenshots/assets_test.png) |

| 流量录制 | 人在环路对话 |
| :---: | :---: |
| ![流量](screenshots/traffic.png) | ![对话](screenshots/chat.png) |

| Agent 管理 | LLM 配置 |
| :---: | :---: |
| ![Agent](screenshots/agents.png) | ![LLM](screenshots/llm.png) |

| 拦截审批 | 后端日志 |
| :---: | :---: |
| ![拦截](screenshots/intercept.png) | ![日志](screenshots/logs.png) |


---

## 审批记录详情

全局「审批记录」、任务内「拦截审批」及对话中的审批卡片均支持展开查看详情。展示结构参考
[AegisHook 的审批详情组件](https://github.com/RuoJi6/AegisHook/blob/main/web/src/components/CallDetail.vue)，沿用 BLADE 的组件和主题：


## IM 控制（钉钉 / 飞书）

支持通过钉钉 Stream 模式、飞书长连接在手机上查看任务、创建任务、暂停/继续、编辑任务元数据与资产范围；不需要公网回调，BLADE 仍只监听本机。支持结构化命令与自然语言，按 viewer/operator 分离权限，并强制收紧 IM 运行的工具面。

配置步骤、命令清单与排障见 **[`docs/IM控制使用说明.md`](docs/IM控制使用说明.md)**。

---

## 打法库 Markdown 导入

打法库支持导入 `.md` / `.markdown` 文档：先由当前激活的 LLM 按结构化 schema 抽取打法草案，前端展示可编辑预览，人工确认后再写入。导入卡固定为 `low` 置信度、不设置目标指纹，因此只作为人工参考，不会自动参与指纹匹配；需要自动匹配时，请在打法编辑页补充真实资产的指纹。

导入卡使用空指纹；同一「空指纹 + technique_key」的重复导入会被跳过，已带指纹的实战验证卡不会被导入覆盖。文档内容会发送到当前激活的 LLM 配置，导入前请确认文档不含不应外发的敏感信息。

---

## 资产同步（ScopeSentry）

支持从 [ScopeSentry](https://github.com/Autumn-27/ScopeSentry) 直接同步资产数据，免去重复收集：

- 在「**资产同步**」页填 ScopeSentry 的地址与 API Key，接入数据源；
- 按**项目**或**任务**维度选择要同步的目标与资产类型（域名 / 子域 / IP / 端口 / 站点 / 端点…）；
- 一键导入并按公司资产范围归并，直接进入 BLADE 的资产图供 agent 探索使用。

---

## 安装

> 依赖数据库 **PostgreSQL**；探索需配置 **LLM**（`ANTHROPIC_API_KEY` 或 `OPENAI_API_KEY`，也可在 UI 里配）。
>
> **Docker 部署完整指南**（全新机器前置条件、`.env` 变量表、镜像拉取/本地构建、升级备份、验收与排障）：[`deploy/DOCKER.md`](deploy/DOCKER.md)。公网隐身部署见 [`deploy/README.md`](deploy/README.md)。

### 方式一：一键安装脚本（推荐）

```bash
git clone https://github.com/lin9527ya/BLADE.git
cd BLADE
./install.sh
```

脚本会：检测 / 自动安装 Docker → 让你选 **① 全部 Docker** 或 **② 本地编译运行**：

- **① 全部 Docker**：自动生成/沿用 `.env`（询问数据库密码，可回车随机）→ 有 Go/npm 且未设置 `BLADE_IMAGE` 时本地构建；无 Go/npm 或已设置 `BLADE_IMAGE` 时拉取远程镜像（默认 `linya9527/blade:0.9.53-dev`）→ 全栈启动 postgres + blade + searxng。
- **② 本地运行**：选数据库（连已有 / 用 Docker 起一个）→ 生成 `config.json` → `go` 编译内嵌单二进制 → 启动。

Docker 默认端口为 **19898**；装好后打开 **http://localhost:19898**（首次进入 `/setup` 设置管理员密码）。

### 方式二：Docker Compose（手动）

```bash
git clone https://github.com/lin9527ya/BLADE.git
cd BLADE
cp .env.example .env          # 填 POSTGRES_PASSWORD、POSTGRES_APP_PASSWORD、可选 ANTHROPIC_API_KEY
./build.sh --docker           # 产出 dist/<arch>/blade（前端已内嵌）
docker compose up -d --build  # 本地构建镜像并全栈启动（含 postgres、searxng）
# → http://localhost:19898
```

也可以直接拉取 Docker Hub 镜像运行（全新机器无需 Go/npm，推荐）：先 `cp .env.example .env` 并填写
`POSTGRES_PASSWORD`、`POSTGRES_APP_PASSWORD`，在 `.env` 中设置
`BLADE_IMAGE=linya9527/blade:0.9.53-dev`，然后执行：

```bash
docker compose pull blade
docker compose up -d --no-build   # 全栈启动（含 postgres、searxng；不要只启动 blade，否则 web_search 不可用）
```

不设置 `BLADE_IMAGE` 时保持本地 `build: .` 构建模式（镜像名 `blade:${BLADE_TAG:-local}`），需要先执行
`./build.sh --docker` 产出 `dist/<arch>/blade`（或机器上有 Go 1.26+、npm、rsync 时由 `./install.sh` 自动构建）。
`./install.sh` 在无 Go/npm 或设置 `BLADE_IMAGE` 时会自动走远程镜像拉取模式。

镜像已预装常用工具（ripgrep/curl/vim/npm/nmap、移动端 adb/jadx/apktool/frida、后渗透 ssh/sshpass/smbclient/mysql/nxc/impacket、侦察 nuclei/ffuf/httpx/subfinder/katana/naabu/dnsx/gobuster、sqlmap/hydra/proxychains4/chisel、Chromium/Playwright 等；版本在 Dockerfile 固定）；
`./skills` 与 `./data` 以绑定挂载持久化。容器内 Playwright 浏览器使用共享路径 `/ms-playwright`，worker 降权后可正常启动；浏览器自动化默认无头（无 DISPLAY 时自动补 `--headless`/`--no-sandbox`）。
首次启动需在页面或 `.env` 配置 LLM（未配置时日志会提示 `no LLM provider configured — engine idle`）。完整操作、变量说明与排障见 [`deploy/DOCKER.md`](deploy/DOCKER.md)；Android/iOS 真机、宿主本地 LLM/MCP、外部字典、未预装可选工具及其替代方案、容器内 ptrace/masscan 限制见 `deploy/DOCKER.md` 与 `deploy/README.md`。

远程 MCP 可在系统设置中选择 `http`（Streamable HTTP）或 `sse`（旧版 SSE）。
旧版 SSE 服务通常使用 `GET /sse` 建立事件流，再通过服务返回的
`/message?sessionId=...` 接收 JSON-RPC 请求；配置时将 URL 填为 `/sse`，请求头按
`Authorization=Bearer <token>` 填写。

### 方式三：下载预编译二进制（Releases）

到 [Releases](https://github.com/lin9527ya/BLADE/releases) 下载对应平台的 zip，解压后得到 `blade` + `start.sh`（Windows 为 `start.bat`）+ `skills/` + `config.example.json`：

```bash
cp config.example.json config.json   # 填好 database 连接
./start.sh                           # → http://localhost:9898
```

> 请用 `start.sh` / `start.bat` 启动，而不是直接跑 `./blade`。它是个守护脚本：程序退出后按退出码决定是否重新拉起，**页面上的[一键更新](#方式一页面一键更新推荐)靠它完成换装**。直接运行 `./blade` 时更新完就不会被拉起了。
> 后台常驻：`nohup ./start.sh >blade.log 2>&1 &`。

### 方式四：从源码编译单二进制

```bash
# 1) 前端静态导出
cd web && npm ci && npm run build:static && cd ..
# 2) 拷进内嵌目录
cp -r web/out server/webui/dist
# 3) 编译（-tags embedui 才内嵌前端）
CGO_ENABLED=0 go build -tags embedui -o blade ./cmd/blade
./start.sh
```

### 方式五：构建跨平台 Release 压缩包

`build.sh` 会先构建并嵌入前端，再使用 Go linker 去除调试信息，并将发布文件压缩为 zip。Release 模式默认生成 Linux amd64/arm64、macOS amd64/arm64 和 Windows amd64 的 zip 包：

```bash
./build.sh --release
# 产物：dist/blade-0.3.3-*.zip
```

UPX 自解压二进制可能与部分 Linux 内核、虚拟化环境或安全策略不兼容，因此默认不启用。可用 `BLADE_TARGETS` 自定义目标；确认目标运行环境兼容时，可显式传入 `--upx` 进一步缩小二进制：

```bash
BLADE_TARGETS=linux/amd64,windows/amd64 ./build.sh --release
./build.sh --target linux/amd64 --upx
```

---

## 更新升级

> 升级只换程序、不动数据：Postgres 数据卷 `pgdata`、`./data`（工作区、流量、SQLite 等）、`./skills` 都会保留；登录态也不受影响——签名密钥存在库里（`server/auth.go` 的 `jwtKeySetting`），换二进制、换目录、双开都共用同一把。**数据库迁移无需手动执行**——`blade` 每次启动会幂等重跑 `schema.sql`（含 `ADD COLUMN` / `CREATE INDEX IF NOT EXISTS`），即“重启即迁移”。升级前仍建议先备份 `./data` 与数据库。

### 方式一：页面一键更新（推荐）

在 **系统配置** 页（侧边栏「系统配置」→ `/system/settings`）的**版本与更新**卡片里，可以直接检查并安装新版本，无需登录服务器。

点「更新」后：下载当前平台的发布包 → 比对 Release 的 `SHA256SUMS` → 用 `-h` 冒烟测试新二进制 → 暂存为 `blade.new` → 程序退出，由 `start.sh` / `start.bat` 重新拉起并完成换装。页面会自动等到新版本上线后刷新。

- **失败不会留下坏程序**：校验或冒烟不通过就丢弃暂存件、继续跑当前版本；换装后的新版若连续 3 次启动失败，会自动回滚到 `blade.old`（失败的那个留作 `blade.failed` 供排查）。
- **随时可回退**：上一版本保留为 `blade.old`，卡片上有「回滚到上一版本」。注意数据库结构不会回退。
- **更新会中断正在运行的任务**——更新即重启，请在空闲时进行。
- **开发构建不给更新**：版本号是 `dev` 或 `git describe` 带后缀时禁用，避免正式版覆盖掉本地调试的二进制。
- **Docker 下只换程序、不换镜像**：容器内页面一键更新会写入持久化运行卷 `blade_runtime`，同镜像重建容器仍保留已更新程序；但不会更新镜像里的 playwright / nmap 等工具链，拉取或重建新镜像后会以镜像内版本为准（`start.sh` 自动同步）。拉取模式更新用 `docker compose pull blade && docker compose up -d --no-build`；本地构建模式用 `./build.sh --docker && docker compose up -d --build`。详见 [`deploy/DOCKER.md`](deploy/DOCKER.md)。
- **页面更新不会同步 `skills/`**：一键更新只替换二进制；内置技能（如 `skills/coldcoffee`）需要按方式四覆盖 `skills/`，或重建 Docker 镜像后才会出现在技能列表里。旧库里新增的默认可见性行是安全的，技能文件缺失时它只是不生效。
- 访问 GitHub 需要代理时，在同一页面配置**全局代理**即可，更新链路会走它。更新只从 GitHub 域名下载并强制 HTTPS。

> **⚠️ 这条链路信任什么**：更新包与它的 `SHA256SUMS` 取自 GitHub 的**同一个 release**，所以校验和保证的是
> 「传输完整、没有损坏」，**不保证「这份 release 是谁发布的」**——信任的终点是「GitHub 服务的是本仓库账号
> 发布的那个 release」。也就是说：**本仓库的 GitHub 账号（或 GitHub 侧）被攻破并被用来发版，更新会照常装上**。
> 它也覆盖不到构建期依赖：`go.mod` 里 `norma` 指向的维护线仓库若被投毒，构建产物带毒而全链路校验照样通过。
>
> 这是**完整性校验，不是来源认证**，属有意的取舍——来源认证需要一把**离线保存的签名私钥**（放进 CI
> secrets 等于和账号同属一个信任边界，签了等于没签），代价是每次发版多一步人工签名，本项目不值这个摩擦。
>
> 实际风险已被几件事收窄：**更新是你点出来的、不是自动的**（点之前可以看一眼 release 说明）；校验或冒烟
> 不过就丢弃暂存件、继续跑当前版本；换装前再校验一次暂存件；新版连续 3 次起不来会回滚。**若你把这个实例
> 开放给别人用，请自行评估这条信任边界是否可接受。**

### 方式二：一键更新脚本

```bash
cd BLADE
./update.sh
```

脚本先可选 `git pull` 拉取最新代码，再让你选 **① Docker 更新** 或 **② 本地编译更新**（与 `install.sh` 对应）：

- **① Docker**：可指定本地镜像 tag（回车沿用 `.env` 的 `BLADE_TAG`，缺省 `local`）→ `./build.sh --docker` → `docker compose up -d --build blade`（换新镜像重启即自动迁移）。
- **② 本地**：重建前端静态产物 → 重新编译 `./blade`（完成后重启进程生效）。

### 方式三：Docker Compose（手动）

```bash
cd BLADE
git pull                       # 更新 compose / 脚本（可选）

# 拉取模式（推荐，需在 .env 设置 BLADE_IMAGE=linya9527/blade:0.9.53-dev）
docker compose pull blade
docker compose up -d --no-build     # 全栈启动/更新；不要只起 blade，searxng 是伴生服务

# 或本地构建模式（未设置 BLADE_IMAGE，需要 Go 1.26+ / npm / rsync）
./build.sh --docker
docker compose up -d --build
docker image prune -f          # 清理旧镜像（可选）
```

### 方式四：预编译二进制（Releases）

到 [Releases](https://github.com/lin9527ya/BLADE/releases) 下载新版本 zip，停掉旧进程后覆盖 `blade` 与 `skills/`（保留你的 `config.json` 与 `data/`），重启即可：

```bash
cp -r <解压目录>/skills ./ && cp <解压目录>/blade ./
./start.sh
```

### 方式五：从源码编译

```bash
git pull
cd web && npm ci && npm run build:static && cd ..
cp -r web/out server/webui/dist
CGO_ENABLED=0 go build -tags embedui -o blade ./cmd/blade
# 重启 ./start.sh
```

---

## 配置

**数据库**（`config.json`，或用环境变量 `BLADE_PG_DSN` 覆盖）：

```json
{
  "database": {
    "host": "127.0.0.1", "port": 5432,
    "user": "blade", "password": "yourpass",
    "dbname": "blade", "sslmode": "disable"
  }
}
```

**LLM**：`export ANTHROPIC_API_KEY=sk-...`（或 `OPENAI_API_KEY`），也可在 UI 的「LLM 配置」页填写。
可选：`BLADE_LLM_PROVIDER` / `BLADE_LLM_MODEL` / `BLADE_LLM_BASE_URL` / `BLADE_LLM_PROXY`。

**并发**：每个任务的 work agent 数在「系统设置」里配置（默认 3）。

**常用参数**：`./start.sh -addr 127.0.0.1:9898 -proxy 127.0.0.1:9899`（`-addr` 前端+API，`-proxy` 流量录制代理）。启动脚本会把参数原样透传给 `blade`。

> **默认只绑 loopback**：不写 `-addr` 就是 `127.0.0.1:9898`（前端+API 都只在本机可达）。
> 公网部署**不要**图省事改成 `:9898`——那等于把管理端交出去，测绘引擎一次全网扫描就会收录它。
> Docker 全栈部署（含 `.env`、升级、备份、验收与排障）见 [`deploy/DOCKER.md`](deploy/DOCKER.md)；正确的两条公网访问路径（Cloudflare Tunnel / SSH 隧道）见 [`deploy/README.md`](deploy/README.md)。
> 另外：流量代理绑到非 loopback 时程序会**拒绝启动**（它没有任何来源校验，绑出去就是无认证的开放代理）。

### 公网部署（隐身与加固）

**先读 [`deploy/README.md`](deploy/README.md)**——里面有完整的两套方案（Cloudflare Tunnel 零入站端口 / CF 代理 + 防火墙白名单）、systemd 单元、以及一份部署后自检清单。
>
> VPS 上从零部署的规格、依赖、必配项与验收，见 **[`deploy/VPS-CHECKLIST.md`](deploy/VPS-CHECKLIST.md)**（一页勾选表）。

三条最要紧的：
1. **别把管理端暴露到公网**：默认已绑 loopback，对外走 Cloudflare Tunnel 或 SSH 隧道；
2. **用 Cloudflare Origin Certificate**（不进 CT 日志）；Let's Encrypt 的证书会进 CT 日志，域名与 IP 就被测绘引擎收录了；
3. **直连公网时，防火墙只放 Cloudflare 的来源段**（`deploy/ufw-cloudflare.sh`），否则扫描器直连你的真实 IP，CF 白搭。

前端和 API/SSE 都由同一个后端端口（默认 `127.0.0.1:9898`）提供，活动流默认走**同源**，因此无需配置 `NEXT_PUBLIC_SSE_BASE`。

SSE 是长连接 + 持续推送，反代**必须关闭缓冲**，否则浏览器能连上却收不到事件（表现为活动流一直转圈）。完整的 Nginx 示例（含 Cloudflare 真实 IP 与只接受 CF 来源）见 [`deploy/nginx-cloudflare.conf`](deploy/nginx-cloudflare.conf)。最小形态：

```nginx
server {
    listen 443 ssl;
    server_name your.domain.com;
    # ssl_certificate / ssl_certificate_key ...

    location / {
        proxy_pass http://127.0.0.1:9898;
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-Proto $scheme;

        # SSE 关键项：关缓冲、长超时、HTTP/1.1
        proxy_buffering off;
        proxy_cache off;
        proxy_read_timeout 3600s;
        proxy_http_version 1.1;
        proxy_set_header Connection "";
    }
}
```

> 仅当 SSE 需要走与页面不同的来源（如独立子域）时，才在**构建期**设置 `NEXT_PUBLIC_SSE_BASE`（该变量在 `next build` 时固化进静态包，容器运行时再设无效）。

---



## 开发

### 手动漏洞复测

任务详情的「复测」页签可分页选择本任务的漏洞、查看历次结论和证据，并手动发起复测。启动后保留当前页签，显示转圈图标和「复测中」；确认修复后同步更新漏洞状态。

在漏洞列表每行操作区点击「复测」，或在漏洞详情的「漏洞复测」区域点击「发起复测」，填写可选的修复版本、测试条件或限制，系统会创建独立的复测 Agent 会话，启动后保留当前页面。列表的平铺、按任务分组和资产视图均支持该入口；复测运行时显示转圈图标和「复测中」，需要查看时点击进入对应会话，结束后恢复「复测」。复测无需重新启动原扫描任务，结论分为「仍可复现」「已修复」「无法确认」，每次的结论、证据和会话链接保存在漏洞详情中。

新版后端首次启动会预置可编辑的「漏洞复测」（`retester`）Agent，可在 Agent 管理中配置提示词、LLM、运行预算和工具。默认使用其绑定的 LLM，未绑定则使用全局激活配置。复测会话成功完成且结论为「已修复」时，系统自动将漏洞处置状态改为「已修复」；执行中、失败、停止或其他结论保留原状态。原始证据和报告始终保留。也可在状态下拉菜单中手动选择「已修复」。同一漏洞正在复测时复用已有会话，停止、失败或服务重启后可重新发起。

复测结论、证据与会话链接会进入任务归档快照；复测对话正文沿用任务会话存储，不并入漏洞报告导出，也不单独生成流量包。演示模式只生成明确标注的模拟记录，不请求真实目标。

### 本地运行与测试

```bash
./dev.sh    # 后端(:9898) + 流量代理(:9899) + 前端 next dev(:5173) → http://localhost:5173
```

- 后端：`go run ./cmd/blade`（不带 `-tags embedui` 则不内嵌前端）
- 前端：`cd web && npm run dev`（`/api` 反代到后端，带热更新）
- 测试：`go test ./...`（需要独立测试库，见 [`DEVELOPMENT.md`](DEVELOPMENT.md)）
- 架构、构建入口、测试隔离与常见故障：见 [`DEVELOPMENT.md`](DEVELOPMENT.md)
- Mock 预览（无后端）：`cd web && NEXT_PUBLIC_MOCK=1 npm run dev`

---

## 系统技术架构

BLADE 是一套 **LLM 多 agent 驱动的自主渗透系统**：Go 单体后端（内嵌 Next.js 前端）+ PostgreSQL，agent 能力由 [`norma`](https://github.com/lin9527ya/Norma) SDK 提供（`agentcore` / `tool` / `permission` / `harness` / `memory` / `transcript`）。核心是**双图架构**，以及围绕它的两条自主性机制：**worker 间过程级信息交换**与 **planner 多轮共享 todolist 稳定攻击链路**。

### 总体分层

```mermaid
flowchart TB
  subgraph FE["前端 Next.js（go:embed 内嵌单二进制）"]
    UI["仪表盘 · 任务 · 资产 · 覆盖图 · 流量 · 工作空间 · 系统配置"]
  end
  subgraph SRV["server（Go net/http）"]
    API["REST /api/*　JWT 鉴权　SSE"]
    ENG["engine 调度循环"]
    MGR["Manager　任务/引擎/store 生命周期"]
  end
  subgraph AG["agent（norma SDK）"]
    GO["goals　目标分解 + 提取范围"]
    PL["planner　规划者（唯一意图生成者）"]
    WK["worker　执行者 ×N"]
    MA["mainagent　人在环路"]
  end
  subgraph DB["PostgreSQL"]
    AGRAPH["资产图　assets / companies / task_scope"]
    EGRAPH["探索图　exploration_nodes / anchors / activity"]
  end
  subgraph SUB["支撑子系统"]
    PROXY["流量记录代理　MITM + CA 留痕"]
    GUARD["guard / intercept　工具审批门"]
    ENR["enrich　DNS / HTTP 异步补全"]
    EXT["MCP · skills · memory · report"]
  end

  UI -->|HTTP| API
  API --> MGR --> ENG
  ENG --> PL
  ENG --> WK
  API --> MA
  API --> GO
  PL --> DB
  WK --> DB
  MA --> DB
  GO --> DB
  WK -->|"Bash / HTTP 全程留痕"| PROXY
  WK --> GUARD
  WK --> ENR
  PL -.-> EXT
  WK -.-> EXT
  MA -.-> EXT
```

| 层 | 职责 |
| --- | --- |
| **前端** | Next.js 静态导出，`go:embed` 内嵌进单二进制；可视化任务/资产/探索链路/覆盖图，人在环路对话 |
| **server** | `net/http` 路由 + JWT 鉴权 + SSE；`Manager` 托管任务、引擎、DB store 的生命周期 |
| **engine** | 每任务一个 `plannerLoop` + N 个 worker goroutine；意图领取、超时/暂停/drain |
| **agent** | goals / planner / worker / mainagent，`ToolSet` 把双图暴露成 LLM 工具 |
| **db** | 双图的 Postgres 落地（pgx）；schema 随 `go:embed` 每次启动幂等建表 |
| **支撑** | 记录型 MITM 代理、审批门、异步补全、MCP/技能/记忆/报告 |

### 双图架构：探索图 + 资产图

系统把「**目标是什么**」和「**测到了什么程度**」拆成两张相互独立、又通过锚点相连的图：

- **资产图（Asset Graph，全局共享）**：跨任务同一份的资产真值库。节点为 `root_domain / subdomain / ip / service / app / endpoint`，归属公司；域名→子域→服务→端点的父子关系与去重 key 全部由程序计算，agent 只提交原始信息。
- **探索图（Exploration Graph，每任务独立）**：一次任务的“思考与推进”过程。节点为 `goal（目标）/ intent（意图）/ fact（事实）/ finding（漏洞）/ hint（提示）`，靠 `spawns / derived_from / yields / proves` 等边连成**血缘链**，回答“哪个方向派生自哪些事实、产出了什么”。
- **两图靠锚点相连**：`exploration_anchors(node_id, asset_id)` 把意图/事实/漏洞锚定到具体资产上——于是既能从“探索方向”看它打的是哪些资产，也能从“某个资产”反查它在本任务被哪些意图测过、得出过哪些事实。这也支撑了**资产测试覆盖度**与**资产覆盖图**（范围内资产 + 已测高亮）。

```mermaid
flowchart LR
  subgraph EG["探索图（每任务独立 · 推进链）"]
    direction TB
    G["goal 目标"]
    I1["intent 意图 A"]
    F1["fact 事实"]
    I2["intent 意图 B"]
    FD["finding 漏洞"]
    G -->|spawns| I1
    I1 -->|yields| F1
    F1 -->|derived_from| I2
    I2 -->|proves| FD
  end
  subgraph AG["资产图（全局共享 · 真值库）"]
    direction TB
    RD["root_domain"]
    SD["subdomain"]
    SV["service"]
    EP["endpoint"]
    RD --> SD --> SV --> EP
  end
  I1 -. anchor .-> SD
  F1 -. anchor .-> SV
  I2 -. anchor .-> EP
  FD -. anchor .-> EP
```

> 分工：**planner** 读探索图态势、判目标、只在有未覆盖的新方向时派**意图**进 frontier；**worker** 领**一条意图**、用真实工具执行、把新资产/事实/漏洞写回两图后即停。资产图是共享事实，探索图是每任务的推进链。

### 引擎与意图生命周期（一次探索的闭环）

引擎是**事件驱动**的闭环：图一变就唤醒 planner，planner 派意图，worker 领意图执行并写回，写回又触发下一轮——直到目标被证明（`prove_goal`）。

```mermaid
sequenceDiagram
  autonumber
  participant EV as 图变更 debounce
  participant P as planner
  participant FR as frontier 意图队列
  participant W as worker
  participant PX as 记录代理
  participant DB as 双图 + activity

  EV-->>P: 唤醒
  P->>DB: 读态势(graph_overview 预取 + coverage/scope)
  P->>FR: 派 0..N 个意图(带 asset_ids)
  Note over P,FR: 大多数唤醒派 0 个——无新方向即结束
  W->>FR: claimNext 领一条意图
  W->>DB: 取意图 asset_ids 的原始资产作为初始信息
  W->>PX: 真实工具执行(Kali / Bash / HTTP)
  PX-->>W: 响应(全程留痕 + CA 验证)
  W->>DB: 写回 fact / asset / finding + 每步 activity
  DB-->>EV: 图变更
  EV-->>P: 再次唤醒(闭环)
```

### worker 间的过程级信息交换

一次深入的探索里，很多有价值的观察（某个报错、某段响应、某个隐藏参数）出现在一个 worker 的**执行过程**中，却未必被写成正式 fact。为避免重复劳动、让链路上的 worker 能站在彼此的肩膀上，worker 具备**跨 work 检索过程**的能力：

- `search_all_worker_traces(q)`：在**本任务其他 work 的执行过程**里按关键字检索（自动排除自己这条意图的步骤），命中项带 `intent_id`；
- `list_worker_traces` / `get_worker_trace(intent_id, step_ids=[…])`：先看有哪些 work 跑过，再取某个 work 具体几步的完整内容做细节交换。

这样即便探索图上还没有对应的 fact，后续 worker 也能复用他人过程中的观察——**信息在 worker 之间以“执行过程”为粒度流动**，而边界不变（每个 worker 仍只做自己领到的那条意图）。

```mermaid
flowchart LR
  WA["worker A（意图 #12）"] -->|"每步 activity"| ACT[("探索图 · activity 过程库")]
  WB["worker B（意图 #34）"] -->|"每步 activity"| ACT
  WC["worker C（意图 #56）"] ==>|"1) search_all_worker_traces(q)"| ACT
  ACT ==>|"2) 命中 A/B 的步骤（排除自己）"| WC
  WC ==>|"3) get_worker_trace(id, step_ids)"| ACT
  ACT ==>|"4) 返回完整过程内容"| WC
```

### planner 多轮共享 todolist → 稳定的攻击链路

真实攻击链往往是**有前后依赖的多步序列**（如：发现注入点 → 拿到凭据 → 横向 → 提权），一次性把这些并行派下去只会乱套。planner 因此持有一份**按任务保留、跨唤醒共享的规划待办（todolist）**：

- planner 是事件驱动的——图一变就被唤醒，但**每次唤醒是全新会话**；共享的 todolist 让它把一条串行利用链**记录一次**、然后在后续多轮里**按依赖逐步派意图**，而不是把整条链在一轮里全部前置展开；
- 每轮只对「前置步骤已完成、其依赖的 fact 已存在」的下一步派意图，并随进展更新清单（把已被 fact 满足的步骤标完成）。

```mermaid
flowchart TB
  subgraph TODO["共享 todolist（按任务保留 · 跨唤醒常驻）"]
    direction LR
    T1["1 注入点　[已完成]"]
    T2["2 取凭据　[进行中]"]
    T3["3 横向　[待前置]"]
    T4["4 提权　[待前置]"]
    T1 -.前置满足.-> T2 -.-> T3 -.-> T4
  end
  R1["第 1 轮唤醒　派意图①"] --> T1
  R2["第 2 轮（①产出 fact）　派意图②"] --> T2
  R3["第 3 轮（②产出 fact）　派意图③"] --> T3
```

于是攻击链在“事件驱动 + 无状态会话”的环境下依然**稳定推进、不重复、不错序**——这是 BLADE 能自主走完多步利用链的关键。

---

## 参考

- https://github.com/Autumn-27/ARTEX
- https://github.com/oritera/Cairn


## 许可与免责声明

### 开源协议

本项目采用 **GNU Affero General Public License v3.0（AGPL-3.0）** 授权，完整条款见仓库根目录的 [LICENSE](LICENSE) 文件。

这意味着任何人都可以自由使用、修改和分发本项目，但**衍生作品必须同样以 AGPL-3.0 开源**；特别地，**若你修改本项目并通过网络（如部署为在线服务）向用户提供，也必须向这些用户公开对应的完整源码**。

> ⚠️ **重要提示**：开源协议本身不限制软件的使用用途。以下的「使用限制」与「免责声明」是作者对使用者的额外约定与郑重声明，请务必遵守。

**BLADE 仅供个人学习、代码研究与本地技术验证使用，不得用于对任何线上系统或网站发起实际测试。**

### 允许使用范围

- 仅可用于**阅读、学习与研究本项目源码**，以及在**本地隔离环境**中进行技术原理验证；
- 适用于个人学习、学术研究、代码审阅等非攻击性用途。

### 禁止事项

- **严禁使用本工具对任何网站、线上服务或联网系统发起扫描、探测、利用或攻击**（无论是否获得授权、是否为自有资产）；
- 严禁将本工具用于任何实际的渗透测试、攻防对抗或生产环境；
- 严禁将本工具用于非法入侵、数据窃取、勒索、拒绝服务或任何破坏性、犯罪性活动；
- 严禁利用本工具从事违反所在国家/地区法律法规的行为。

### 合规责任

使用者须自行遵守所在国家/地区关于网络安全、数据保护与计算机犯罪的全部法律法规（在中国大陆包括但不限于《网络安全法》《数据安全法》《个人信息保护法》及相关司法解释）。**因使用本工具产生的一切法律责任与后果，均由使用者自行承担。**

### 免责声明

本项目按“现状（AS IS）”提供，不附带任何明示或默示的担保。作者及贡献者不对使用本工具（无论使用方式是否得当）所导致的任何直接或间接损失、数据丢失、系统损坏或法律纠纷承担责任。**下载、安装或使用本项目，即表示你已阅读、理解并同意上述全部条款。**
