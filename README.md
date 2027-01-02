<div align="center">
  <h1>vnray</h1>
  <p>基于 V2Ray 协议的内网穿透：客户端主动建隧道，把整个内网网络暴露给一个公网入口。</p>
  <p>
    <a href="README.en.md">English</a>
  </p>
  <p>
    <a href="https://go.dev/"><img src="https://img.shields.io/github/go-mod/go-version/hhy50/vnray?style=flat-square" alt="Go 版本"></a>
  </p>
</div>

## AMOS 嵌入式连接

独立版与嵌入式 Server 的 P2P 会话都使用 go-libp2p DCUtR。嵌入式 Server 默认在用户端口上监听 UDP/QUIC，可通过 `server.Config.RelayTCP` 增设 TCP 协商端口。

---

## 它解决什么问题？

- 家庭宽带没有公网 IP，无法直接访问 NAS、路由器或家里的开发环境；
- 公司内网的测试 API、数据库或 SSH 服务，不应该直接暴露在公网；
- 多台机器分别能访问不同网络，想从一个公网入口统一接入；
- 只开放出站连接，不方便在防火墙或 NAT 上配置入站端口。

一般的内网穿透实现都是 **端口映射** 和 **组网**

- 端口映射，每个客户端都需要占用服务端的一个端口，并且强依赖客户端的配置
- 组网，主要是配置繁琐

### Vnray

- **Vnray的核心逻辑就是通过一个客户端，把客户端的网络环境暴露出来**
- 服务端按用户绑定选择出口客户端。常规接入经过服务端转发，vnuser 也可与出口客户端打洞直连。
- 从架构上来看, 它就像是在客户端装了一个v2ray服务端, 然后通过端口映射的形式, 让公网可以访问到客户端的v2ray服务端, 实际上并不是这种实现


## 工作原理

```text
┌────────┐        ┌──────────────┐        ┌──────────────┐        ┌──────────┐
│  用户  │ ─────▶ │ 公网服务端    │ ◀───── │ 内网客户端    │ ─────▶ │ 目标服务 │
└────────┘        │ 认证/路由/管理 │ 隧道    │ 访问目标网络  │        └──────────┘
                  └──────────────┘        └──────────────┘
```

| 组件 | 部署位置 | 职责 |
| --- | --- | --- |
| **服务端** | 有公网入口的机器 | 认证、路由、管理台，把用户流量按绑定关系转发 |
| **内网客户端** | 内网/目标网络 | 主动连接服务端，把请求转发到本机所在网络 |
| **用户客户端** | 用户设备 | 用 VLESS / VMess / Shadowsocks 连接服务端，或用 vnuser 直连内网客户端 |

## 核心能力

- **客户端主动建隧道**：只发起出站连接，适配 NAT 与防火墙；
- **多客户端出口**：一个服务端接多台客户端，把不同用户绑定到不同出口，支持 `server:self` 服务端本机出口；
- **VLESS / VMess / Shadowsocks 接入**：标准 v2ray / ss 客户端直接连接，mux 与 XUDP；
- **端口映射**：把客户端侧的 TCP 服务映射到公网端口，独立统计上下行流量；
- **链路加密**：客户端与服务端之间的隧道默认 ChaCha20-Poly1305 AEAD，可在管理台关闭；
- 服务端管理**用户出站规则**，P2P 会话由出口客户端执行拒绝和直连名单。
- **路由与 Host 映射**：客户端侧直连规则、域名到 IP 映射，服务端热更新下发；
- **带宽控制**：按用户限制上下行带宽；


## 快速开始

