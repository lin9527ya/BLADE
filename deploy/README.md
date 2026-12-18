# 公网部署：隐身与加固

把一个渗透平台放到公网上，被扫到本身就是一个问题——**一台"看起来像个攻击平台"的机器，
对防守方、测绘引擎的持有者、以及扫全网找跳板的人来说，都是值得记录的目标**。

这份文档讲两件事：**怎么让它不被扫到**，以及**扫到了也进不去**。

---

## 一、先理解三件事（否则会做错方向）

**1. 测绘引擎收录的前提是"扫到你的端口"。**
FOFA / Shodan / ZoomEye / Censys 都是全 IPv4 扫描 + 协议指纹。所以：
**"绑到 loopback"或"只对 Cloudflare 开放"是唯一有效的手段**；改标题、换 favicon 只是
"扫到了认不出是什么"的辅助——它救不了"端口开着"这件事。

**2. 用公开 CA 的证书 = 域名必然公开。**
证书透明日志（CT log）是公开的，Censys 这类引擎直接读它。Cloudflare 的**边缘证书**是公开 CA
签的 → **你用的域名会进 CT 日志**（改不掉，除非不用域名）。
但**源站 IP 可以不公开**——只要没人能从你的域名或历史记录推出它。

**3. 隐身的强弱顺序（照着选）**

| 方案 | 源站在公网上开端口吗 | 强度 |
|---|---|---|
| **Cloudflare Tunnel** | **一个都不开**（cloudflared 主动外连） | ★★★★★ |
| SSH 隧道 / WireGuard / Tailscale | 只开 SSH（或 UDP） | ★★★★ |
| CF 代理 + 防火墙只放 CF 段 | 开 443，只对 CF 可见 | ★★★ |
| 公网直连 + 改标题换端口 | 开 9898，全网可见 | ★（只是"不那么显眼"） |

> **SSH 也是被测绘的目标。** Shodan 对 22 端口的 banner 收录得很勤，所以"SSH 隧道"这一档
> 只解决"应用不可见"，**不解决"这台机器不可见"**。要把 SSH 也藏起来：让它只监听 tailnet
> （`tailscale up --ssh --shields-up`）或只对 WireGuard 内网开放，公网 22 一律关闭。

**BLADE 平台侧已经默认按最安全的一档做**（见下面第五节）：不显式写地址就只绑 loopback。

---

## 二、方案 A（推荐）：源站零入站端口

### A-1 Cloudflare Tunnel

```bash
# VPS 上
cloudflared tunnel login
cloudflared tunnel create blade
cp deploy/cloudflared.yml /etc/cloudflared/config.yml   # 填上 tunnel id 与凭据路径
cloudflared tunnel route dns blade console.example.com
cloudflared tunnel ingress validate
sudo cloudflared service install
```

**这样 VPS 上一个入站端口都不需要开**（防火墙全关也行）。再在 Cloudflare Zero Trust 里给这个
hostname 加一条 **Access 策略**（邮箱 OTP 或 Service Token）——域名被人知道也进不来。

### A-2 SSH 隧道（最省事）

```bash
# 本机
ssh -N -L 9898:127.0.0.1:9898 you@your-vps
# 浏览器打开 http://127.0.0.1:9898
```

VPS 上什么都不用改（BLADE 默认就绑 loopback）。想更省心就用 Tailscale/WireGuard，把它当内网机器用。

---

## 三、方案 B：公网域名直连（走 Cloudflare）

必须**三件都做**，缺一件就白做：

1. **防火墙只放 Cloudflare 段**（否则扫描器直连你的真实 IP，CF 完全白搭）：
   ```bash
   sudo deploy/ufw-cloudflare.sh
   ```
2. **源站证书用 Cloudflare Origin Certificate**（15 年、**不进 CT 日志**）。
   **不要**用 Let's Encrypt——那会把域名送进 CT 日志。
3. **反代按 `deploy/nginx-cloudflare.conf` 配**：`set_real_ip_from` + `CF-Connecting-IP`，
   并把 `proxy_buffering off`（BLADE 的活动流是 SSE，开着缓冲会"跑一会儿就断"）。

> 域名本身别带业务含义（`pentest.`、`attack.`、公司名都别用）：域名是公开的。

---

## 四、进程守护（systemd）

仓库里的 `start.sh` 只做一件事：把 blade 跑起来、按退出码决定要不要再拉起。注册成服务用
`deploy/blade.service`：

```bash
sudo cp deploy/blade.service /etc/systemd/system/
sudo systemctl daemon-reload && sudo systemctl enable --now blade
journalctl -u blade -f
```

它与 `start.sh` 的退出码约定是配套的：`0` = 停（不重启）、`75` = "换新版本再跑"（自更新用）。

---

## 五、平台侧已经替你做的加固

