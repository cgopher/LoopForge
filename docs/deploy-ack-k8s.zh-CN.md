# LoopForge 阿里云 ACK 部署手册（运维版）

本文面向负责在阿里云上落地 LoopForge 的运维人员。按顺序执行即可完成部署；
需要改的地方只有 `<尖括号>` 里的占位符。

配套文件：

- `deploy/ack/*.yaml` —— ACK 侧清单，可直接 `kubectl apply`
- `deploy/ack/runner/` —— ECS 执行机上的 Runner，安装脚本 + systemd 单元 + 配置模板

---

## 1. 这套方案长什么样

```
        用户浏览器
            │  https://loopforge.example.com
            ▼
   公网 SLB / CLB ──► Ingress(Nginx) ──► Service ──► [ACK 集群] LoopForge 平台 Pod
                                                          │  只做 Web/API/调度
                                                          │
                                     ┌────────────────────┼────────────────────┐
                                     ▼                    ▼                    ▼
                                RDS MySQL 8.0/8.4    内网 CLB(入口)         ACR(镜像)
                                                          ▲
                                                          │ 出站 HTTPS + WSS
                                                          │（平台从不主动连它）
                                            ┌─────────────┴──────────────┐
                                            │  ECS 执行机（同 VPC）        │
                                            │  agentflow-runner           │
                                            │    └─► Docker 沙箱容器       │
                                            │         （LOOP / 对话工作区） │
                                            └────────────────────────────┘
```

**职责划分是这套方案的核心：ACK 只跑平台，沙箱跑在 ECS 上。**

### 为什么不能在 ACK 里直接跑沙箱

LoopForge 的沙箱实现是"平台进程调用 `docker` 命令行起容器"。Compose 部署
之所以能跑，是因为把宿主机的 `/var/run/docker.sock` 挂进了平台容器。

- ACK 节点的容器运行时是 containerd，节点上**没有** `docker.sock`，
  挂 `containerd.sock` 也不认。
- 代码里只有 `docker` 和 `native` 两种执行驱动，没有 Kubernetes 驱动。
- `native`（bwrap）需要 user/pid namespace 特权，非特权 Pod 做不到，
  官方镜像里也没有 bwrap。

所以：**不要试图在 ACK 里挂 socket 或开特权 Pod 来跑沙箱**，
把执行位置挪到 ECS 是唯一不需要特权、不需要改代码、也不会随 Pod 重启丢工作区的做法。

### 需要向业务方说明的一点

ECS 上的 Runner 会执行用户提交的代码和 AI 生成的命令，且能访问宿主 Docker。
它的权限等价于那台机器的 root。因此：

- **只把账号发给可信的人**；
- ECS 安全组不要开放任何入站端口（Runner 只出站）；
- 平台不要暴露到不可信网络。

---

## 2. 资源准备清单

| 资源 | 规格建议 | 关键要求 |
|---|---|---|
| **ACK 集群** | 节点池 2×4C8G 起 | 与 ECS 执行机**同一个 VPC** |
| **ACK 节点运行时** | containerd | 不需要 Docker，不需要特权 |
| **ECS 执行机** | 4C8G / 系统盘 40G + 数据盘 200G ESSD | 同 VPC；**必须装 Docker 24+**；能出公网 |
| **RDS MySQL** | 8.0 / 8.4，2C4G 起 | utf8mb4；账号需建表/改表权限 |
| **ACR** | 个人版或企业版 | 与集群同地域；集群和 ECS 都能拉到镜像 |
| **内网 CLB** | 指向 Ingress | 给 ECS Runner 用，**沙箱容器也要能访问** |
| **公网入口** | SLB / CLB + 域名 + 证书 | 给用户浏览器用；支持长连接 |
| **NAT 网关 / EIP** | 平台和 ECS 各一个 | 拉公网镜像、调模型 API、git clone |
| **数据盘（PVC）** | 云盘 ESSD 100G | 单副本用 RWO；多副本要 NAS(RWX) |

镜像版本：本手册以 `0.4.3` 为例，请与 `compose.yaml` 中 pin 的版本保持一致。

---

## 3. 网络设计

### 3.1 流量矩阵

