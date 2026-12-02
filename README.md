# V2bX

A V2board node server based on multi core, modified from XrayR.  
一个基于多种内核的V2board节点服务端，修改自XrayR，支持V2ay,Trojan,Shadowsocks协议。

## 特点

* 永久开源且免费。
* 支持Vmess/Vless, Trojan， Shadowsocks, Hysteria1/2多种协议。
* 支持Vless和XTLS等新特性。
* Xray内核已支持 `xhttp`/`splithttp` 传输（可用于 VLESS + REALITY）。
* 支持单实例对接多节点，无需重复启动。
* 支持限制在线IP。
* 支持限制Tcp连接数。
* 支持节点端口级别、用户级别限速。
* 配置简单明了。
* 修改配置自动重启实例。
* 支持多种内核，易扩展。
* 支持条件编译，可仅编译需要的内核。

## 功能介绍

| 功能        | v2ray | trojan | shadowsocks | hysteria1/2 |
|-----------|-------|--------|-------------|----------|
| 自动申请tls证书 | √     | √      | √           | √        |
| 自动续签tls证书 | √     | √      | √           | √        |
| 在线人数统计    | √     | √      | √           | √        |
| 审计规则      | √     | √      | √           | √         |
| 自定义DNS    | √     | √      | √           | √        |
| 在线IP数限制   | √     | √      | √           | √        |
| 连接数限制     | √     | √      | √           | √         |
| 跨节点IP数限制  |√      |√       |√            |√          |
| 按照用户限速    | √     | √      | √           | √         |
| 动态限速      | √     | √      | √           | √         |

## TODO

- [ ] 完善使用文档

## 软件安装

### 一键安装

```
wget -N https://raw.githubusercontent.com/yamatu/yabx/main/install.sh && bash install.sh

# 安装指定版本
bash install.sh v1.0.7

# 系统 apt/dpkg 异常时，跳过基础依赖安装
V2BX_SKIP_BASE_INSTALL=1 bash install.sh v1.0.7

# 或者使用 curl 管道方式
bash <(curl -Ls https://raw.githubusercontent.com/yamatu/yabx/main/install.sh) v1.0.7
```

安装脚本会自动写入 systemd 服务，并保留你已有的 `/etc/V2bX/config.json`。首次安装会额外放置 XHTTP / Naive 示例配置：

安装完成后，执行 `v2bx` 会进入数字菜单（0/1/2...）管理模式，可直接进行安装/更新/重启/日志/配置生成等操作。

若仓库暂未发布 Release，脚本会自动切换为源码编译安装（默认包含 `xray + sing` 内核编译标签），同样可用 xhttp / naive。

- `/etc/V2bX/config_xhttp_reality.json`
- `/etc/V2bX/config_naive.json`
- `/etc/V2bX/xhttp_template.conf`

### 配置文件位置

- 主配置：`/etc/V2bX/config.json`
- DNS 配置：`/etc/V2bX/dns.json`
- 路由配置：`/etc/V2bX/route.json`
- 自定义出站：`/etc/V2bX/custom_outbound.json`
- 自定义入站：`/etc/V2bX/custom_inbound.json`

可通过 `v2bx` 菜单中的 `0` 编辑主配置，或 `13` 使用向导新建/重建配置。
`13` 向导已支持 `vless + xhttp` 预设，以及 `naive (sing)` 预设。
若选择 `CertMode=file`，向导会提示输入证书和私钥的实际路径（不再固定写死 `/etc/V2bX/`）。

### 多进程模式（每节点一个进程）

默认情况下所有节点跑在同一个进程里：任意节点启动失败会导致整个进程退出，面板更新 DNS 时也会触发全进程重启（所有节点瞬断）。
从 v1.0.51 起可以切换成"每节点一个 systemd 实例"，节点之间互不影响：

```bash
v2bx multi split      # 只生成 /etc/V2bX/nodes/*.json，先看看拆出来的配置
v2bx multi migrate    # 停掉 V2bX.service，改为 v2bx@<节点名> 实例
v2bx multi status     # 查看当前模式和每个实例的状态
v2bx multi rollback   # 随时回滚到单进程模式
```