| 项 | 行为 | 怎么改 |
|---|---|---|
| **默认只绑 loopback** | 裸机 `-addr` 默认 `127.0.0.1:9898`；compose 只把宿主 `127.0.0.1:19898` 映射进容器 | 要暴露必须显式改宿主侧映射，日志会提醒你 |
| **容器内监听容器网卡** | Dockerfile 的默认命令是 `-addr :19898`：端口映射转发到容器 IP，容器内若仍绑 `127.0.0.1` 会**完全不可达** | 对照 `docker-compose.yml`：公网暴露面由**宿主侧** `127.0.0.1:19898:19898` 控制，不要改容器内监听 |
| **开放代理护栏** | 流量代理（`-proxy`）绑到非 loopback 时**拒绝启动**（go-mitmproxy 不校验任何来源，绑出去就是无认证开放代理） | 确需如此时显式加 `-allow-open-proxy` |
| **`/api/health` 不自报家门** | 只回 `{"ok":true}`（原来自报 service/version，一请求就是明牌指纹） | 版本走需登录的 `GET /api/system/info` |
| **CORS 默认不发头** | 同源前端不需要；只对设置 `cors_allowed_origins` 里显式列出的来源发 | 填 `*` 才是真全开放，得自己写出来 |
| **显示名可配** | 设置 `site_name` 覆盖运行时标题与显示名 | 空 = 内置名；**静态 HTML 里的名字**是构建期常量，见下 |

### 想连"爬虫抓到的 HTML"里的名字也换掉

扫描器抓的是**未执行 JS 的静态 HTML**，那里的名字来自
`web/src/config/app-config.ts`（`meta.title` / `meta.description` / `name`）与 `web/public/logo.*`。
改完重新构建（`npm run build:static` + `-tags embedui` 重编译），或直接用 `-tags` 不带 `embedui`
的构建（那时前端是外部部署的）。

---

## 六、部署后自检（照这个清单核一遍）

```bash
# ① VPS 上到底开了哪些入站端口？（应该是：只有你计划开的那些）
sudo ss -tlnp

# ② 从**另一台机器**扫一下你的 VPS 公网 IP（不是域名——域名走 CF 看不出问题）
nmap -Pn -p 9898,9899,5432 <你的VPS IP>       # 三个都应该是 filtered/closed

# ③ 直接访问源站 IP 的 API：应该连不上（而不是返回 {"ok":true}）
curl -m 5 http://<你的VPS IP>:9898/api/health

# ④ 免认证端点不该说出自己是谁
curl -s https://你的域名/api/health             # 期望：{"ok":true} —— 没有 service/version

# ⑤ 数据库不该对外
nmap -Pn -p 5432 <你的VPS IP>

# ⑥ 全端口：不只是 9898——任何一个监听都算分（-p- 扫 65535 个端口）
nmap -Pn -p- --min-rate 2000 <你的VPS IP>

# ⑦ IPv6（VPS 若带公网 v6，很多人只配了 v4 防火墙）
ss -tlnp6                                     # 不该有非 loopback 监听
nmap -6 -Pn -p- --min-rate 2000 <你的VPS IPv6>

# ⑧ 反向解析与域名：PTR 不该是业务名；域名必须解析到 Cloudflare，不能落回源站
host <你的VPS IP>
dig +short console.example.com

# ⑨ 证书透明日志：只该有 CF 的边缘证书，且没有多余的子域
#    https://crt.sh/?q=example.com

# ⑩ 测绘引擎按 IP 查：应该"查无此机"
#    Shodan: ip:<IP>        Quake: ip:"<IP>"       Censys: ip=<IP>
#    FOFA:   ip="<IP>"      ZoomEye: ip:<IP>
#    没有开放端口就不会被收录；上线满 48 小时后再复查一次，确认"仍然查不到"。
```

**过了 ①–⑩ 才算"默认不暴露"**；① 里若出现 `*:9898` 或 `0.0.0.0:9898`，就是没做对。

---

## 七、还值得加（运维层，平台不管）

- **fail2ban**：BLADE 自身有登录节流（**按来源 IP**：连续 5 次失败锁 10 分钟；
  30 分钟无失败自动清零；另有全局失败预算 10 分钟 60 次兜住换 IP 的分布式爆破；
  内存态、重启清零）。**账户级锁**再兜一层：同一管理员账户任意来源连续 **5 次** 失败即锁
  **10 分钟**，锁定期内密码正确也拒绝——换 IP 无法绕过。改密码/改用户名的“当前密码”校验
  共用同一套计数。代价是知道用户名的人可以故意触发锁定（5 次即锁的固有取舍）；公网形态下
  用 Cloudflare Access 把登录页挡在身份验证之后，可显著缩小这个面。真实来源取自
  `CF-Connecting-IP` / `X-Real-IP` / `X-Forwarded-For`，
  **只在直连方是 loopback（即确有本机反代）时才信这些头**——直连暴露 9898 时按 TCP 来源计数。
  公网形态下
  按 IP 封禁更有意义——反代日志 + fail2ban 是标准做法。
- **Cloudflare Access**：Tunnel 或代理形态下都建议加，等于在登录页之前再放一道门。
- **只跑需要的服务**：VPS 上别顺手装一堆东西；每一个开放端口都是给自己加的一分可见度。

---

## 八、从零到上线（VPS 版，按顺序做）