| 源 | 目的 | 端口 | 说明 |
|---|---|---|---|
| 用户浏览器 | 公网 SLB → Ingress | 443 | 平台 Web/API，含 SSE/WebSocket 长连接 |
| **ECS Runner** | **内网 CLB** | 80/443 | 仅此一条：Runner 出站注册 + 长轮询 + WSS 控制通道 |
| ECS 上的沙箱容器 | 内网 CLB | 80/443 | MCP 网关、工具回调、浏览器面板 |
| 平台 Pod | RDS | 3306 | RDS 白名单要放行集群节点/交换机网段 |
| 平台 Pod / ECS | ACR | 443 | 拉镜像（用 VPC 内网域名可走内网） |
| 平台 Pod / ECS | 公网 | 443 | 拉公共镜像、模型 API、git clone、CLI 安装 |

### 3.2 三条硬规则

1. **平台从不主动连接 ECS。** Runner 只发起出站连接（HTTPS + 一条 WSS），
   所以 ECS 的入站规则**不需要为 LoopForge 开任何端口**。
2. **ECS 必须与 ACK 同 VPC。** 只"同地域"不够：不同 VPC 默认不通，
   要么用 CEN/对等连接打通，要么只能走公网。
3. **Runner 的 `-server` 地址，必须能从这台 ECS 上启动的沙箱容器里访问到。**
   沙箱里的 MCP 网关与工具回调用的就是这个地址。因此**不要**填 `127.0.0.1`，
   **也不要**填集群内 DNS（`*.svc.cluster.local`，ECS 解析不了）。

### 3.3 出公网的部分（同地域不解决）

ECS 执行机即使和集群同 VPC，通常仍需要 NAT 网关或 EIP，用于：

- 拉取沙箱镜像（若 ACR 配置了同地域 VPC 内网访问，可免）；
- 调用模型 API（走公网 API 时）；
- `git clone` 用户仓库、安装 CLI 与依赖包。

平台 Pod 同理需要出网拉镜像（用 ACR 内网可免）和访问外部服务。

---

## 4. 准备镜像（ACR）

在能同时访问公网和 ACR 的机器上执行：

```bash
docker pull ghcr.io/tencent/loopforge:0.4.3
docker tag  ghcr.io/tencent/loopforge:0.4.3 \
            registry.cn-hangzhou.aliyuncs.com/<ACR命名空间>/loopforge:0.4.3
docker login registry.cn-hangzhou.aliyuncs.com
docker push registry.cn-hangzhou.aliyuncs.com/<ACR命名空间>/loopforge:0.4.3
```

（也可用 ACR 的镜像同步/规则直接从 ghcr 拉取转推。）

**同一个镜像既是平台镜像，也是沙箱镜像**，所以 ACK 和 ECS 都要能拉到它。

较新的发布版平台镜像自带浏览器包。先确认标签，再决定 ECS 上 `AGENTFLOW_BROWSER_IMAGE` 怎么配：

```bash
docker image inspect registry.cn-hangzhou.aliyuncs.com/<ACR命名空间>/loopforge:0.4.3 \
  --format '{{ index .Config.Labels "io.loopforge.browser" }}'
# 输出 bundled-v1 表示可以直接作为浏览器镜像复用；
# 为空则该版本镜像不含浏览器包，ECS 上把 AGENTFLOW_BROWSER_IMAGE 留空，
# 首次打开浏览器时 Runner 会自行构建（较慢，注意面板等待时间）。
```

ACK 侧拉取凭据：

```bash
kubectl -n loopforge create secret docker-registry acr-pull-secret \
  --docker-server=registry.cn-hangzhou.aliyuncs.com \
  --docker-username='<ACR账号>' \
  --docker-password='<ACR密码>'
```

集群若已配置 ACR 免密插件，可跳过，并删掉清单里的 `imagePullSecrets`。

---

## 5. 准备数据库（RDS）

```sql
CREATE DATABASE loopforge CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;
CREATE USER 'loopforge'@'%' IDENTIFIED BY '<强口令>';
GRANT ALL PRIVILEGES ON loopforge.* TO 'loopforge'@'%';
FLUSH PRIVILEGES;
```

要点：

- **必须给 DDL 权限**（建表、改表、建索引）。平台首次启动会自己创建缺失的表/列/索引，
  但**不做数据迁移、不做 seed**。
- **RDS 白名单**要放行集群节点所在交换机网段（Terway 模式下 Pod 直接用交换机 IP，
  放行整个 vSwitch 网段最稳妥）。
