<div align="center">
  <h1>vnray</h1>
  <p>A V2Ray-based reverse proxy for NAT traversal and remote access.</p>
  <p>Expose the network access available to a client and centrally manage multiple egress clients.</p>
  <p>
    <a href="README.en.md"><strong>English</strong></a> ·
    <a href="README.md">简体中文</a>
  </p>
  <p>
    <a href="https://go.dev/"><img src="https://img.shields.io/github/go-mod/go-version/hhy50/vnray?style=flat-square" alt="Go version"></a>
  </p>
</div>

---

## What problem does it solve?

Many services run inside a home, office, or cloud private network:

- A home connection has no public IP, so a NAS, router, or development environment cannot be reached directly.
- Internal APIs, databases, or SSH services should not be exposed directly to the public Internet.
- Several machines can reach different networks, but users want one public entry point.
- The network only allows outbound connections, making inbound firewall or NAT rules inconvenient.

Typical private-network access solutions usually fall into two categories: **port mapping** and **network overlaying**.

- With port mapping, every client usually needs its own server-side port, and the setup is tightly coupled to the client configuration.
- With network overlaying, users and machines are placed into a virtual network, but the configuration and operational model can be complicated.

### The vnray approach

vnray takes a more focused approach: **one client exposes the network access available to that client**.

The server does not need to enter the private network. It only authenticates users, selects the target client, and forwards their traffic. The client then connects to the destination service from its own network and sends the response back through the tunnel.

Architecturally, this may look like installing a V2Ray server inside the client network and exposing it through a public port mapping. That is not how vnray works internally: the client maintains an outbound tunnel to vnray, and the public server routes user traffic through that tunnel.

## How it works

```text
┌────────┐        ┌──────────────┐        ┌──────────────┐        ┌──────────┐
│  User  │ ─────▶ │ Public server │ ◀───── │ Private client│ ─────▶ │ Target   │
└────────┘        │ Auth / route │  tunnel  │ Access network│        │ service  │
                  │ / management │        └──────────────┘        └──────────┘
                  └──────────────┘
```

| Component | Typical location | Main responsibility |
| --- | --- | --- |
| **Server** | A machine with a public entry point | Accepts user connections, maintains client sessions, routes requests according to bindings, and serves the admin console |
| **Client** | A private or target network | Connects to the server proactively and accesses services on the local machine or its surrounding network |
| **User client** | The user's device | Uses VLESS, VMess or Shadowsocks via the server, or vnuser for direct access |

## Core capabilities

- **Client-initiated tunnels** — The server does not need inbound access to the private network, which works well with NAT and outbound-only networks.
- **Multiple client egresses** — Connect several clients to one server and bind different users to different clients; `server:self` is reserved for local server egress.
- **VLESS / VMess / Shadowsocks access** — Connect with standard clients; mux and XUDP are supported.
- **Port mapping** — Expose a TCP service reachable by the client on a public port, with per-mapping upload/download traffic accounting.
- **Link encryption** — The tunnel between client and server defaults to ChaCha20-Poly1305 AEAD and can be turned off in the admin console.
- **User egress rules** — The server manages reject and direct lists. For P2P, the egress client enforces a snapshot.
- **Routing and host mapping** — Client-side direct rules and domain-to-IP mappings, pushed hot from the admin console.
- **Bandwidth controls** — Limit upload/download bandwidth per user.
- **Admin console** — Manage users, plugins, keys, and port mappings online, with live logs and user/host monitoring in English and Chinese. Monitoring offers a list, per-user charts and expanded dialogs, with configurable sampling and history retention.
- **Persistent storage** — SQLite (default) or MySQL.

## Quick start