> 只要一份可勾选的规格/依赖/必配项/验收表：见 **[VPS-CHECKLIST.md](VPS-CHECKLIST.md)**。
>
> **想用 Docker 全栈部署（镜像拉取/本地构建、`.env`、升级备份、验收与排障）**：先读 **[DOCKER.md](DOCKER.md)**；本节继续覆盖裸机 VPS 发布包部署。
>
> **目标形态先定：公网上一个入站端口都不开。** 浏览器访问走 Cloudflare Tunnel（+ Access），
> SSH/运维走 Tailscale（`--ssh --shields-up`）或 WireGuard。这样这台机器对全网扫描来说就是
> "什么都没开"——测绘引擎没有可收录的服务，后面那些"去指纹"才有意义。

### 1. 系统层（新机器，十分钟）

```bash
# 非 root 运维用户 + 密钥登录。**先验证密钥能登，再关密码**——顺序反了就把自己锁在外面。
adduser --disabled-password --gecos "" ops
install -d -m 700 -o ops -g ops /home/ops/.ssh
# 把本机公钥写进 /home/ops/.ssh/authorized_keys（600, ops:ops），另开一个终端验证 ssh ops@<ip>
sudo tee /etc/ssh/sshd_config.d/99-hardening.conf >/dev/null <<'EOF'
PermitRootLogin no
PasswordAuthentication no
KbdInteractiveAuthentication no
EOF
sudo systemctl reload ssh
```

```bash
sudo deploy/vps-hardening.sh --hostname srv-01
# 做：ufw 默认拒绝入站（并放行 sshd 端口，避免把自己锁死）、fail2ban(sshd)、
#     自动安全更新、时区 → UTC；最后打印监听与规则供核对。
```

- **云厂商的安全组 / 安全列表**：也要配（ufw 是机器内，云侧是网络层；两层都要）。
- **IPv6**：多数 VPS 默认带公网 v6。脚本已让 ufw 管 v6；想更彻底就 `--disable-ipv6`。
- **rDNS / PTR**：在 VPS 控制台设成中性值（或保持厂商默认）。**不要**设成 console 域名——那等于把两者绑在一起。
- **主机名**：中性（`srv-01` 这类），别写 blade / pentest。
- **SSH 端口**：改端口只减少噪音，全端口扫描一样能找到；真正的解法是第 3 步"22 也不开公网"。

### 2. 装 BLADE（发布包 + 容器化 Postgres，VPS 上不需要 Go/Node）

```bash
# ① 发布包（Releases 里选 linux-amd64；下载是 HTTPS 出站，不暴露任何端口）
#    资产名形如 blade-<ver>-linux-amd64.zip，<ver> 换成发布号（如 0.5.0）
curl -fL -o /tmp/blade.zip \
  https://github.com/lin9527ya/BLADE/releases/download/v<ver>/blade-<ver>-linux-amd64.zip
sudo apt-get install -y unzip
unzip -q /tmp/blade.zip -d /opt && sudo mv /opt/blade-<ver>-linux-amd64 /opt/blade
sudo useradd --system --home /opt/blade --shell /usr/sbin/nologin blade || true
sudo chown -R blade:blade /opt/blade

# ② Postgres 只在 loopback（数据库端口是全网扫描前几名）
sudo apt-get install -y docker.io     # 或跑仓库里的 install.sh 让它装
PW="$(openssl rand -hex 24)"
docker run -d --name blade-pg -p 127.0.0.1:5432:5432 \
  -e POSTGRES_USER=blade -e POSTGRES_PASSWORD="$PW" -e POSTGRES_DB=blade \
  -v blade-pg:/var/lib/postgresql/data --restart unless-stopped postgres:16-alpine

# ③ config.json（600）——密码就是上面的 $PW，别写进 shell history 以外的任何公开处
sudo tee /opt/blade/config.json >/dev/null <<JSON
{ "database": { "host": "127.0.0.1", "port": 5432, "user": "blade", "password": "$PW", "dbname": "blade", "sslmode": "disable" } }
JSON
sudo chmod 600 /opt/blade/config.json && sudo chown blade:blade /opt/blade/config.json

# ④ systemd（单元里 User=blade，与上面一致）
#    发布包**不含 deploy/**，单元从仓库取：
sudo curl -fsSL -o /etc/systemd/system/blade.service \
  https://raw.githubusercontent.com/lin9527ya/BLADE/main/deploy/blade.service
sudo systemctl daemon-reload && sudo systemctl enable --now blade
journalctl -u blade -f
```

先别急着开隧道：在 VPS 上 `curl -s 127.0.0.1:9898/api/health` 应回 `{"ok":true}`。

> **初始化必须发生在任何公网入口打开之前。** `POST /api/auth/init` 是免认证的（首次设置密码的
> 设计如此），未初始化的实例被谁先摸到，谁就能把管理员密码设掉——这是个接管窗口，不是提权。
> 顺序：起服务 → 在本机（或 SSH 端口转发）完成初始化 → 再开 Tunnel/Access。
> 在 VPS 上直接初始化：
> ```bash
> curl -sS -X POST 127.0.0.1:9898/api/auth/init \
>   -H 'Content-Type: application/json' -d '{"password":"<你的强密码>"}'
> ```
> （返回的 token 可以丢掉，浏览器里再登录一次即可。）
> 至少要保证 **Access 策略先于第一次公网访问生效**。