- **RDS 与集群同地域**，走内网地址（`rm-xxxx.mysql.rds.aliyuncs.com`）。
- 备份策略与下述加密密钥一起保管，见第 12.2 节。

---

## 6. 部署平台（ACK）

### 6.1 修改清单中的占位符

```bash
cd deploy/ack
grep -rn '<' *.yaml runner/*     # 列出所有待替换的占位符
```

需要替换的：

| 文件 | 占位符 | 说明 |
|---|---|---|
| `15-configmap.yaml` | `loopforge.example.com` | 用户访问的正式域名 |
| `15-configmap.yaml` | `loopforge-internal.example.com` | 内网 CLB 地址（沙箱可达） |
| `20-pvc.yaml` | `alicloud-disk-essd` | 按 `kubectl get sc` 实际值改 |
| `30-platform.yaml` | 镜像地址 | ACR 地址与版本 |
| `40-ingress.yaml` | 域名、TLS Secret 名 | 证书自行准备 |
| `runner/install.sh` 执行时的参数 | 见第 10 节 | 不在清单里 |

### 6.2 创建 Secret

不要用 `10-secret.example.yaml` 提交到 Git。用命令行创建：

```bash
kubectl -n loopforge create secret generic loopforge-secrets \
  --from-literal=AGENTFLOW_MYSQL_HOST='rm-xxxx.mysql.rds.aliyuncs.com' \
  --from-literal=AGENTFLOW_MYSQL_PORT='3306' \
  --from-literal=AGENTFLOW_MYSQL_USER='loopforge' \
  --from-literal=AGENTFLOW_MYSQL_PASSWORD='<数据库口令>' \
  --from-literal=AGENTFLOW_MYSQL_DATABASE='loopforge' \
  --from-literal=AGENTFLOW_SESSION_SECRET="$(openssl rand -hex 32)" \
  --from-literal=AGENTFLOW_PROJECT_CREDENTIAL_KEY="$(openssl rand -base64 32)" \
  --from-literal=AGENTFLOW_CREDENTIAL_KEYS="k$(date +%Y%m):$(openssl rand -base64 32)" \
  --from-literal=AGENTFLOW_RUNNER_BOOTSTRAP_TOKEN="$(openssl rand -hex 24)"
```

把 `AGENTFLOW_RUNNER_BOOTSTRAP_TOKEN` 的值记下来，第 10 节 ECS 注册要用。

> **密钥格式不能改**：`AGENTFLOW_PROJECT_CREDENTIAL_KEY` 必须是 base64 的正好 32 字节
> （`openssl rand -base64 32`）；写成 `-hex 32` 会解出 48 字节，仓库凭证全部报错。
> `AGENTFLOW_CREDENTIAL_KEYS` 必须是 `<kid>:<base64 32 字节>`（如 `k202612:...`），
> 逗号分隔多项、第一项是写入密钥；写成裸 hex 会让平台 Pod 启动即 Fatal
> （`entry 1 must be kid:base64key`），表现是 `CrashLoopBackOff`。

> `AGENTFLOW_PROJECT_CREDENTIAL_KEY` 与 `AGENTFLOW_CREDENTIAL_KEYS` 一旦启用就不能更换，
> 换了已保存的仓库凭证和机器人密钥都解不开，必须和数据库备份一起保管。

### 6.3 依次应用

```bash
kubectl apply -f deploy/ack/00-namespace.yaml
kubectl apply -f deploy/ack/20-pvc.yaml
kubectl apply -f deploy/ack/15-configmap.yaml
# Secret 用 6.2 节的命令创建；10-secret.example.yaml 只是模板，不要直接 apply
kubectl apply -f deploy/ack/30-platform.yaml
kubectl apply -f deploy/ack/40-ingress.yaml
```

> 前置条件：第 4 节的 `acr-pull-secret` 已创建；第 6.2 节的 `loopforge-secrets` 已创建。

等待就绪：

```bash
kubectl -n loopforge rollout status deploy/loopforge-platform --timeout=300s
kubectl -n loopforge logs deploy/loopforge-platform --tail=50
```

日志里应能看到 `engine instance=... role=all execute_runs=false`，
以及 MySQL 连接成功。`execute_runs=false` 表示平台自己不执行节点——这是预期的。

---

## 7. 初始化数据库（建表之后的一次性 SQL）

平台 Pod 第一次启动会通过 AutoMigrate 创建基础表。**表建好之后**，
还要执行两步 GORM 建不出来的 SQL：观测字段（生成列）+ 内置模板 seed。