Download `vnserver` (server) and `vnclient` (client) for your platform from the [Releases](https://github.com/hhy50/vnray/releases) page, and grab the example configuration from the repository's [`configs/`](configs/) directory.

### 1. Start the server

The example [`configs/server.yaml`](configs/server.yaml) uses: `9000` for client tunnels, `8080` for the admin console (credentials `admin/admin`), and `bindings.db` as the SQLite database.

```bash
./vnserver -c configs/server.yaml
```

On first startup the database is initialized automatically and a bootstrap key `2nC7NBBcutpkJg0cPkyQgkzXqtWrri/JB4QyXI5N258=` with scope `default:*` is inserted (matching the example client configuration). Regenerate keys in the admin console for production use.

### 2. Start the client

On a machine that can reach the target service, edit [`configs/client.yaml`](configs/client.yaml) and start:

```yaml
server:
  addr: <public-server-address>:9000
  auth_key: 2nC7NBBcutpkJg0cPkyQgkzXqtWrri/JB4QyXI5N258=
group: default        # group; omitted means default
name: desktop-01      # instance name; omitted generates <hostname>-<IPv4>
```

```bash
./vnclient -c configs/client.yaml
```

The client maintains a long-lived connection and reconnects automatically after a disconnection.

### 3. Open the admin console and create a user

Open `http://<server-address>:8080`:

1. Confirm the client is online under **Clients**.
2. Enable the inbound protocol and set its listening port under **Plugins**.
3. Create a user under **Users**, pick the protocol and egress client, then copy the connection info into your V2Ray / Shadowsocks client.
4. To expose a TCP service in the client's network, create a mapping under **Port Mappings**.

For OpenWrt, [`openwrt/`](openwrt/README.md) provides a client package with a LuCI settings page, startup management, and multi-architecture packaging.

### 4. Optional P2P access

`vnuser` runs a loopback SOCKS5 CONNECT proxy. Both standalone and embedded servers use go-libp2p DCUtR. The server authenticates both peers over encrypted control connections, pairs their ephemeral Peer IDs and authorizes a Circuit Relay v2 reservation. The circuit carries only DCUtR negotiation. Data streams require direct QUIC or TCP. The session fails if no direct path becomes available within six seconds. Each local connection gets a separate yamux stream with end-to-end encryption.

Upgrade `vnserver`, `vnclient` and `vnuser` together. The old UDP hole punching protocol is no longer supported.

1. Set `p2p_listen: 0.0.0.0:9000` under `server` in [server.yaml](configs/server.yaml), restart the server and allow that UDP port. Keep client tunnel encryption enabled.
2. Enable the `vnray-user` plugin on a TCP port such as 9001. Create a `vn-v1` user bound to an online client. Generate a separate random key for each user.
3. Build with `go build -o vnuser ./cmd/user` or use the packaged program. Replace the server address below with the user inbound address.

```bash
read -rs -p 'vn-v1 user key> ' VNRAY_USER_KEY
export VNRAY_USER_KEY
./vnuser --server 127.0.0.1:9001 --listen 127.0.0.1:1080
```

Once connected, point applications at SOCKS5 on `127.0.0.1:1080` and enable proxy DNS. You can also copy [configs/user.yaml](configs/user.yaml), fill in `key` or keep the environment variable, and run:

```bash
./vnuser --config configs/user.yaml
```

`--listen` accepts loopback IPs only. `--server`, `--listen` and `--key` override the config file. The key can be stored in the config file's `key` field or read from `VNRAY_USER_KEY` when omitted. Command-line arguments may be visible in process listings. `vnuser` retries every five seconds if setup fails or the session drops.

Both peers must be able to reach the standalone server's UDP/QUIC port over IPv4. Preserve the port number when mapping that port. Peers learn each other's network addresses and can try private addresses when the server observes the same source IP for both. Control connections stay open and relevant policy or binding changes revoke the session. The server cannot meter direct bytes. User rate limits, client concurrency limits and `server:self` preclude P2P sessions.

#### STUN and direct connections

Both peers query `stun.miwifi.com:3478`, `stun.cloudflare.com:3478` and `stun.l.google.com:19302` in parallel on the QUIC listener's IPv4 UDP port. The servers see the public IP and port of each request. Public queries are skipped by default for loopback relays. Set `VNRAY_STUN_SERVERS` on each peer to a comma-separated list of up to six `host:port` entries or `off` to disable STUN.

The two-second discovery window overlaps registration. Each of the three DCUtR attempts reads fresh candidates. A STUN outage leaves the relay observation, public IPv6 and eligible LAN candidates available. Session logs show the path (`udp` for QUIC or `tcp` for direct TCP) and the number of unique STUN mappings.

## Ports and protocols

| Purpose | Default / configuration | Description |
| --- | --- | --- |
| Client tunnel | `9000`, `server.listen` | The port clients connect to proactively; it does not carry user protocol traffic |
| vnray-user inbound | Set in the plugin page, e.g. `9001` | Separate port for `vn-v1` users; disabled until configured |
| DCUtR coordination | `server.p2p_listen`, off by default | UDP/QUIC for registration and Circuit Relay v2 negotiation |
| Admin console | `8080`, `admin.listen` | Manage clients, users, plugins, and port mappings |
| VMess / VLESS / SS inbound | Configured in the admin console | For standard client connections |

## Configuration files

- [`configs/server.yaml`](configs/server.yaml): listener, authentication, admin console, storage, plugin, and logging settings.
- [`configs/client.yaml`](configs/client.yaml): server address, authentication key, reconnect policy, access controls, and routing.

```text
-c, --config  YAML configuration file; use built-in defaults when omitted
```

The client also supports temporarily overriding the server address with `--server <address>:9000`.

## Port mapping or protocol access?

- **Multiple users connecting with standard proxy clients**: create VLESS, VMess, or Shadowsocks users in the admin console.
- **Only one internal TCP service to expose**: use port mapping, for example to expose internal SSH on a public port.
- **Traffic must leave through a specific network**: bind the user to the corresponding client.

## Security

The example configuration is intended for local verification and contains public default admin credentials and a public bootstrap key. Before exposing the service to the public Internet:

- Change the admin username and password.
- Generate new client keys with per-client or per-group scopes and remove the bootstrap key.
- Open only the ports you actually need and restrict access to the admin console.
- Set reasonable bandwidth and client access limits for each user.
- For production use, prefer VLESS with TLS and protect certificates and private keys carefully.

## Project status

vnray is under active development. Protocols, configuration, and admin console APIs may change. Admin configuration changes are not serialized across requests; concurrent saves may overwrite one another. Issues and improvement suggestions are welcome.