`config.json` 不会被修改，`nodes/` 下每个节点有独立的配置、DNS 文件和日志，详见 [docs/MULTI_PROCESS.md](docs/MULTI_PROCESS.md)。
默认安装、默认行为和单进程模式的用法完全不变。
两种模式监听相同端口，只能有一个开机自启：从 v1.0.59 起，安装/更新脚本检测到多进程模式时会自动 `disable --now V2bX`，不会再把 `V2bX.service` 重新设为自启。

### 死连接回收（TCP keepalive）

xray-core 默认在监听器上关闭 TCP keepalive，`connIdle` 只回收代理会话，不管底层 TCP/TLS/HTTP2 连接。
客户端断网、换 IP 或 NAT 过期后，这些连接收不到 FIN/RST，会一直以 ESTAB 状态堆积。
从 v1.0.59 起，xray 内核的所有入站（tcp/ws/grpc/httpupgrade/xhttp）默认开启 keepalive：空闲 300 秒后开始探测，每 30 秒一次，
连续 `net.ipv4.tcp_keepalive_probes` 次无响应后由内核关闭连接。可在节点配置中调整：

```json
"TCPKeepAliveIdle": 300,
"TCPKeepAliveInterval": 30
```

`TCPKeepAliveIdle` 设为 `0` 或负数即关闭；`TCPKeepAliveInterval` 为 `0` 或负数时沿用内核的 `tcp_keepalive_intvl`。

### 日志中的用户 / 在线连接数排行

从 v1.0.60 起，访问日志和限速/拦截日志不再打印 `[节点]|uuid`，而是打印面板用户：

```
from 1.2.3.4:51234 accepted tcp:www.google.com:443 [[https://panel]-vless:3 -> ...] email: uid=123
```

`uid` 就是面板（XBoard 后台用户管理）里的用户 ID。XBoard 的节点接口不下发邮箱；如果面板的用户接口
额外返回 `email` 或 `username` 字段，日志会显示成 `alice@example.com(uid=123)`。

运行中的每个 V2bX 进程每 10 秒把在线快照写到 `/run/V2bX/online/`（仅 root 可读，不监听任何端口），
`v2bx online`（或菜单 17）汇总所有节点和多进程实例，按当前连接数排序：

```bash
v2bx online                 # 连接数排行（默认前 30 名）
v2bx online --uid 123       # 某个用户的节点和每个 IP 的连接数
v2bx online --per-device 20 --max-devices 2 --top 0
```

估算设备数 = `max(不同 IP 数, ⌈连接数 / --per-device⌉)`（默认每台设备约 30 个连接）。
超过面板设备限制标为“超限”；面板未设限制时超过 `--max-devices`（默认 3）标为“可疑”。
这是估算：节点在 CDN 后面且未配置真实 IP 透传时，IP 数会偏高；hysteria2 只统计 IP，不统计连接数。

### Cloudflare DNS acme.sh certificate

The one-click script installs `/usr/local/V2bX/acme_cf.sh` and exposes it through `v2bx acme`.
It uses acme.sh with Cloudflare DNS validation, writes certificates to `/etc/V2bX/fullchain.cer`
and `/etc/V2bX/cert.key` by default, and restarts `V2bX.service` after a successful issue or renew.

```bash
v2bx acme setup

# or edit the config directly:
vi /etc/V2bX/acme_cf.env
CF_Token='your_cloudflare_api_token'
CF_Account_ID='your_cloudflare_account_id'
DOMAIN='domain.com'

v2bx acme issue
v2bx acme renew
v2bx acme status
```

If `/root/.acme.sh/acme.sh` does not exist, the helper installs acme.sh automatically and enables
the acme.sh cron job. For V2bX nodes, set `CertMode` to `file` and use the default paths above.

### XHTTP 使用说明