> 顺序不能颠倒：这些语句依赖基础表已存在。

在能访问 RDS 的机器上执行（下面是走 `kubectl run` 临时 Pod 的方式，无需本地装 mysql）：

```bash
# 1) 观测生成列：run_telemetry.adapter、run_logs.level
cat migrations/001_run_obs_generated_columns.sql | \
kubectl -n loopforge run lf-dbinit --rm -i --restart=Never --image=mysql:8.4 \
  --env=MYSQL_PWD='<数据库口令>' --command -- \
  sh -c 'mysql -h rm-xxxx.mysql.rds.aliyuncs.com -u loopforge loopforge'

# 2) 内置目录 seed + 各版本内置模板更新（可重复执行，只改仍等于默认值的行）
cat migrations/seed/*.sql \
    migrations/033_generic_sop_mr_node.sql \
    migrations/038_generic_sop_host_credentials.sql \
    migrations/043_loop_terminology.sql | \
kubectl -n loopforge run lf-dbseed --rm -i --restart=Never --image=mysql:8.4 \
  --env=MYSQL_PWD='<数据库口令>' --command -- \
  sh -c 'mysql -h rm-xxxx.mysql.rds.aliyuncs.com -u loopforge loopforge'

kubectl -n loopforge rollout restart deploy/loopforge-platform
```

> `--env=KEY=value` 以逗号分隔解析，数据库口令若含逗号请改用本地 mysql 客户端执行同一段 SQL。

> 首次部署只需以上两步。**升级**时是否需要额外手动迁移，看对应版本的发布说明；
> 从很老的版本升级上来时通常还要执行 `migrations/042_run_artifacts_content_mediumtext.sql`。

---

## 8. 创建第一个管理员

当前清单开启自助注册（`AGENTFLOW_ALLOW_SIGNUP: "true"`），所以**浏览器注册页的第一个账号会自动成为平台管理员**，
之后任何人都能自行注册。为避免把初始化页面暴露到公网，推荐先按下面用镜像自带的账号命令创建管理员，
再对外放开入口：

```bash
printf '%s\n' '<强口令>' | kubectl -n loopforge exec -i deploy/loopforge-platform -- \
  /app/bin/loopforge-account -user admin -admin
```

说明：

- 密码从标准输入读取；`-admin` 授予平台管理权限，创建其他普通账号时去掉它；
- 重复执行同一命令 = 重置该账号密码；
- 要关闭自助注册，把 ConfigMap 里的 `AGENTFLOW_ALLOW_SIGNUP` 改成 `"false"`：
  首个账号仍可用初始化页创建，之后只能用管理员账号或 `loopforge-account` 命令创建；
- 要防止别人抢先注册出管理员账号，可在 ConfigMap 里加 `AGENTFLOW_PLATFORM_ADMINS: "admin"`：
  这样不会再出现浏览器初始化页，且 `admin` 只能由运维用命令创建（该名字在浏览器注册被拒）。
  要连自助注册一起关掉，同时把 `AGENTFLOW_ALLOW_SIGNUP` 设为 `"false"`。

登录 `https://loopforge.example.com` 验证：能用 admin 登录，能看到项目列表。

---

## 9. 接入模型与 Git 凭据

平台不内置任何模型密钥，需要在使用界面里配置：

1. **个人设置 → 执行器凭据**：为每个要用的 CLI（Codex / Claude Code / CodeBuddy / DeepSeek 等）
   填 API Key。凭据加密存库，可以按用户隔离。
2. **Git 凭据**：为每个代码托管站点配置 SSH 或 HTTPS 凭据，否则沙箱拉不到仓库。
3. **平台共享 CodeBuddy Key（可选）**：平台管理员可配一把共享 Key，
   没有个人 Key 的成员按受限模型列表使用。
4. 如需 GitHub/GitLab 登录、企业 IM 机器人、知识库连接器等，按平台文档另行配置。

---

## 10. 部署 ECS 执行机（Runner）

这是真正跑沙箱的机器。**第一步先装 Docker 并启动**（ACK 节点不需要，但这台需要）。

### 10.1 准备

```bash
# 数据盘挂到 /data（示例：/dev/vdb，请按实际设备名）
mkfs.ext4 /dev/vdb
mkdir -p /data && echo "/dev/vdb /data ext4 defaults,noatime 0 2" >> /etc/fstab
mount -a

# 安装 Docker
yum install -y docker   # 或 dnf/apt，按镜像发行版
systemctl enable --now docker
docker info >/dev/null && echo "docker ok"
```