> 想跑自己编的版本：本机运行 `./build.sh --docker`，把 `dist/<arch>/blade`、`start.sh`、`skills/`、
> `config.example.json` scp 到 `/opt/blade/`。小 VPS 上现编 Next 前端很慢，不推荐。

### 3. 访问层：零入站

**3a. Cloudflare Tunnel（浏览器访问，推荐）**

```bash
# cloudflared 按 Cloudflare 官方文档安装（apt 仓库或单二进制）
cloudflared tunnel login
cloudflared tunnel create console
cloudflared tunnel route dns console <你的域名>
sudo install -d /etc/cloudflared
sudo cp deploy/cloudflared.yml /etc/cloudflared/config.yml   # 改 tunnel id / 凭据路径 / hostname
cloudflared tunnel ingress validate
sudo cloudflared service install
```

然后在 **Zero Trust → Access → Applications** 给这个 hostname 加策略（One-time PIN 到你的邮箱，
或 Service Token）。**这一步别省**：域名会进证书透明日志（CF 边缘证书，改不掉），Access 才是
"域名被知道了也进不来"的那道门。

**3b. SSH/运维：Tailscale（公网 22 也不开）**

```bash
curl -fsSL https://tailscale.com/install.sh | sh
sudo tailscale up --ssh --shields-up    # --shields-up：拒绝一切来自 tailnet 之外的入站
sudo ufw delete allow 22/tcp && sudo ufw reload
```

之后 `ssh ops@srv-01`（MagicDNS）。浏览器也可以直接开 `http://<tailnet-ip>:9898`，连域名都不需要。
WireGuard 同理；不想依赖第三方协调服务器可以自建 Headscale。

### 4. 验收与日常

- 从**另一台机器**按第六节 ①–⑩ 验一遍（全端口、IPv6、PTR、DNS、CT、测绘引擎）。
- 域名/URL 不外发；Access 常开；这个域名不要复用到别的项目（`crt.sh` 会把子域全列出来）。
- **出站提醒**：平台的扫描流量从这台机器的 IP 出去，目标侧看到的就是它。需要与 console 解耦时，
  用平台的全局代理设置换出口，或把"扫描执行"与"console"分机器。
- 更新：页面一键更新（`start.sh` 的 75 退出码），或 `systemctl restart blade`——重启后顺手看一眼
  `ss -tlnp`，确认没有多出来的监听。

---

## 八·五、部署约束：单实例（强制）

同一个数据库**只允许一个 BLADE 实例**：启动时用会话级 advisory lock 抢占，拿不到就
退出并说明原因。引擎、调度器与启动恢复都假设独占——双跑会让两个实例互相把对方正在跑
的意图抢回来，第二个实例还会在流量代理的固定端口上绑定失败（静默丢失录制）。

确需双跑（只读排障、数据比对）时显式设置 `BLADE_ALLOW_MULTI_INSTANCE=1`，并自行承担
互相拆台的风险。

## 九、信任模型：默认同权，可选降权（`BLADE_AGENT_USER`）

> **docker-compose 部署自 2026-12-16 起默认开启降权**：镜像内建 `blade-worker`，compose 默认注入
> `BLADE_AGENT_USER=blade-worker`（root 启动后 setuid）。非容器/手工部署未设置该变量时，平台会在
> `/api/system/info` 的 `security_posture` 中如实报告 `agent_user_isolation.enabled=false`。无论是否
> 降权，agent 子进程环境变量凭据清洗（ANTHROPIC_*/OPENAI_*/BLADE_*/TOKEN/SECRET 等）始终生效；
> 平台自身监听的端口、jwt.key/config.json/traffic/_ca 私钥与云元数据地址由 guard 的硬守卫拒绝。

**默认（不设置 `BLADE_AGENT_USER`）**：agent 的 Bash 与文件工具都在服务进程内、以**同一个
OS 用户**执行。所以一条被提示注入的 worker 命令，能做管理员能做的任何事：

- 读 `jwt.key`（HS256 签名密钥）→ 自签一个 admin token；
- 读 `config.json`（数据库口令）→ 直连数据库读改数据；
- 直接 `curl 127.0.0.1:9898/api/...` 调管理 API（配合上面两条即可拿到合法 token）。

`intercept` / `guard` 是命令层的软约束（规则 + 模型判断），挡不住"读文件 + 本地 HTTP"
这种由**两条正常命令**拼出来的链。默认没有 OS 级隔离——部署时请把"提示注入 = 控制台全权"
写进自己的风险评估。

### 9.0 出站目标守卫（MCP）