从 [Releases](https://github.com/hhy50/vnray/releases) 下载对应平台的 `vnserver`（服务端）与 `vnclient`（客户端），并从仓库 [`configs/`](configs/) 目录获取示例配置。

### 1. 启动服务端

示例配置 [`configs/server.yaml`](configs/server.yaml) 默认：`9000` 客户端隧道、`8080` 管理台（账号 `admin/admin`）、`bindings.db`（SQLite）。

```bash
./vnserver -c configs/server.yaml
```

首次启动会自动初始化数据库，并插入一把范围为 `default:*` 的初始密钥 `2nC7NBBcutpkJg0cPkyQgkzXqtWrri/JB4QyXI5N258=`（与示例客户端配置一致）。生产环境请在管理台重新生成密钥。

### 2. 启动客户端

在能访问目标服务的机器上，编辑 [`configs/client.yaml`](configs/client.yaml) 后启动：

```yaml
server:
  addr: <服务端公网地址>:9000
  auth_key: 2nC7NBBcutpkJg0cPkyQgkzXqtWrri/JB4QyXI5N258=
group: default        # 分组，留空用 default
name: desktop-01      # 组内实例名，留空生成 <hostname>-<IPv4>
```

```bash
./vnclient -c configs/client.yaml
```

客户端保持长连接，断线自动重连。

### 3. 打开管理台创建用户

访问 `http://<服务端地址>:8080`：

1. **客户端**页确认客户端在线；
2. **插件**页启用入站协议并设置监听端口；
3. **用户**页创建用户，选择协议与出口客户端，复制连接信息导入 v2ray / ss 客户端；
4. 需要暴露内网 TCP 服务时，在**端口映射**页创建映射。

OpenWrt 可使用 [`openwrt/`](openwrt/README.md) 的客户端插件（LuCI 配置页、开机自启、多架构打包）。

### 4. 可选的 P2P 接入

`vnuser` 在本机提供 SOCKS5 CONNECT 代理。`vnserver` 通过加密控制连接验证双方身份，绑定临时 Peer ID，并授权 `vnclient` 预留 Circuit Relay v2 中转。Circuit Relay v2 仅用于 DCUtR 协商。业务流只允许 QUIC 或 TCP 直连，最多等待 6 秒，失败即关闭。每条 TCP 转发和每个 UDP 会话各使用一条 libp2p 原生双向流，业务层不再叠加 yamux。TCP 控制通道仍使用 yamux。会话协议升级到 /vnray/session/2.0.0，须同步更新 vnuser 和 vnclient（嵌入版为 Bridge DLL 和 Agent）。服务端撮合协议不变。

请同时升级 `vnserver`、`vnclient` 和 `vnuser`。新版不兼容旧的 UDP 打洞协议。

1. 确认 [server.yaml](configs/server.yaml) 的 `server.p2p_listen` 已配置，例如 `0.0.0.0:9000`，修改后重启。放行该 UDP 端口，保留客户端隧道的 TCP 端口和传输加密。
2. 管理台启用 `vnray-user` 插件，例如 TCP 9001。创建 `vn-v1` 用户，绑定在线的内网客户端，保存自动生成的随机用户密钥。请为每个用户单独生成密钥。
3. 在用户设备运行下面的命令。源码可用 `go build -o vnuser ./cmd/user` 构建。将示例的 `127.0.0.1:9001` 换成服务端的用户入站地址。

```bash
read -rs -p 'vn-v1 user key> ' VNRAY_USER_KEY
export VNRAY_USER_KEY
./vnuser --server 127.0.0.1:9001 --listen 127.0.0.1:1080
```

看到 `encrypted p2p session established` 后，将应用的 SOCKS5 代理设为 `127.0.0.1:1080`，使用代理端解析域名。也可以复制 [configs/user.yaml](configs/user.yaml)，写入 `key` 或保留环境变量后运行：

```bash
./vnuser --config configs/user.yaml
```

`--listen` 只接受回环 IP。`--server`、`--listen`、`--key` 可覆盖配置文件；密钥也可写入配置文件的 `key` 字段，未配置时读取 `VNRAY_USER_KEY`。命令行参数可能被本机进程列表记录。会话建立失败或掉线后，`vnuser` 每 5 秒重试一次。

#### STUN 与直连

两端默认并行查询小米（`stun.miwifi.com:3478`）、Cloudflare（`stun.cloudflare.com:3478`）和 Google（`stun.l.google.com:19302`）。节点可见请求的公网 IP 和端口。请求复用 QUIC 的 IPv4 UDP 监听端口，仅发送标准 STUN Binding 请求。使用回环地址连接协调服务时，默认跳过公共节点。

在 `vnclient` 和 `vnuser` 各自的进程环境中设置 `VNRAY_STUN_SERVERS` 可覆盖默认列表。填写最多 6 个以逗号分隔的 `主机:端口`，填 `off` 可关闭。嵌入式应用同样适用。

STUN 与服务端登记并行，收集窗口为 2 秒。DCUtR 每轮读取最新候选地址，最多尝试三轮。STUN 不可用时，仍可使用协调节点观测到的地址、公网 IPv6 和同出口的内网地址。日志中 `path=udp` 表示 QUIC 直连，`path=tcp` 表示 TCP 直连。`stun_mappings` 统计去重后的 STUN 映射数量。

#### 适用范围

- 独立版需要能通过 IPv4 访问服务端的 UDP/QUIC 端口。服务端做端口映射时须保留端口号。
- 两端会获知对方的网络地址。服务端观察到相同出口 IP 时，双方也会尝试内网地址。
- 控制连接需保持在线。相关用户、客户端配置或出站规则变更时，服务端撤销会话，双方需重新配对。
- 服务端不统计直连业务字节。设置了用户限速、客户端并发上限或绑定 `server:self` 时，无法创建 P2P 会话。

## 端口与协议

| 用途 | 默认 / 配置位置 | 说明 |
| --- | --- | --- |
| 客户端隧道 | `9000`（`server.listen`） | 客户端主动连接，不承载用户协议 |
| vnray-user 用户入站 | 插件页配置（如 `9001`） | `vn-v1` 用户的独立端口，默认停用 |
| DCUtR 协调 | `server.p2p_listen`，默认关闭 | UDP/QUIC，供双方登记和 Circuit Relay v2 打洞协商使用 |
| 管理台 | `8080`（`admin.listen`） | 管理客户端、用户、插件、端口映射 |
| VMess / VLESS / SS 入站 | 管理台插件页配置 | 供标准客户端连接 |

## 配置文件与命令行

- [`configs/server.yaml`](configs/server.yaml)：监听、认证、管理台、存储、插件、日志；
- [`configs/client.yaml`](configs/client.yaml)：连接地址、认证密钥、重连、访问控制、路由。

```text
-c, --config  配置文件路径（YAML）；不传时使用内置默认值
```

客户端可用 `--server <地址>:9000` 临时覆盖服务端地址。

## 场景选择

- 多个用户用标准客户端接入 → 创建 VLESS / VMess / SS 用户；
- 只暴露一个内网 TCP 服务 → 用端口映射（如内网 SSH 映射到公网端口）；
- 让流量从指定网络的出口发出 → 创建用户并绑定对应客户端。

## 安全提示

示例配置仅用于本地验证（默认管理台账号、公开的初始密钥）。暴露到公网前至少完成：

- 修改管理台账号密码；
- 生成新密钥并按客户端 / 分组设置授权范围，删除初始密钥；
- 只开放实际需要的端口，限制管理台访问来源；
- 为用户设置合理的带宽与客户端访问范围；
- 生产环境优先启用 VLESS TLS，妥善保管证书与密钥。

## 并发实现

管理台与 pprof 的 HTTP 监听器各限制为 32 条连接。名额在接受连接前获取，关闭监听器会通过 context 解除等待，已交付的连接继续由 HTTP 服务完成收尾。

TCP 和 UDP 双向搬运由调用者执行下行，上行另起一个协程。纯 context 取消监听按需触发回调，退出时等待已启动的回调结束。下行复用调用者的协程身份，`routine_goroutines` 不再单独统计这些搬运路径的 `.down` 协程，流量统计保持不变。详见 [并发决策](docs/adr/0002-forwarding-goroutines.md)。

## 项目状态

vnray 仍在持续开发中，协议、配置和管理台接口可能变化。管理台配置修改不提供跨请求串行一致性，并发保存可能相互覆盖。欢迎通过 Issue 反馈。