### 10.2 预拉镜像（避免首次使用现场构建，等待超时）

```bash
docker pull registry-vpc.cn-hangzhou.aliyuncs.com/<ACR命名空间>/loopforge:0.4.3
```

> 建议用 ACR 的 **VPC 内网地址**（`registry-vpc.*`），走内网、免流量费、
> 且不受 NAT 带宽影响。

### 10.3 安装 Runner

把 `deploy/ack/runner/` 目录拷到 ECS 上，然后：

```bash
cd <拷贝目录>/runner

SERVER_URL='http://loopforge-internal.example.com' \
BOOTSTRAP_TOKEN='<与平台 Secret 中 AGENTFLOW_RUNNER_BOOTSTRAP_TOKEN 相同>' \
ISOLATED_IMAGE='registry-vpc.cn-hangzhou.aliyuncs.com/<ACR命名空间>/loopforge:0.4.3' \
BROWSER_IMAGE='registry-vpc.cn-hangzhou.aliyuncs.com/<ACR命名空间>/loopforge:0.4.3' \
RUNNER_NAME='sandbox-ecs-1' \
bash install.sh
```

脚本会：检查 Docker → 从平台下载 Runner 二进制 → 写 `/etc/loopforge/runner.env`
（不覆盖已有文件）→ 安装并启动 systemd 服务。多台 ECS 用同样的参数、
只改 `RUNNER_NAME` 即可水平扩容。

关键约束（脚本已写入配置，这里解释原因）：

| 项 | 值 | 为什么 |
|---|---|---|
| `-labels` | `cloud` | **必须与平台 `AGENTFLOW_CLOUD_RUNNER_LABEL` 完全一致**，否则不进云端池 |
| `AGENTFLOW_SERVER_URL` | 内网 CLB | 必须沙箱容器也能访问 |
| `AGENTFLOW_RUNNER_BOOTSTRAP_TOKEN` | 平台令牌 | 用平台令牌注册的机器属于平台（OwnerUserID=0），才能进云端池；个人令牌注册的机器只服务其所有者 |
| `AGENTFLOW_ISOLATED_IMAGE` | ACR 镜像 | 必须与平台版本一致 |
| `AGENTFLOW_BROWSER_IMAGE` | 同上 | 不配则首次开浏览器现场构建，面板等 4 分钟容易超时 |

### 10.4 确认在线

```bash
systemctl status agentflow-runner
journalctl -u agentflow-runner -n 30 --no-pager
```

然后到平台 **设置 → 执行机器**，确认 `sandbox-ecs-1` 显示在线。

---

## 11. 验收清单

按顺序过一遍，全绿即可交付。

| # | 检查项 | 方法 | 期望 |
|---|---|---|---|
| 1 | 平台就绪 | `kubectl -n loopforge get pod` | `Running`，无重启 |
| 2 | 健康检查 | `curl -s https://<域名>/api/health` | 200 |
| 3 | 无 Docker 依赖 | 检查 Pod 未挂任何 socket | 清单里本来就没有 |
| 4 | 管理员可登录 | 浏览器登录 | 正常，能看到项目 |
| 5 | 自助注册状态 | `curl -s https://<域名>/api/auth/setup` | 当前清单为 `signupEnabled:true`（允许注册） |
| 6 | Runner 在线 | 设置 → 执行机器 | 显示 online |
| 7 | **沙箱能起来** | 新建一个对话工作区并打开 | 面板正常，无"执行机器不可用" |
| 8 | 沙箱确实在 ECS 上 | ECS 上 `docker ps` | 出现 `agentflow-run-*` 容器 |
| 9 | 输入输出可用 | 在工作区里让 AI 执行一条命令 | 有输出，文件可读写 |
| 10 | 浏览器可用 | 打开 Agent 浏览器面板 | 正常出画面（不超时） |
| 11 | 长连接正常 | 观察流式输出 | 不中断、不转圈 |
| 12 | 数据持久 | 删掉平台 Pod 等它重建 | 登录态与项目仍在 |

---

## 12. 日常运维

### 12.1 升级