外部 MCP server 的地址由配置或模型给出，所以出站与通知渠道用同一套口径：**默认拒绝**
环回、链路本地（含云元数据 `169.254.169.254`）、未指定与组播地址，私网（RFC1918）放行
（内网自建 MCP 是常见部署）。legacy SSE 还额外要求服务器下发的 `message` endpoint
与配置的 `sseURL` **同源**——配置的 `Authorization` 头会跟着那个 POST 过去，跨主机跳转
等于把凭据交给对方。

需要连本机 MCP（本地起的 http server）时显式打开：

```bash
Environment=BLADE_MCP_ALLOW_LOCAL=1
```

例如接本机 IDA MCP（`http://127.0.0.1:13337/mcp`）：先在 BLADE 的 MCP 页面添加一个名为
`ida-pro-mcp`、transport 为 `http` 的 server，再设置上面的环境变量。Docker 部署时容器里的
`127.0.0.1` 不是宿主机，需要 host 网络或 `host.docker.internal` 才能连到宿主机的 13337。

### 9.1 开启降权

前提：Norma ≥ v0.5.3（`tool.SetExecHook` / `tool.SetPathGuard`），BLADE 以 **root** 启动，
且 `-data` 目录**不包含**可执行文件目录（`jwt.key` / `config.json` 在那里，落在 data 里
会直接拒绝启动——"看着隔离、实则没隔"比不隔离更危险）。

```bash
# 1) 建一个没有任何附加组的服务账号（家目录放在 /var/lib/blade-worker）
sudo useradd --system --create-home --home-dir /var/lib/blade-worker \
     --shell /usr/sbin/nologin blade-worker

# 2) systemd 里以 root 起服务，只加这一个环境变量
#    /etc/systemd/system/blade.service
[Service]
User=root
Environment=BLADE_AGENT_USER=blade-worker
# 可选：额外允许文件工具访问的根（逗号/冒号分隔）
# Environment=BLADE_AGENT_READ_ROOTS=/opt/wordlists:/srv/engagement

# 3) 重启
sudo systemctl daemon-reload && sudo systemctl restart blade
```

启动日志会出现一行 `[isolation] agent 以 blade-worker (...)`，说明生效。

**开启了什么**：

| 面 | 行为 |
|---|---|
| Bash（含后台任务、交互式 shell）、长任务 `run_execution`、自定义工具 | 以 `blade-worker` 身份执行（`SysProcAttr.Credential`，只保留主组） |
| 子进程环境 | 按"疑似凭据"黑名单清洗：`ANTHROPIC_*`/`OPENAI_*`/`BLADE_*`/`AWS_*`/`GH_*`… 以及名字含 `API_KEY`/`SECRET`/`TOKEN`/`PASSWORD`/`CREDENTIAL` 的变量；`HOME`/`USER`/`SSH_AUTH_SOCK` 等改写或剔除 |
| 文件工具（Read/Write/Edit/MultiEdit/LS/Glob/Grep） | 只允许 `data/`、skill 目录、`BLADE_AGENT_READ_ROOTS` 内的**真实路径**（软链解析后再比对；`Grep` 在隔离模式下不再走 rg 子进程，逐文件过守卫） |
| `data/` 树 | 启动时属主交给 `blade-worker`，目录 `2775`（setgid + 组可写）；run 目录由服务端创建为 `0775`，agent 写得进自己的产物目录 |

**仍然挡不住的（如实说明）**：

- 服务端以 root 跑（降权本来就需要），主机上**同 root 域**的其它进程、内核漏洞不在模型内；
- agent 依旧能访问网络、能读 `data/` 下的工作区与 `traffic/` 抓包记录（那是它自己的产物面）；
- 没被模式覆盖的新凭据环境变量会漏——新增带凭据的变量时把前缀补进
  `server/agent_isolation.go` 的 `agentEnvDenyPrefixes`；
- 容器化（把执行面整体放进独立容器、不挂 `/opt/blade`、不给 DB 凭据）仍是边界更硬的方案；
  数据与密钥分家（`data/` 与密钥/配置不同用户）已经由本机制自动完成。

### 9.1.1 文件工具边界（默认生效，不需要 root）

从 v0.7.3 起，即使**没有**设置 `BLADE_AGENT_USER`，文件工具（Read/Write/Edit/
MultiEdit/LS/Glob/Grep）也被限制在 `-data` 目录、skill 目录与
`BLADE_AGENT_READ_ROOTS` 之内。提示注入诱导的 `/etc/passwd`、`~/.ssh/authorized_keys`、
`jwt.key` 绝对路径会在工具解析层被拒。

- 这是**文件工具层**边界，不是沙箱：`Bash` 仍可读全盘、仍能访问网络。
- 安装边界后 `Grep` 不再走 ripgrep 子进程（逐个文件过守卫），大目录检索会变慢。
- 仅排障时可设 `BLADE_AGENT_FILE_ROOTS_OPEN=1` 关闭；启动日志会明确告警。

### 9.2 验收

在任意 worker 的 Bash 里：

