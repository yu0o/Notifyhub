# NotifyHub Lite

> 轻量、单文件的 Webhook 接收与邮件转发服务：登录保护、SQLite 消息库、模板自动识别、可视化面板，一条命令即可在 Alpine / Linux 上运行。

[![Go](https://img.shields.io/badge/Go-1.23+-00ADD8?logo=go)](https://go.dev/)
[![Linux](https://img.shields.io/badge/Linux-amd64%20%7C%20arm64-0d1527?logo=linux)](https://github.com/yu0o/Notifyhub/releases)
[![Alpine](https://img.shields.io/badge/Alpine-musl%20ready-0d597f?logo=alpine-linux)](https://www.alpinelinux.org/)
[![Single binary](https://img.shields.io/badge/Deploy-single%20binary-ff5a36)](https://github.com/yu0o/Notifyhub)
[![GitHub](https://img.shields.io/badge/GitHub-yu0o%2FNotifyhub-181717?logo=github)](https://github.com/yu0o/Notifyhub)
[![License](https://img.shields.io/badge/License-MIT-yellow.svg)](LICENSE)

![概览](docs/preview-v2-overview.png)

## 为什么是 NotifyHub Lite

很多通知服务需要 Docker、Python、Node 或外部数据库。NotifyHub Lite 只有一个 Go 二进制：

- **单文件**：前端页面、时区数据和 SQLite 驱动全部编进二进制
- **无 Docker**：不依赖容器、系统 Python、Node 或 CGO
- **轻量**：amd64 约 10.7 MB，arm64 约 10.3 MB；空载内存约 8–10 MB
- **本地优先**：消息写入 SQLite，SMTP 不可用时也不会丢消息
- **可读**：自动识别企业微信、钉钉、飞书、Slack、Grafana、Alertmanager、Uptime Kuma、GitHub 等 Webhook
- **可扩展**：支持自定义模板，按 JSON 路径匹配并渲染中文正文
- **适配广**：Alpine/OpenRC、Debian/Ubuntu、RHEL/Rocky/Alma 等 systemd 发行版

## 功能

- 管理员登录、Cookie 会话、CSRF 保护
- Webhook Token 自定义，支持 `/hook/<token>` 与 `/webhook/<token>`
- SQLite 消息库：列表、搜索、状态筛选、分页、详情
- 自动转发 / 手动转发 / 标记跳过 / 删除
- SMTP 测试邮件、STARTTLS、465 端口隐式 SSL
- 消息保留天数清理
- 消息模板：
  - 内置模板自动识别
  - 自定义模板：`match_key` + `match_value`
  - 占位符：`{{title}}`、`{{service}}`、`{{data.message}}`、`{{alerts.0.labels.alertname}}`、`{{json}}`
- 原始 JSON 查看与复制
- CDN / 反向代理真实 IP 自动识别
- IP 归属地、运营商异步查询，精确到市
- 最近 Webhook IP 诊断卡
- 桌面 / 手机自适应面板
- 右上角 GitHub 仓库入口

## 快速开始：单文件便携模式

从 [GitHub Releases](https://github.com/yu0o/Notifyhub/releases) 下载对应架构的文件：

```sh
# x86_64 / amd64
wget -O notifyhub-lite \
  https://github.com/yu0o/Notifyhub/releases/latest/download/notifyhub-lite-linux-amd64

# ARM64
# wget -O notifyhub-lite \
#   https://github.com/yu0o/Notifyhub/releases/latest/download/notifyhub-lite-linux-arm64

chmod +x notifyhub-lite
./notifyhub-lite
```

第一次启动会自动在**二进制同目录**创建 `data/`：

```text
data/
├── state.json          # 管理员、Token、SMTP 配置
├── messages.db         # SQLite 消息库
├── admin_password.txt  # 首次启动生成的管理员密码
└── messages.db-wal / messages.db-shm
```

终端会打印管理员账号、初始密码和 Webhook Token。默认监听 `0.0.0.0:8000`，浏览器访问 `http://服务器IP:8000`。

不需要 Docker、不需要先建目录，再次启动会复用 `data/` 里的状态和消息。

## 安装为系统服务

仓库里同时提供 OpenRC 与 systemd 安装脚本。先构建当前架构二进制：

```sh
git clone https://github.com/yu0o/Notifyhub.git
cd Notifyhub

CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
  go build -trimpath -buildvcs=false -ldflags '-s -w' \
  -o bin/notifyhub-lite-linux-amd64 .

sudo sh install.sh
```

`install.sh` 会自动判断：

- 有 `apk` + `rc-service`：Alpine / OpenRC
- 有 `systemctl` + `/run/systemd/system`：systemd 发行版

也可以指定：

```sh
sudo sh install-alpine.sh
sudo sh install-systemd.sh
```

安装后：

- 面板：`http://服务器IP:8000`
- 管理员账号：`admin`
- 初始密码：`/etc/notifyhub-lite/admin_password`
- 服务名：`notifyhub-lite`

Alpine：

```sh
rc-service notifyhub-lite status
rc-service notifyhub-lite restart
rc-update add notifyhub-lite default
```

systemd：

```sh
systemctl status notifyhub-lite
systemctl restart notifyhub-lite
journalctl -u notifyhub-lite -n 50
```

## 发送 Webhook

登录面板后，从概览页复制地址，格式为：

```text
http://服务器IP:8000/hook/<你的-Token>
```

JSON：

```sh
curl -X POST 'http://服务器IP:8000/hook/my-token-2026' \
  -H 'Content-Type: application/json' \
  -d '{"subject":"CPU 告警","message":"CPU 使用率 92%","host":"web-01","level":"warning"}'
```

纯文本：

```sh
curl -X POST 'http://服务器IP:8000/hook/my-token-2026' \
  -H 'Content-Type: text/plain' \
  -d '备份完成，耗时 3 分钟'
```

表单：

```sh
curl -X POST 'http://服务器IP:8000/hook/my-token-2026' \
  -d 'subject=磁盘告警&message=剩余 8%&host=db-01'
```

单次请求最大 256KB。

### 单条消息控制转发

即使开启了自动转发，也可以让某一条只入库、不发邮件：

```sh
curl -X POST 'http://服务器IP:8000/hook/my-token-2026' \
  -H 'Content-Type: application/json' \
  -H 'X-Notify-Forward: false' \
  -d '{"subject":"低优先级","message":"仅记录"}'
```

JSON 里也可以写：

```json
{"subject":"仅记录","message":"不转发","forward":false}
```

反过来，全局关闭自动转发时，用 `X-Notify-Forward: true` 或 `"forward":true` 可以只强制发送这一条。

## 消息模板

接收时会按以下顺序选择模板：

1. 先匹配自定义模板（按 `match_key` + `match_value`，第一个匹配的生效）
2. 再自动识别内置模板
3. 未命中时使用「通用 JSON」，把所有字段转成中文可读文本

内置模板：

| 模板 | 识别依据 | 主要字段 |
|---|---|---|
| 企业微信机器人 | `msgtype` | `text.content`、`markdown.content`、`news`、`template_card` |
| 钉钉机器人 | `msgtype` / `markdown.title` | `text`、`markdown`、`link`、`actionCard`、`feedCard` |
| 飞书机器人 | `msg_type` / `schema` / 交互卡片 | `content.text`、`content.post`、`elements` |
| Slack | `text` / `blocks` / `attachments` | 文本、附件标题、内容、链接 |
| Grafana | `alerts` + `status` / `title` | 告警状态、摘要、逐条告警 |
| Alertmanager | `alerts` + `groupKey` / `receiver` | 接收器、告警数量、逐条告警 |
| Uptime Kuma | `heartbeat` | 监控名、状态、消息、地址、时间 |
| GitHub | `repository` / `X-GitHub-Event` | 仓库、操作、发起人、Issue/PR/Release |
| 通用 JSON | 其他 JSON | 字段自动中文化、嵌套对象、数组 |

自定义模板在 **设置 → 消息模板** 中维护。匹配字段支持点路径和数组下标：

```text
event
data.type
alerts.0.labels.alertname
```

正文使用双大括号占位符：

```text
服务：{{service}}
状态：{{status}}
详情：{{message}}
完整 JSON：
{{json}}
```

自定义模板只影响保存后新收到的消息；旧消息不会自动重排。模板匹配失败时，原始 JSON 仍保留，可在详情里点 **查看原始 JSON**。

## 数据位置与备份

便携模式的数据在二进制同目录 `data/`；安装脚本模式的数据在 `/var/lib/notifyhub-lite/`。

| 内容 | 安装模式 | 便携模式 |
|---|---|---|
| 状态 / 管理员 / Token / SMTP | `/var/lib/notifyhub-lite/state.json` | `./data/state.json` |
| SQLite 消息库 | `/var/lib/notifyhub-lite/messages.db` | `./data/messages.db` |
| 初始密码文件 | `/etc/notifyhub-lite/admin_password` | `./data/admin_password.txt` |
| OpenRC 配置 | `/etc/conf.d/notifyhub-lite` | — |
| systemd 配置 | `/etc/default/notifyhub-lite` | — |

备份时先停服务，再一起复制 `state.json`、`messages.db`，以及可能存在的 `messages.db-wal`、`messages.db-shm`。

消息默认保留 30 天，可在面板改成 1–3650 天；清理任务每 6 小时运行一次。

## CDN 与真实 IP

面板通过域名 + CDN 访问时，直接连到源站的 IP 是 CDN 节点，不是真实客户端。后端会依次尝试常见请求头：

```text
CF-Connecting-IP
True-Client-IP
EO-Connecting-IP
Ali-CDN-Real-IP
X-Real-IP
X-Client-IP / X-Original-IP / X-Original-Forwarded-For
RFC Forwarded 的 for=
X-Forwarded-For 的第一个有效 IP
```

### 阿里云 ESA

如果诊断卡里的 `X-Forwarded-For` 只有 CDN 节点 IP，需要在阿里云 ESA 控制台开启真实客户端 IP 透传：

**站点管理 → 规则 → 转换规则 → 托管转换 → 添加真实客户端 IP 请求头**

默认头名是 `ali-real-client-ip`，NotifyHub Lite 会自动识别。相关文档：

- [ESA 托管转换](https://help.aliyun.com/en/edge-security-acceleration/esa/user-guide/managed-conversion)
- [ESA 基础说明](https://help.aliyun.com/zh/edge-security-acceleration/esa/support/fundamentals/)

升级不会回溯修改旧消息的来源 IP；请重新发送一条测试 Webhook 验证。

### IP 归属地

新消息入库后异步查询 IP 归属地：

- 优先 `ipwho.is`（中文，精确到省/市）
- 失败时用 `ip.sb` 兜底
- 相同 IP 缓存 24 小时
- 内网地址显示「内网地址」
- 查询失败不影响接收和转发

查询会把来源 IP 发给第三方接口；不想暴露时可在防火墙层禁用出站。

## 构建

需要 Go 1.23+：

```sh
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
  go build -trimpath -buildvcs=false -ldflags '-s -w' \
  -o bin/notifyhub-lite-linux-amd64 .

CGO_ENABLED=0 GOOS=linux GOARCH=arm64 \
  go build -trimpath -buildvcs=false -ldflags '-s -w' \
  -o bin/notifyhub-lite-linux-arm64 .
```

SQLite 驱动使用 `modernc.org/sqlite`，不依赖 CGO，因此 Alpine musl 与 glibc 发行版都能直接运行。

## GitHub Actions 自动发布

仓库内置 [`.github/workflows/release.yml`](.github/workflows/release.yml)：

- 推送 `v*` 标签时自动构建
- amd64 / arm64 并行编译
- `go mod verify` + `go vet`
- `CGO_ENABLED=0` 静态编译
- 直接上传裸二进制到 GitHub Release，不打包 zip
- 生成 `checksums.txt`

发布新版本：

```sh
git tag v2.5
git push origin v2.5
```

下载 Release 中的单个二进制即可运行；`amd64` 与 `arm64` 各是一个独立单文件。

## 命令行参数

```text
-addr            监听地址，默认 0.0.0.0:8000
-state           状态文件路径；默认 <二进制目录>/data/state.json
-db              SQLite 路径；默认 <二进制目录>/data/messages.db
-init            初始化状态文件后退出
-password-stdin 从标准输入读取初始密码
```

安装器还支持：

```sh
sudo NOTIFYHUB_ADMIN_PASSWORD='你的密码' sh install.sh
```

## 安全建议

- 首次登录后立即修改默认密码
- 面板不要直接暴露公网；必须暴露时放在 HTTPS 反向代理后，并限制来源 IP
- Token 等同于 Webhook 写入口令，泄露后立即在面板更换
- SMTP 密码保存在 `state.json`，文件权限由安装器设为 `0600`
- 本服务不做请求签名校验；生产环境使用随机长 Token，或在反向代理层增加鉴权与限流
- 只开放面板端口和实际使用的 Webhook 来源

## 常见问题

**Webhook 返回 404？**  
Token 不对，或路径不是 `/hook/<token>`、`/webhook/<token>`。

**消息显示待转发但没有邮件？**  
检查 SMTP 配置和消息详情里的错误；修好后点「转发邮件」。

**升级后消息页为空？**  
v1 不保存历史消息；v2 从升级后开始记录。

**Alpine 上 SMTP TLS 报证书错误？**  
安装 `ca-certificates`：`apk add ca-certificates`。安装器会尝试自动安装。

**时间显示不对？**  
服务配置里 `TZ` 默认 `Asia/Shanghai`，可在 `/etc/conf.d/notifyhub-lite` 或 `/etc/default/notifyhub-lite` 修改。

**CDN 来源 IP 还是节点 IP？**  
先在设置页的「最近 Webhook IP」诊断卡确认请求头；如果只有 CDN IP，需要在 CDN 控制台开启真实客户端 IP 透传，参考上面的阿里云 ESA 说明。

## 项目结构

```text
.
├── main.go                  # 启动、路由、Webhook 接收、SMTP
├── db.go                    # SQLite 消息库
├── messages_handlers.go     # 消息 API
├── templates.go             # 内置模板 / 自定义模板
├── template_handlers.go     # 模板 API
├── ipgeo.go                 # IP 归属地查询
├── web/
│   ├── app.html             # 管理面板
│   ├── login.html           # 登录页
│   └── static/              # CSS / JS / 图标
├── packaging/               # OpenRC / systemd 配置
├── install*.sh              # 安装脚本
├── .github/workflows/       # GitHub Actions 发布
└── docs/                    # 界面预览
```

## 界面预览

消息列表与详情：

![消息](docs/preview-v2-messages.png)

手机端：

<img src="docs/preview-v2-mobile-overview.png" width="360" alt="手机概览">

## 仓库描述

GitHub 仓库右上角 About 可直接填写：

> 轻量单文件 Webhook 转邮件服务：SQLite 消息库、模板自动识别、可视化面板、登录保护，支持 Alpine/Linux amd64/arm64。

Suggested topics：

```text
webhook smtp golang sqlite alpine self-hosted notify single-binary
```

## License

MIT License，详见 [LICENSE](LICENSE)。Copyright (c) 2026 李安之。

---

如果这个项目对你有用，欢迎 Star。问题、建议或新的 Webhook 模板，可以在 GitHub Issues 提出。