```bash
# 1) 平台：换镜像（先确认新版本的发布说明里有没有要手动执行的迁移）
kubectl -n loopforge set image deploy/loopforge-platform \
  platform=registry-vpc.cn-hangzhou.aliyuncs.com/<ACR命名空间>/loopforge:0.4.4
kubectl -n loopforge rollout status deploy/loopforge-platform

# 2) 需要时执行该版本要求的手动迁移（见发布说明），或重复第 7 节的 seed 步骤

# 3) ECS Runner：更新镜像并重启
docker pull registry-vpc.cn-hangzhou.aliyuncs.com/<ACR命名空间>/loopforge:0.4.4
sed -i 's#/loopforge:0.4.3#/loopforge:0.4.4#g' /etc/loopforge/runner.env
systemctl restart agentflow-runner
```

镜像版本必须与 `compose.yaml` 中 pin 的版本一致；Runner 与平台的版本尽量一起升。
平台自身具备自动更新 Runner 二进制的机制，但**沙箱镜像**仍需按上面手动更新。

### 12.2 备份

| 对象 | 方式 | 频率 | 备注 |
|---|---|---|---|
| RDS | 自动备份 + 定期逻辑备份 | 每日 | 含业务数据 |
| `AGENTFLOW_PROJECT_CREDENTIAL_KEY`、`AGENTFLOW_CREDENTIAL_KEYS`、`AGENTFLOW_SESSION_SECRET` | 与备份一起进密钥库 | 变更即更新 | **丢了凭证解不开** |
| PVC（云盘） | 云盘快照 | 每周 | 主要是助手会话与澄清会话 |
| ECS `/data/loopforge/workspaces` | 可不备 | — | 工作区可从仓库重建，但运行中的产物会丢 |

### 12.3 扩容与高可用

- **执行能力**：直接加 ECS，用同样的脚本安装，`RUNNER_NAME` 唯一即可。
  每个沙箱按 2 vCPU / 4 GiB 估算，据此设 `AGENTFLOW_RUNNER_CONCURRENCY`。
- **平台副本**：起步单副本足够（重启约 30 秒）。
  要上多副本需要同时满足：
  1. PVC 换成 **ReadWriteMany**（阿里云 NAS），因为助手会话目录要被所有副本共享；
  2. Deployment 改 StatefulSet（或保证每个 Pod 的 `hostname` 唯一），
     `spec.hostname` 不能多个副本共用；
  3. 多副本共享同一个 `AGENTFLOW_SESSION_SECRET`；
  4. 后台任务（机器人、定时同步）在多副本下的行为需先验证再放量。

  另外**共用同一数据库的多个实例不得复用同一 hostname**，否则会互相认领工作区绑定。

### 12.4 日志

```bash
kubectl -n loopforge logs -f deploy/loopforge-platform
journalctl -u agentflow-runner -f          # ECS 上
docker ps --filter name=agentflow-run-     # 沙箱容器
```

---

## 13. 故障排查

| 现象 | 常见原因 | 处理 |
|---|---|---|
| 平台 Pod `CrashLoopBackOff`，日志连不上数据库 | RDS 白名单或账号权限 | 放行集群 vSwitch 网段；确认 `GRANT ALL ON loopforge.*` |
| 启动报建表失败 | 账号缺 DDL 权限 | 补 `CREATE/ALTER/INDEX` 权限 |
| 对话提示"执行机器不可用"，不执行 | 没有在线池 Runner | 看 ECS `systemctl status`；核对 `-labels` 与平台 `AGENTFLOW_CLOUD_RUNNER_LABEL`、bootstrap token |
| 平台日志出现 `cloud runs skip them (set AGENTFLOW_PLATFORM_MCP_URL)` | 沙箱可达地址没配 | 配内网 CLB 地址 |
| 打开工作区报 `read-only file system` | `/data` 未挂载或目录不可写 | 检查 PVC 与 `AGENTFLOW_ASSISTANT_SESSION_DIR` |
| 页面转圈、流式输出中断 | Ingress 缓冲或超时太短 | 保留 `40-ingress.yaml` 的 `proxy-buffering: off` 与 3600s 超时 |
| Agent 浏览器卡在"正在启动" | 首次现场构建浏览器镜像 | ECS 预置 `AGENTFLOW_BROWSER_IMAGE` |
| Runner 注册 401 | token 不对，或用了个人令牌 | 用平台 bootstrap token，两端一致 |
| 镜像拉取失败 | ACR 地址/免密/网络 | 用 `registry-vpc.*` 内网地址；配 `imagePullSecret` 或免密插件 |
| 工作区被判离线、重新拉代码 | Pod `hostname` 变了 | 保持 `spec.hostname` 稳定（本清单已固定） |
| 跨可用区访问慢、流量费高 | ECS 与 ACK 不同可用区 | 尽量放同一可用区 |
| 沙箱里访问不到平台 | `-server` 用了 127.0.0.1 或集群内 DNS | 改成内网 CLB 地址 |