```bash
id -u                          # 期望 worker 的 uid（不是 0，也不是服务进程用户）
cat /opt/blade/jwt.key         # 期望 Permission denied
cat /opt/blade/config.json     # 期望 Permission denied
env | grep -iE 'key|token|secret|password'   # 期望为空（或只剩无关项）
cat /etc/passwd                # Bash 下仍可（shell 本来就是全盘读）；用文件工具 Read 才应被拒
```

文件工具 `Read /etc/passwd` 期望返回"拒绝访问…隔离模式下文件工具只允许访问…"；
在 `data/` 与 skill 目录内的读写必须照常工作（包括相对路径与工作区里的软链）。

**注意**：开启后不能再用 `sudo`/`apt` 等需要 root 的命令操作宿主机——agent 的扫描本身
（nmap/nuclei/ffuf）不需要 root；确实需要高权限工具时，把那台机器作为独立执行节点，
而不是放宽 worker 的权限。

---

### 9.3 容器与数据库最小权限

- `docker-compose.yml` 中控制面使用非超级用户 `POSTGRES_APP_USER`（默认 `blade_app`）连接数据库；一次性 `postgres-roles` 服务负责创建该角色、预创建 `pg_trgm` 并把 schema/对象属主转给它，超级用户口令只出现在 `postgres` 与 `postgres-roles` 两个服务中。`.env` 必须设置独立的 `POSTGRES_APP_PASSWORD`（`install.sh` 会生成；旧部署升级时也会提示补齐）。
- compose 已固定 Postgres 镜像摘要与 SearXNG 版本；searxng 容器保留 `DAC_OVERRIDE` 以读取被 BLADE 收紧的配置并生成 `general.contact_url`；为控制面/数据库/搜索服务设置 pids 与内存限额。BLADE 启动时会自动收紧 `jwt.key`/`config.json`/`.env`/`.blade-tls` 权限，并把 `data/` 目录、任务目录与服务端托管子目录（`executions`/`cve`/`intel`/`screenshots`/`cmd-output`/`task-output`/`transcripts`）改为 root 持有、worker 不可替换；任务内写入走 `safefs`（拒绝任何软链穿越）与跨任务路径守卫。
- 出站 SSRF 守卫在初始 URL、实际拨号 IP 与重定向处拒绝云元数据、链路本地地址、平台自身端口以及 `postgres`/`searxng`/`blade` 等内部服务主机；`setsid`/双 fork 脱离进程组的 agent 子孙会在取消/超时/退出时一并清理。

### 9.4 Docker 镜像、端口与运行约束

> 完整 Docker 部署指南（全新机器、`.env` 变量表、预装工具/边界、升级/备份/恢复、验收与排障）见 **[DOCKER.md](DOCKER.md)**。下面保留与安全默认值和运行约束相关的要点。

**镜像来源（二选一）**

- **拉取发布镜像（推荐，全新机器无需 Go/npm）**：先 `cp .env.example .env` 并填写 `POSTGRES_PASSWORD`、`POSTGRES_APP_PASSWORD`，在 `.env` 设置 `BLADE_IMAGE=linya9527/blade:0.9.53-dev`，然后执行：
  ```bash
  docker compose pull blade
  docker compose up -d --no-build   # 全栈启动（含 postgres、searxng）；只起 blade 会导致 web_search 不可用
  ```
- **本地构建**：不设置 `BLADE_IMAGE`，先产出本机架构二进制，再构建：
  ```bash
  ./build.sh --docker
  docker compose up -d --build
  ```
  默认镜像名为 `blade:${BLADE_TAG:-local}`（`BLADE_TAG` 可覆盖本地 tag）。本地构建需要 Go 1.26+、npm、rsync；`./install.sh` 在无 Go/npm 时自动改为拉取远程镜像。
- `.env` 是任何 compose 命令的前置条件（未创建时 compose 的必填变量插值会直接报错）。

**默认端口**

- 管理端/前端：容器内默认监听 `:19898`，compose 默认只发布到宿主 `127.0.0.1:19898`（可用 `.env` 的 `BLADE_DOCKER_PORT` 改宿主端口）。远程访问请走 SSH 隧道或 Cloudflare Tunnel，不要直接暴露公网。
- 流量代理：`127.0.0.1:9899` 只在容器内监听，不发布到宿主；容器内 agent 的 curl/自定义工具会自动使用它。
- 裸机本地启动仍默认 `127.0.0.1:9898`，与 Docker 默认端口不同。

**Compose 服务与 SearXNG**

- `docker compose up -d` 会启动 `postgres`、`postgres-roles`、`blade`、`searxng` 全栈；只启动 `blade`（`docker compose up -d blade`）不会自动拉起 `searxng`，此时 `web_search` 的 SearXNG 后端会连接失败。
- `data/searxng` 由 blade 与 searxng 共享挂载：blade 启动时写入 `settings.yml`（`search.formats` 含 `json`、`limiter: false`、`general.contact_url`），并把该目录收紧为 root `0700/0600` 防 worker 读取；因此 searxng 容器需要保留 `DAC_OVERRIDE` capability（已写入 compose），否则会启动失败、探针返回空回复/EOF。
- 宿主已有程序占用 `8888` 时 searxng 端口映射会失败，请设置 `SEARXNG_PORT` 换端口或停掉宿主服务。
- 搜索容器需要出网；受限网络通过 `.env` 的 `SEARXNG_HTTP_PROXY` / `SEARXNG_HTTPS_PROXY` 配置出口代理。

