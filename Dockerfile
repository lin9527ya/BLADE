# syntax=docker/dockerfile:1
#
# 运行镜像（不在镜像里编译）：只装常用工具，放入**预编译好的 Linux 单二进制**。
# 二进制由 CI 的 binaries job 交叉编译（纯 Go、无 QEMU），按目标架构放在
# 构建上下文的 dist/<TARGETARCH>/blade。这样多架构构建时 arm64 只需模拟 apt 层，
# 不再模拟 Next/Go 编译，速度快得多。
#
# 本地手动构建镜像时，先自行准备二进制：
#   cd web && npm run build:static && cd ..
#   cp -r web/out server/webui/dist
#   CGO_ENABLED=0 GOARCH=amd64 go build -tags embedui -o dist/amd64/blade ./cmd/blade
#   docker build -t blade:local .
# Pin the multi-arch base image digest so a rebuild cannot silently pick a new
# OS layer. Update this digest deliberately when refreshing the toolchain.
# golang:1.26-bookworm 当前对应 1.26.12-bookworm。
FROM --platform=$BUILDPLATFORM golang:1.26-bookworm@sha256:3b99e9aac875be108f84977411858dff8155b1ee26f154a4c025139f7b3353ff AS killwxapkg-builder
ARG TARGETARCH
ARG KILLWXAPKG_VERSION=v2.4.1
RUN git clone --depth 1 --branch ${KILLWXAPKG_VERSION} https://github.com/Ackites/KillWxapkg /tmp/killwxapkg \
    && cd /tmp/killwxapkg \
    && CGO_ENABLED=0 GOOS=linux GOARCH=${TARGETARCH} go build -trimpath -ldflags="-s -w" -o /tmp/killwxapkg_bin .

# 预编译渗透/侦察常用 Go 工具（按 TARGETARCH 交叉编译，运行时镜像无需 Go）。
FROM --platform=$BUILDPLATFORM golang:1.26-bookworm@sha256:3b99e9aac875be108f84977411858dff8155b1ee26f154a4c025139f7b3353ff AS tools-builder
ARG TARGETARCH
ARG FFUF_VERSION=v2.3.0
ARG NUCLEI_VERSION=v3.11.1
ARG HTTPX_VERSION=v1.12.0
ARG SUBFINDER_VERSION=v2.17.0
ARG KATANA_VERSION=v1.8.0
ARG NAABU_VERSION=v2.8.0
ARG DNSX_VERSION=v1.3.1
ARG CHISEL_VERSION=v1.13.0
ARG GOBUSTER_VERSION=v3.8.2
RUN set -eux; \
    mkdir -p /out; \
    export CGO_ENABLED=0 GOOS=linux GOARCH=${TARGETARCH} GOPROXY=https://proxy.golang.org,direct; \
    GOBIN=/out go install github.com/ffuf/ffuf/v2@${FFUF_VERSION}; \
    GOBIN=/out go install github.com/projectdiscovery/nuclei/v3/cmd/nuclei@${NUCLEI_VERSION}; \
    GOBIN=/out go install github.com/projectdiscovery/httpx/cmd/httpx@${HTTPX_VERSION}; \
    GOBIN=/out go install github.com/projectdiscovery/subfinder/v2/cmd/subfinder@${SUBFINDER_VERSION}; \
    GOBIN=/out go install github.com/projectdiscovery/katana/cmd/katana@${KATANA_VERSION}; \
    GOBIN=/out go install github.com/projectdiscovery/naabu/v2/cmd/naabu@${NAABU_VERSION}; \
    GOBIN=/out go install github.com/projectdiscovery/dnsx/cmd/dnsx@${DNSX_VERSION}; \
    GOBIN=/out go install github.com/jpillora/chisel@${CHISEL_VERSION}; \
    GOBIN=/out go install github.com/OJ/gobuster/v3@${GOBUSTER_VERSION}; \
    ls -la /out

