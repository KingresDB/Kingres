<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# Quickstart

This page takes you from nothing to a running KingresDB, first one node and then three. It uses the Debian package on Ubuntu 24.04 (amd64); on Debian 12 or 13 (since 0.4.0) use the file with `+deb12` or `+deb13` in its name, for example `kingres_<version>+pg18-<revision>+deb12_amd64.deb`, and the same commands. For a container, for the other PostgreSQL major, or for a build from source, see [install.md](install.md).

Download the package from the release page of your major ([kingres-0.5.6-pg18](https://github.com/KingresDB/Kingres/releases/tag/kingres-0.5.6-pg18) or [kingres-0.5.6-pg19](https://github.com/KingresDB/Kingres/releases/tag/kingres-0.5.6-pg19)) and check it with `sha256sum -c --ignore-missing` against its part of the signed sums first (`kingres-SHA256SUMS-pg18-deb`, `kingres-SHA256SUMS-pg19-rpm` and so on); [install.md](install.md#download-a-release) shows how.

Choose the major first: `kingres_<version>+pg18-<revision>_amd64.deb` (PostgreSQL 18) or `kingres_<version>+pg19-<revision>_amd64.deb` (PostgreSQL 19); on Debian add `+deb12` or `+deb13` before `_amd64` (`kingres_<version>+pg18-<revision>+deb12_amd64.deb`). Only one can be installed on a machine, and all servers of a cluster must use the same one.

## One node

1. Install the package. The service starts by itself.

   ```
   sudo apt install ./kingres_0.5.6+pg18-1_amd64.deb
   ```

2. Read the one-time setup token. The node is uninitialized and its console listens on `127.0.0.1:8091` only.

   ```
   sudo cat /var/lib/kingres/setup-token
   ```

3. Open `http://127.0.0.1:8091/` on the server (from another machine use `ssh -L 8091:127.0.0.1:8091 server`), enter the token, choose **Create cluster**, and give the cluster a name and an administrator account. KingresDB creates the database instance, the administrator role, the cluster certificate authority and the system database `kingres_system`, then starts the instance. The token file is removed.

   The same through the API:

   ```
   curl -s -X POST http://127.0.0.1:8091/api/v1/setup/init-cluster \
     -H "X-Setup-Token: $(sudo cat /var/lib/kingres/setup-token)" -H 'Content-Type: application/json' \
     -d '{"clusterName":"demo","admin":{"username":"root_admin","password":"a-long-password"},
          "dataPaths":{"dataDirectory":"/var/lib/kingres"},"memoryQuota":{"totalMegabytes":4096}}'
   curl -s http://127.0.0.1:8091/api/v1/setup/state     # wait until setupTask.state is done
   ```

4. Sign in to the console with the administrator account, and connect with SQL:

   ```
   kingres-psql -h 127.0.0.1 -p 5432 -U root_admin postgres
   ```

   Use TCP, as shown. The administrator logs in with a password; the Unix socket accepts the service user only.

5. Create a database from the console (**Databases**, then create). A database can have sharding on or off, a durability setting and a ledger mode; sharding can be turned on later, never off, and the number of hash buckets (1 to 4096, default 128) is fixed when the database is created.

6. In a database with sharding on, distribute a table (the database page of the console has a dialog for it, or use the API):

   ```
   PUT /api/v1/databases/shop/schemas/public/tables/users/distribution
   {"method":"hash","distributionColumn":"id"}
   ```

   A small table that every node should hold is distributed with `{"method":"reference"}`. On one node this still works, and the data waits for more servers: adding a server and rebalancing moves buckets to it ([operator-guide.md](operator-guide.md)).

A one-node cluster has no standby and no failover. Add servers to get them.

## Three nodes

A cluster is formed by joining servers to the first one. Install the same package on the three machines, then give each machine its own settings **before** the cluster is created or joined.

> **Every server needs its internal API, before you join anything.** Servers of one cluster talk to each other on a second port: `internal-listen` (environment `KINGRES_INTERNAL_LISTEN`), for example `0.0.0.0:8092`, **the REST port plus one**. It is off by default, and a server without it can neither be joined nor join another one. Set it on **every** server (the first one too) and restart before step 2. The container image does not set it: a custom Docker Compose file or `docker run` needs `KINGRES_INTERNAL_LISTEN=0.0.0.0:8092` (the provided `compose.yaml` has it), and the port must be reachable between the containers (it need not be published to the host).

1. On each machine, set these in `/etc/kingres/kingresd.json` (or as `KINGRES_*` variables in `/etc/kingres/kingresd.env`), using the machine's own name:

   | Setting | Value (example for `db2.example.com`) | Why |
   |---|---|---|
   | `server-host` | `db2.example.com` | The server's id. Its certificate names it, and the other servers connect to it. It must resolve from every other server |
   | `listen` | `0.0.0.0:8091` | The console and REST address (use TLS when it is routable: [install.md](install.md)) |
   | `internal-listen` | `0.0.0.0:8092` | The server-to-server API. It must be **the port above `listen`** |
   | `pg-listen` | `127.0.0.1,db2.example.com` | Where the instance listens; the other servers connect here |
   | `pg-port` | `5432` | The database port |

   Keep these ports, and the standby ports (6432 and up), outside the range of source ports of the kernel (`cat /proc/sys/net/ipv4/ip_local_port_range`, usually 32768-60999) or in `net.ipv4.ip_local_reserved_ports`; `kingresd` logs a warning at start for a port inside the range.

   Open the internal port (8092) and the database port (5432) between the three machines. The console port is for people and clients only. Restart the service after the change (`sudo systemctl restart kingres`).

2. Create the cluster on the first machine, as in the one-node steps.

3. Add the other two. There are two ways, both produce the same task:

   - **From the cluster** (the console's Servers page, or the API). Sign in on the first server as a `kingres_admin` user, with the setup token of the new machine:

     ```
     curl -s -X POST http://db1.example.com:8091/api/v1/servers -H "Authorization: Bearer $TOKEN" \
       -H 'Content-Type: application/json' \
       -d '{"address":"db2.example.com:8091","setupToken":"<token of db2>"}'
     ```

     The answer is a task (`server.add`); follow it with `GET /api/v1/tasks/{id}` or on the Tasks page. Get `$TOKEN` from `POST /api/v1/auth/login` with `"issueToken": true`. `POST /servers` refuses a first contact that is not pinned (400, `/expectedFingerprint` required). Pin the new server's certificate by sending its SHA-256 in the header `X-Kingres-Pin-Sha256` (or in `expectedFingerprint`), or set `"allowUnpinned": true` to trust whatever answers. The fingerprint is `internalFingerprint` of `GET /api/v1/setup/state` on the new server, and that field is shown only when the request carries the header `X-Setup-Token` with the setup token of that server.
   - **From the new server** (its own setup wizard: **Join cluster**), with its setup token, the address of a member and the administrator of the cluster.

4. Check the cluster on the Dashboard and the Servers page. Each server shows its shard group, its role and its health.

5. With three servers, the cluster can keep standbys and fail over ([operator-guide.md](operator-guide.md), "Failover and switchover"). A session belongs to the server that issued it: sign in on each server you use.

### Three nodes of a development cluster, in containers

If you only want to try it, the repository has a compose file with three nodes of one image. Build the image of one major and start it (needs Docker; see [install.md](install.md) for the image):

```
cd kingres/packaging/docker
./build-image.sh --rev kingres-18             # kingres:<version>-pg18
export KINGRES_IMAGE=kingres:<version>-pg18
docker compose up -d
./tokens.sh                                   # the setup token and the console URL of each node
```

The nodes are `kingres-1` to `kingres-3` with consoles on `127.0.0.1:8091`, `8092` and `8093`. Create the cluster on the first, then add the others as above (the addresses are `kingres-2:8091` and `kingres-3:8091`). The packaging README ([../../packaging/README.md](../../packaging/README.md), "Making the three nodes one cluster") has the details. The compose cluster is for development: its test does not exercise removing a server, failover or rebalance.

**Addresses.** A server is admitted by the other servers by name, certificate and address. If a container can come back with another address (Docker without fixed addresses) after a failover, either give each container a fixed address on its network, or set `KINGRES_PEER_ADDRESS_REFRESH=5s` on every node so the rules follow the names. Without one of them the returning server is rejected by the new primary and its standby stays down; see "A returning server with a new address" in [operator-guide.md](operator-guide.md), section 6.

### If joining or adding a server fails with "connection refused"

The symptom, before 0.3.1, was a task that failed at the step "Ask the cluster to add this server" with

```
the existing server could not be reached: peerclient: the server cannot be reached: 6ff0636dbf31:8092 dial tcp 172.21.0.2:8092: connect: connection refused (step: Ask the cluster to add this server)
```

The cause is nearly always that **nothing listens on the internal API port of the existing server** (it was started without `internal-listen` / `KINGRES_INTERNAL_LISTEN`, or with another port than the REST port plus one). From 0.3.1 the join looks at that port before it starts a task, and answers at once (503 `service_unavailable`; the same for adding a server from the cluster) with

```
The existing server could not be reached: nothing listens on 172.21.0.2:8092: the internal API of that server is off or on another port; set internal-listen (environment KINGRES_INTERNAL_LISTEN, for example 0.0.0.0:8092, the REST port plus one) on every server and restart it
```

What to do: set `KINGRES_INTERNAL_LISTEN=0.0.0.0:8092` (the REST port plus one) on the existing server **and** on the one that joins, restart both, and try again. If the answer says the address "did not answer in time", the port is closed on the way (a firewall, a security group, or a wrong address): open the internal port between the servers. A name that "cannot be resolved" must resolve from the server that makes the call. `kingresd` logs a warning when a join or an add is asked for on a server whose internal API is off.