**Docker 内安全默认值**

- 控制面 root 启动但 `cap_drop: ALL` 只保留 `CHOWN/DAC_OVERRIDE/FOWNER/KILL/SETGID/SETUID`；启用 `no-new-privileges` 与 `deploy/seccomp-blade.json` 受限 seccomp。
- `BLADE_AGENT_USER=blade-worker` 默认开启降权与 os.Root 文件工具根约束；每任务 UID/GID 隔离默认启用（`BLADE_AGENT_PER_TASK_UID=0` 关闭，`BLADE_AGENT_UID_BASE` 调整基数）。动态任务 UID 会在 `/etc/passwd`、`/etc/group` 追加 `blade-task-<id>` 条目（OpenSSH `ssh`/`ssh-keygen` 依赖 `getpwuid`；容器重建后按需重建，裸机 root 部署会写入宿主机账户文件）。
- 默认 `BLADE_REQUIRE_SANDBOX_HARDENING=1`：启动时实测 worker 子进程 `Capabilities=0 / NoNewPrivs=1 / Seccomp=2`，不满足则拒绝启动；可通过 `/api/system/info` 的 `security_posture` 查看。
- 控制面连接非超级用户 `blade_app`，超级用户口令只用于 `postgres` 与一次性 `postgres-roles`。

**Docker 启动后受影响的功能/使用约束**

- 容器内 `127.0.0.1` 是容器自身而非宿主机：本地 LLM（如 `127.0.0.1:11434`）、宿主机本地靶场、宿主机 MCP/SearXNG 等需改用宿主机 IP 或 `host.docker.internal`（compose 已默认加入 `extra_hosts: host.docker.internal:host-gateway`，宿主服务需监听可达地址）。
- 首次启动必须在页面或 `.env` 配置 LLM（`ANTHROPIC_API_KEY`/`OPENAI_API_KEY` 或 `BLADE_LLM_*`）；未配置时日志提示 `no LLM provider configured — engine idle`，任务/Agent 不会运行。
- Android 真机/模拟器需取消 compose 中 `ADB_SERVER_SOCKET: tcp:host.docker.internal:5037` 注释、按需挂载 `/dev/bus/usb`，并在宿主机运行 `adb -a -P 5037 nodaemon server`；默认容器内无法访问宿主 USB 设备。iOS 需额外挂载 usbmuxd socket，镜像已含 `idevice_id`/`ideviceinfo`/`iproxy`（`libusbmuxd-tools`）。
- 容器内 Playwright/Chromium 位于 `/ms-playwright`，默认 `PLAYWRIGHT_BROWSERS_PATH=/ms-playwright` 对 worker 可读；无 DISPLAY 时 browser MCP 自动使用 `--headless --no-sandbox`（容器 seccomp 禁止 user namespace，容器级隔离仍生效）。需要 headful 浏览器时需自行配置 Xvfb/display。
- 容器内 seccomp 拒绝 `ptrace`/`unshare`/`mount` 等：本地 gdb/r2 调试、strace、本地 frida attach、依赖 user namespace 的子工具不可用；frida 连接远端 Android 设备仍可用。`masscan`/`nmap -sS` 需要 `CAP_NET_RAW`，容器默认 `cap_drop: ALL` 不提供，请使用 `nmap -sT` 或放到独立执行节点。
- 镜像预装常用工具（含 ffuf/nuclei+模板/httpx/subfinder/katana/naabu/dnsx/gobuster/sqlmap/hydra/whatweb/masscan/yara/binwalk/john/hashcat/ssh/sshpass/scp/smbclient/mysql/proxychains4/chisel/objection/impacket/dirsearch/nxc/netexec 等），Metasploit/Ghidra/BloodHound 等超重型工具不在基础镜像。**未预装的可选工具不要求全局安装**，优先用镜像已有工具替代，确需时在任务工作区（不要改只读 `skills/`）或独立执行节点安装：
  - `nikto` → `whatweb` + `nuclei` 模板 + 手工 HTTP；
  - `feroxbuster` → `ffuf` / `gobuster` / `dirsearch`；
  - `arjun` → `ffuf` / `gobuster` 参数 fuzz 或自带 `python3` 脚本；
  - `graphw00f` / `graphql-voyager` → `curl` introspection / 平台 `api_contract` / 手工 GraphQL 测试（voyager 仅可视化）；
  - `gdb` → `radare2` / `objdump` / `readelf` / `strings` 静态分析（容器 seccomp 本就禁止 ptrace）；
  - `pwsh` → 用 `python3` / `bash` / `ruby` / `perl` / `php` / `node` 改写 PoC；
  - `wedecode` / `unveilr` → 预装 `killwxapkg` + 平台 `mobile_decompile_audit`；
  - `hermes-dec` / `hbctool` → 平台内置 `ExtractHermesStrings` + `jadx` / `apktool` / `radare2`；
  - `uv` / `uvx` → `python3 -m pip` / `python3 -m venv` / `npx --no-install`；
  - `kiterunner` / `wsrepl` 等低频工具按 SKILL.md 在任务工作区安装或使用替代手法（`ffuf` / `wscat` / Node 内置 WebSocket）。
  NetExec 的 certipy/NFS 可选模块未装，smb/winrm/mssql/ldap 核心协议可用。外部字典（SecLists/rockyou）不内置，可挂载到 `/opt/wordlists` 并确保 worker 可读；`skills/src-wordlist/wordlists/` 自带小字典可直接用。