FROM python:3.12-slim-bookworm@sha256:e697c81897302a4c4333bade000d98038fbb21eb064f8ee1fd42d02ebcd9d337
COPY --from=killwxapkg-builder /tmp/killwxapkg_bin /usr/local/bin/killwxapkg
COPY --from=killwxapkg-builder /tmp/killwxapkg/LICENSE /usr/share/licenses/KillWxapkg/LICENSE
COPY --from=tools-builder /out/ /usr/local/bin/
ARG TARGETARCH
# Pin the browser toolchain: :latest made image contents non-reproducible and a
# routine rebuild could silently change the agent's browser/MCP behavior.
ARG PLAYWRIGHT_VERSION=1.64.1
ARG PLAYWRIGHT_MCP_VERSION=0.0.83
ARG PLAYWRIGHT_CLI_VERSION=0.1.22
# 移动端工具链的版本钉在这里，与 Playwright 同一纪律：不写 :latest，
# 重建镜像不会悄悄换掉 agent 手里的 adb/jadx/apktool 行为。
ARG JADX_VERSION=1.5.6
ARG APKTOOL_VERSION=2.11.1
ARG FRIDA_VERSION=16.7.19
ARG FRIDA_TOOLS_VERSION=13.7.1
# 上游产物校验值（升级版本时一并更新）。jadx-1.5.6.zip 由发布方在本地下载后核对。
ARG JADX_SHA256=545ea2be9c242511bc145755cf4bda2485ade42966e096f8b4d3da2a230e8974
ARG APKTOOL_SHA256=56d59c524fc764263ba8d345754d8daf55b1887818b15cd3b594f555d249e2db
# 常用工具：ripgrep / curl / vim，加一批 recon 常备件（按需增删）。
# Node 用**官方二进制 + 写死的 sha256**，不用 `curl … | bash` 的 NodeSource 脚本：
# 那条路每次构建都会执行上游的最新安装脚本（可被随时替换），与前面对 jadx/apktool
# 的纪律不一致。bookworm 自带的 apt nodejs 是 18，Playwright 要求 >=20，所以自己装。
ARG NODE_VERSION=22.14.0
ARG NODE_SHA256_AMD64=69b09dba5c8dcb05c4e4273a4340db1005abeafe3927efda2bc5b249e80437ec
ARG NODE_SHA256_ARM64=08bfbf538bad0e8cbb0269f0173cca28d705874a67a22f60b57d99dc99e30050
# 移动端三件套：
#   adb            —— Debian bookworm 的 android-sdk-platform-tools（连真机/模拟器）
#   jadx / apktool —— 都跑在 JRE 上，装 openjdk-17-jre-headless；apktool 用上游 jar
#                     + 一个三行 wrapper（上游没有 shell 入口，只有 .bat/.jar）
# 注意：**不装 Android SDK 本体**（几十 GB），adb 只需要 platform-tools 客户端；
# 模拟器与真机在容器外，adb 通过 TCP（adb connect）连过去。
# apt 包版本由固定 digest 的基础镜像对应的 Debian bookworm 仓库解析；不逐包锁死
# 版本（安全更新会替换仓库版本，锁旧版本会导致后续构建直接失败）。
# NetExec v1.5.1（固定到提交）；其 pyproject 里 certipy-ad 依赖名与上游新仓库冲突，
# 用 --no-deps 安装后显式固定核心依赖，避免 pip 解析失败。
RUN apt-get update && apt-get install -y --no-install-recommends \
      ca-certificates ripgrep curl wget vim git jq unzip xz-utils \
      dnsutils iputils-ping netcat-openbsd inetutils-telnet whois nmap \
      adb apksigner aapt zipalign libimobiledevice-utils openjdk-17-jre-headless \
      openssh-client sshpass smbclient default-mysql-client proxychains4 \
      libusbmuxd-tools ruby php-cli file xxd patch binutils zip postgresql-client \
      procps iproute2 lsof tcpdump sqlmap hydra whatweb masscan yara binwalk john hashcat \
    && pip install --no-cache-dir frida==${FRIDA_VERSION} frida-tools==${FRIDA_TOOLS_VERSION} \
      requests==2.33.1 beautifulsoup4==4.14.3 lxml==6.2.1 PyYAML==6.0.5 cryptography==47.0.0 \
      impacket==0.13.1 objection==1.12.5 dirsearch==0.5.0 \
    && pip install --no-cache-dir --no-deps "git+https://github.com/Pennyw0rth/NetExec@c7dc286ba65daf10402cdc470e531b84e6d3d911" \
    && pip install --no-cache-dir \
      aardwolf==0.2.17 argcomplete==3.9.1 asyauth==0.0.26 bloodhound-ce==1.9.1 \
      dploot==4.1.3 dsinternals==1.2.5 jwt==1.4.0 lsassy==3.1.16 masky==0.2.1 \
      minikerberos==0.4.13 neo4j==6.4.1 paramiko==5.1.0 pefile==2024.8.26 \
      pyasn1-modules==0.4.2 pylnk3==0.4.3 pypsrp==0.9.1 pypykatz==0.6.13 \
      python-dateutil==4.0.0 python-libnmap==0.7.3 requests==2.33.1 rich==15.0.0 \
      sqlalchemy==2.1.10 termcolor==3.4.0 terminaltables==3.1.10 xmltodict==1.1.1 \
    && for n in GetUserSPNs GetNPUsers secretsdump wmiexec psexec smbexec findDelegation getST GetADUsers; do \
         [ -f "/usr/local/bin/${n}.py" ] && ln -sf "/usr/local/bin/${n}.py" "/usr/local/bin/impacket-${n}"; \
       done \
    && rm -rf /var/lib/apt/lists/*
# radare2 已从 Debian bookworm 主仓库移除，改从上游固定版本 .deb 安装并校验写死 sha256。
ARG RADARE2_VERSION=6.2.6
ARG RADARE2_SHA256_AMD64=0dddf90e217e38a6a658881b9ec7e217198487c75b7f82a332b3cbd30834636f
ARG RADARE2_SHA256_ARM64=527a8c8a970d5d5013d46ba20d50ef884e33650285c9b3ced64f225b87b7573d
RUN set -eux; \
    case "${TARGETARCH}" in \
      amd64) r2_arch=amd64; r2_sha="${RADARE2_SHA256_AMD64}" ;; \
      arm64) r2_arch=arm64; r2_sha="${RADARE2_SHA256_ARM64}" ;; \
      *) echo "unsupported TARGETARCH: ${TARGETARCH}" >&2; exit 1 ;; \
    esac; \
    curl -fsSL -o /tmp/radare2.deb "https://github.com/radareorg/radare2/releases/download/${RADARE2_VERSION}/radare2_${RADARE2_VERSION}_${r2_arch}.deb"; \
    echo "${r2_sha}  /tmp/radare2.deb" | sha256sum -c -; \
    apt-get update; \
    apt-get install -y --no-install-recommends /tmp/radare2.deb; \
    rm -f /tmp/radare2.deb; rm -rf /var/lib/apt/lists/*; \
    radare2 -v
# Node（官方二进制，按目标架构校验 sha256）。
RUN set -eux; \
    case "${TARGETARCH}" in \
      amd64) node_arch=x64;   node_sha="${NODE_SHA256_AMD64}" ;; \
      arm64) node_arch=arm64; node_sha="${NODE_SHA256_ARM64}" ;; \
      *) echo "unsupported TARGETARCH: ${TARGETARCH}" >&2; exit 1 ;; \
    esac; \
    curl -fsSL -o /tmp/node.tar.xz "https://nodejs.org/dist/v${NODE_VERSION}/node-v${NODE_VERSION}-linux-${node_arch}.tar.xz"; \
    echo "${node_sha}  /tmp/node.tar.xz" | sha256sum -c -; \
    tar -xJf /tmp/node.tar.xz -C /usr/local --strip-components=1 --no-same-owner; \
    rm -f /tmp/node.tar.xz; \
    node --version; npm --version
# jadx（反编译）与 apktool（解包/重打包）。
#
# 两者都从上游按**固定版本 URL** 取，并校验**写死的 sha256**：镜像内容必须可复现，
# 上游替换产物或传输截断都要在构建期失败，而不是悄悄装进一个坏的工具。
# 校验值由发布方维护：升级版本时同时改 ARG 与对应 SHA256。
#
# 为什么 jadx 用包装脚本而不是 symlink：bin/jadx 靠 `dirname $0/..` 定位 lib/，
# 软链会让它解析到 /usr/local 而不是 /opt/jadx。
RUN set -eux; \
    curl -fsSL -o /tmp/jadx.zip "https://github.com/skylot/jadx/releases/download/v${JADX_VERSION}/jadx-${JADX_VERSION}.zip"; \
    echo "${JADX_SHA256}  /tmp/jadx.zip" | sha256sum -c -; \
    mkdir -p /opt/jadx; unzip -q /tmp/jadx.zip -d /opt/jadx; rm -f /tmp/jadx.zip; \
    printf '#!/bin/sh\nexec /opt/jadx/bin/jadx "$@"\n' > /usr/local/bin/jadx; \
    chmod +x /usr/local/bin/jadx; \
    curl -fsSL -o /opt/apktool.jar "https://github.com/iBotPeaches/Apktool/releases/download/v${APKTOOL_VERSION}/apktool_${APKTOOL_VERSION}.jar"; \
    echo "${APKTOOL_SHA256}  /opt/apktool.jar" | sha256sum -c -; \
    printf '#!/bin/sh\nexec java -jar /opt/apktool.jar "$@"\n' > /usr/local/bin/apktool; \
    chmod +x /usr/local/bin/apktool; \
    jadx --version; apktool --version; adb version
# 预装 Playwright MCP 与 CLI（全局），运行时不再 npx 联网下载。
# 浏览器装到所有 agent 用户（含降权后的 blade-worker / per-task UID）可读的共享目录；
# 不要把浏览器留在 /root/.cache（/root 为 0700，worker 无法读取）。
ENV PLAYWRIGHT_BROWSERS_PATH=/ms-playwright \
    NODE_PATH=/usr/local/lib/node_modules \
    RECON_PLAYWRIGHT=/usr/local/lib/node_modules/playwright \
    CHROMIUM=/usr/local/bin/chromium \
    RECON_CHROMIUM=/usr/local/bin/chromium \
    NPM_CONFIG_UPDATE_NOTIFIER=false \
    PYTHONDONTWRITEBYTECODE=1 \
    PYTHONSAFEPATH=1 \
    PYTHONNOUSERSITE=1 \
    GIT_CONFIG_NOSYSTEM=1 \
    GIT_CONFIG_GLOBAL=/dev/null \
    GIT_TERMINAL_PROMPT=0 \
    GIT_ALLOW_PROTOCOL=http:https
RUN npm install -g @playwright/mcp@${PLAYWRIGHT_MCP_VERSION} @playwright/cli@${PLAYWRIGHT_CLI_VERSION} \
      playwright@${PLAYWRIGHT_VERSION} puppeteer-core wscat @electron/asar \
    && playwright-cli --help \
    && playwright install --with-deps chromium \
    && chmod -R a+rX /ms-playwright \
    && chrome="$(find /ms-playwright -path '*/chrome-linux*/chrome' -type f | head -n 1)" \
    && test -n "$chrome" \
    && printf '#!/bin/sh\nexec "%s" "$@"\n' "$chrome" > /usr/local/bin/chromium \
    && chmod 0755 /usr/local/bin/chromium \
    && ln -sf /usr/local/bin/chromium /usr/local/bin/google-chrome \
    && chromium --version \
    && rm -rf /var/lib/apt/lists/*
# nuclei-templates 固定版本，供 worker 直接使用（默认路径在 root 家目录会不可读）。
ARG NUCLEI_TEMPLATES_VERSION=v10.5.4
ENV NUCLEI_TEMPLATES=/opt/nuclei-templates
RUN git clone --depth 1 --branch ${NUCLEI_TEMPLATES_VERSION} https://github.com/projectdiscovery/nuclei-templates.git /opt/nuclei-templates \
    && rm -rf /opt/nuclei-templates/.git \
    && chmod -R a+rX /opt/nuclei-templates
# 默认 agent 降权用户：docker-compose 默认设置 BLADE_AGENT_USER=blade-worker。
# 服务端仍以 root 启动（setuid 降权需要），agent 的 Bash/长任务/自定义工具/MCP stdio
# 以该用户执行，读不到 /app/data 下的 jwt.key/config.json 与 root 家目录密钥。
RUN groupadd --system blade-worker \
    && useradd --system --gid blade-worker --create-home --home-dir /var/lib/blade-worker --shell /usr/sbin/nologin blade-worker \
    && ln -sfn /opt/nuclei-templates /var/lib/blade-worker/nuclei-templates

WORKDIR /app
# 预编译好的对应架构二进制（dist/amd64/blade 或 dist/arm64/blade）
COPY dist/${TARGETARCH}/blade /app/blade
# 守护启动脚本：进程退出后按退出码决定是否重新拉起，页面一键更新靠它完成换装。
# 它同时负责把 SIGTERM 转发给 blade —— docker stop 只把信号发给 PID 1，
# 不转发的话 blade 收不到、做不了优雅关闭，10 秒后被 SIGKILL 硬杀。
COPY start.sh /app/start.sh
ENV BLADE_RUNTIME_DIR=/app/runtime \
    BLADE_BASE_DIR=/app
RUN chmod +x /app/blade /app/start.sh && mkdir -p /app/runtime
COPY skills/ /app/skills/
# data/（SQLite + jwt.key）持久化点
VOLUME ["/app/data"]
EXPOSE 19898 9899
ENTRYPOINT ["/app/start.sh"]
# 容器内必须监听容器网卡，否则 docker-compose 的 127.0.0.1:19898:19898 根本到不了
# （端口映射转发到容器 IP，不是容器 loopback）。公网暴露面由宿主侧映射控制：
# docker-compose.yml 仍只发布到 127.0.0.1。
CMD ["-addr", ":19898", "-proxy", "127.0.0.1:9899"]