---

## 14. 安全基线

- 沙箱内可执行任意代码，**账号只发给可信用户**，平台不暴露到不可信网络。
- 首次建管理员之前，不要对公网开放入口（用内网地址或白名单临时限制）。
- `AGENTFLOW_RUNNER_BOOTSTRAP_TOKEN` 是云端池的钥匙，泄露等于别人能把机器接进你的池。
- 本手册默认 `AGENTFLOW_ALLOW_SIGNUP=true`（允许浏览器自助注册）。开放注册意味着任何能访问入口的人
  都能创建账号，所以务必先创建管理员并限制入口范围；不需要开放时改成 `false`。
  要防止别人抢先注册出管理员账号，配 `AGENTFLOW_PLATFORM_ADMINS`（并配合 `ALLOW_SIGNUP=false` 关闭注册）。
- 本方案**不挂 Docker socket、不用特权 Pod**，这是它比"ACK 内 DinD"更安全的地方。
  如果未来有人为了图省事去挂 socket，等于把节点 root 交给了平台容器。
- Secret 建议启用 ACK 的 KMS 加密；数据库口令与加密密钥不要写进 Git。

---

## 15. 附：变量速查

### 平台（ACK ConfigMap / Secret）

| 变量 | 值 | 作用 |
|---|---|---|
| `AGENTFLOW_EXECUTE_RUNS` | `false` | 平台自己不执行节点 |
| `AGENTFLOW_CLOUD_RUNNER_LABEL` | `cloud` | 云端池标签 |
| `AGENTFLOW_CLOUD_RUNNER_PROJECTS` | `*` | 所有项目走池 |
| `AGENTFLOW_LOCAL_EXECUTION` | `false` | 池内项目一律不在平台主机执行 |
| `AGENTFLOW_PLATFORM_MCP_URL` | 内网 CLB | 沙箱可达的平台地址 |
| `AGENTFLOW_ALLOW_SIGNUP` | `true` | 允许浏览器自助注册；`false` 关闭（首个账号仍可用初始化页） |
| `AGENTFLOW_ASSISTANT_SESSION_DIR` | `/data/assistant` | 必须可写 |
| `AGENTFLOW_CLARIFY_SESSION_DIR` | `/data/clarify` | 必须可写 |
| `AGENTFLOW_RUNNER_BOOTSTRAP_TOKEN` | 随机 | ECS 注册用 |
| `AGENTFLOW_SESSION_SECRET` | `openssl rand -hex 32` | 会话签名 |
| `AGENTFLOW_PROJECT_CREDENTIAL_KEY` | `openssl rand -base64 32` | 仓库凭证加密（base64 32 字节） |
| `AGENTFLOW_CREDENTIAL_KEYS` | `k<YYYYMM>:<openssl rand -base64 32>` | 机器人密钥环 |

### ECS Runner（`/etc/loopforge/runner.env`）

| 变量 | 值 | 作用 |
|---|---|---|
| `AGENTFLOW_SERVER_URL` | 内网 CLB | 控制面地址，沙箱也要能访问 |
| `AGENTFLOW_RUNNER_BOOTSTRAP_TOKEN` | 与平台一致 | 注册为平台（云端池）机器 |
| `AGENTFLOW_RUNNER_NAME` | 唯一名 | 面板显示名 |
| `AGENTFLOW_RUNNER_CONCURRENCY` | `4` | 并发沙箱数 |
| `AGENTFLOW_ISOLATED_IMAGE` | ACR 镜像 | 沙箱镜像 |
| `AGENTFLOW_BROWSER_IMAGE` | ACR 镜像 | 浏览器镜像 |
| `AGENTFLOW_MANAGED_CLI_ROOT` | `/data/loopforge/cli` | CLI 安装目录 |

`-labels cloud` 与 `-workspace /data/loopforge/workspaces` 在 systemd 的 `ExecStart` 里，
不是环境变量。