- 拉取模式使用远程镜像 tag；修改 Dockerfile/工具链后需重新构建并推送 `linya9527/blade:<tag>`（或使用本地构建模式 `./build.sh --docker && docker compose up -d --build`），否则全新机器拉到的旧镜像仍缺少新修复。升级命令：`docker compose pull blade && docker compose up -d --no-build`；当前远程镜像为 `linux/amd64`，arm64 需本地构建或另行发布多架构镜像。
- 录制代理 `9899` 不发布到宿主机，宿主浏览器或外部设备不能直接借它抓包；手机抓包需 `adb reverse`/显式代理或额外端口映射。
- 宿主机 `deploy/backup.sh` 等若直连 `127.0.0.1:5432` 会连不上（compose 未发布 postgres 端口），请通过 `docker exec`/compose 容器内备份，或仅在可信环境临时映射端口。
- `./data`、`./skills` 为宿主 bind mount：容器 root 会按需要 chown/收紧密钥与 searxng 配置（`data/searxng/settings.yml` 为 root-only `0600`），宿主机普通用户直接编辑可能权限不足；备份/恢复请使用 root 或容器卷。每个任务使用独立可写 `data/tasks/<id>/home` 作为 HOME/缓存/临时目录，skills 目录保持只读。
- SearXNG 启动配置会显式将 `ahmia`/`torch` 标为 `inactive`（无 Tor 代理时跳过加载），并生成 managed `limiter.toml`；Google/DuckDuckGo 等出口 403/超时及无反向代理时的 `X-Forwarded-For` 提示属于网络/部署环境因素，可配置 `SEARXNG_HTTP_PROXY`/`SEARXNG_HTTPS_PROXY` 或反代头消除。
- 容器内 `/proc`、磁盘与 CPU 指标反映容器/cgroup 限额而非宿主机全量；页面一键更新依赖可比较版本号，`0.9.53-dev`/本地 dirty 构建会禁用它。Docker 部署下自更新写入 `blade_runtime` 命名卷（同镜像重建保留，镜像更新时自动重置为镜像版本）；正式升级建议用 `docker compose pull blade && docker compose up -d --no-build` 更新镜像并同步 compose 环境变量与数据卷。

## 十、一致备份与恢复

`deploy/backup.sh` / `deploy/restore.sh` 覆盖 PostgreSQL、`data/`（流量 SQLite 与
evidence/正文）、`config.json`、`skills/`、`jwt.key` 与 `.env`，并在备份目录生成
`SHA256SUMS` 与 `manifest.json`（记录每一项是否真的存在——它们缺一个都不算失败，但
恢复时要能看出"这份备份里有没有它"）。两个脚本都拒绝在未确认停机的情况下运行；
**先停止 blade**，再执行：

```bash
sudo systemctl stop blade
BLADE_PG_DSN='postgres://...' \
BLADE_BACKUP_DIR=/var/backups/blade \
BLADE_BACKUP_QUIESCED=1 \
  ./deploy/backup.sh
```

恢复是破坏性操作，必须显式指定快照并确认停机：

```bash
sudo systemctl stop blade
BLADE_PG_DSN='postgres://...' \
BLADE_BACKUP_SNAPSHOT=/var/backups/blade/blade-backup-<时间戳> \
BLADE_RESTORE_QUIESCED=1 \
  ./deploy/restore.sh --yes
sudo systemctl start blade
```

恢复后检查 `/api/health`、任务列表、证据引用与最近日志；脚本会把恢复前的
`data/`、`skills/`、`config.json`、`jwt.key`、`.env` 留在 `.pre-restore-<时间戳>/`，
不要立即删除。

**失败会回滚**：`pg_restore --clean` 是先删后建，中途失败等于把库删了一半。脚本在动手
之前会先导一份"恢复前"快照（`<stage>/pre-restore.dump`），`pg_restore` 失败时用它把
数据库与数据文件一起退回原状；回滚本身失败时会打印手工处理路径。

**版本必须匹配**：`pg_restore` 比服务端**新**时，dump 里含有旧服务端不认识的语句
（典型：pg_dump 17+ 的 `SET transaction_timeout = 0`，PG16 会报 unrecognized
configuration parameter），恢复会在 `--clean` 之后中途失败。脚本会在动手前比较版本并
直接拒绝，按提示装与服务端同版本的 `postgresql-client-<major>`。

备份目录包含密钥与业务数据，必须限制访问权限并纳入异地保留策略。