- 项目已在 `core/xray/inbound.go` 中处理 `xhttp`/`splithttp` 入站网络类型。
- 面板节点请使用 `vless` 协议并将 `network` 设为 `xhttp`。
- 若你的面板把 `host/port/sni/tls/flow` 拆到外层字段，请在外层填写；`network_settings` 只填 xhttp 细节参数。
- `network_settings` 可参考安装后生成的 `/etc/V2bX/xhttp_template.conf`。
- 完整示例可参考 `example/config_xhttp_reality.json`。
- 若面板的 `headers`/`sockopt`/`tlsSettings` 传空数组（`[]`），会导致 xray 报错；建议面板侧传对象（`{}`）。
- 若 `mode=stream-one` 且面板仍下发了 `downloadSettings`，后端会自动忽略该字段以避免启动失败。
- 面板没有下发 `network_settings` 时使用传输层默认参数（v1.0.61 之前会直接 panic 退出）。
- **XHTTP 走 CDN**：节点看到的来源是 CDN 节点 IP，在线 IP、设备限制和 `v2bx online` 都会失真。
  在节点配置里声明 CDN 会带上的请求头，xhttp/ws/httpupgrade/grpc 就会改用 `X-Forwarded-For` 里的真实 IP：

  ```json
  "TrustedXForwardedFor": ["CF-Connecting-IP"]
  ```

  只有请求带了这些头才信任 `X-Forwarded-For`。务必用防火墙只放行 CDN 的回源 IP，否则客户端可以直连并伪造 IP。
  直连（不走 CDN）的节点不要配置。

### Naive 使用说明

- 面板节点请使用 `naive` 协议，本地 `config.json` 中节点 `Core` 请使用 `sing`。
- 安装后可直接参考 `/etc/V2bX/config_naive.json`，或用 `v2bx` 菜单的 `13` 生成 naive 配置。
- naive 需要 TLS 证书，建议不要使用 `CertMode=none`。

### XBoard 对接说明

- 用户流量上报（`/push`）按 **用户 ID(uid)** 统计，不是 uuid。
- 在线设备上报（`/alive`）支持 uid 映射，并兼容更多 XBoard v1/v2 路径。
- 节点状态上报（`/status`）支持 XBoard 所需结构：`cpu`、`mem.total/used`、`swap.total/used`、`disk.total/used`。
- 节点在线数会按 `uid+ip` 粒度尽量贴近设备数；若同一用户在同一公网 IP 下多设备并发，要做到绝对精确需每设备独立 UUID。
- XBoard 的节点红绿灯绿色依赖 `last_check_at` + `last_push_at`；后端已针对 XBoard 将上报周期约束在 20s~4m，并在启动时立即上报一次。
- 已支持通过 `/alive` + `/alivelist` 同步在线 IP，用于跨节点在线 IP 限制。
- XBoard 的在线/流量统计由队列异步入库，请确保队列在运行：`php artisan queue:work --queue=online_sync,traffic_fetch,stat,default --tries=1`。

### 手动安装

[手动安装教程](https://v2bx.v-50.me/v2bx/v2bx-xia-zai-he-an-zhuang/install/manual)

## 构建
``` bash
# 默认构建 xray + sing 内核（支持 xhttp / naive）
go build -v -o ./V2bX -tags "xray sing with_reality_server with_quic with_grpc with_utls with_wireguard with_acme" -trimpath -ldflags "-s -w -buildid="

# 如需自定义 tags，可在安装脚本中设置：
# V2BX_BUILD_TAGS="xray sing hysteria2 with_reality_server with_quic with_grpc with_utls with_wireguard with_acme" bash install.sh
```

## 配置文件及详细使用教程

[详细使用教程](https://v2bx.v-50.me/)

## 免责声明

* 此项目用于本人自用，因此本人不能保证向后兼容性。
* 由于本人能力有限，不能保证所有功能的可用性，如果出现问题请在Issues反馈。
* 本人不对任何人使用本项目造成的任何后果承担责任。
* 本人比较多变，因此本项目可能会随想法或思路的变动随性更改项目结构或大规模重构代码，若不能接受请勿使用。

## Thanks

* [Project X](https://github.com/XTLS/)
* [V2Fly](https://github.com/v2fly)
* [VNet-V2ray](https://github.com/ProxyPanel/VNet-V2ray)
* [Air-Universe](https://github.com/crossfw/Air-Universe)
* [XrayR](https://github.com/XrayR/XrayR)
* [sing-box](https://github.com/SagerNet/sing-box)
* [V2bX](https://github.com/wyx2685/V2bX)

## Stars 增长记录

[![Stargazers over time](https://starchart.cc/Fearless743/V2bX.svg)](https://starchart.cc/Fearless743/V2bX)
