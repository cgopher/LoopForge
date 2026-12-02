# Agent 浏览器依赖预装方案

记录日期：2026-12-01。

**状态：运行时改造与回归测试已完成；镜像正在本机构建与验证，尚未部署。** 已实现能力标签门控的镜像选择、入口覆盖和不可变镜像 ID 启动；回归测试覆盖选择顺序、隔离候选复用、pull/build 失败、镜像信息异常与 sidecar 复用规则。构建与真实浏览器验证的结论见下方验收清单，部署切换仍需单独确认。本文记录设计与后续操作，不代表已切换线上能力。

## 1. 问题与目标

本次排查中，界面长期显示“正在启动 Agent 浏览器…”，而首次浏览器镜像构建停留在 apt 下载阶段，随后被取消。现有 Docker 路径按需构建包含 Chromium 的独立镜像；下载速度不稳定时，这项工作不适合放在交互请求中。

[浏览器请求处理](<../../internal/httpapi/browser.go>)给 `Ensure` 请求设置 4 分钟超时；[运行时浏览器实现](<../../internal/runtime/browser.go>)虽然为镜像准备设置了 15 分钟超时，但仍继承父请求的取消。因此，只增大内部构建超时或在宿主机安装 Chrome，不能可靠解决这条 Docker 路径的首次启动问题。这个界面提示本身也不能作为所有浏览器故障的唯一诊断依据。

目标是把 apt/npm 下载移到镜像构建阶段：部署经过验证的镜像后，首次打开浏览器只需创建 sidecar、启动 Chromium 和 Playwright MCP，不再临时构建另一份浏览器镜像。

## 2. 推荐架构：同一镜像，独立容器

```text
同一份 LoopForge 镜像
  ├─ 平台容器
  │    默认入口：/app/bin/agentflow
  ├─ 默认任务工作区容器
  │    保留现有 sandbox 启动方式
  └─ 每个工作区按需创建的浏览器 sidecar
       覆盖入口：/opt/agentflow/entrypoint.sh
       Chromium + Playwright MCP + CDP relay
       与对应工作区共享网络命名空间
       将同一工作区挂载到 /workspace
```

- 复用镜像，不合并平台进程与浏览器进程；不在平台容器内直接运行 Chromium。
- 不把另一份浏览器镜像 tar 包塞进平台镜像，也不引入 Docker-in-Docker。
- 保持 sidecar 的工作区挂载、run/owner 标签、生命周期及清理逻辑。
- 保持 `--init`、`--cap-drop=ALL`、`--security-opt no-new-privileges`、`--shm-size 512m` 等现有参数；不新增特权权限，不给 sidecar 挂载 Docker socket。
- CDP 和 MCP 继续监听共享网络命名空间内的 loopback，不发布宿主机端口。控制面继续通过 `docker exec` 连接 CDP relay。
- Native 浏览器路径保持不变。远程 Runner 的 Docker 浏览器使用其自身执行进程的配置和 Docker daemon；平台宿主机加载镜像不会让远程 daemon 自动获得镜像。

## 3. 镜像能力契约

[平台 Dockerfile](<../../Dockerfile>)在现有 CLI、独立 Python 安装层之后增加浏览器依赖层，尽量复用此前的构建缓存：

| 项目 | 约定 |
|---|---|
| 系统依赖 | Debian `chromium`、`fonts-noto-cjk`、`fonts-liberation`、`ca-certificates` |
| MCP | 固定安装 `@playwright/mcp@0.0.83`，不要随启动临时安装最新版 |
| 浏览器入口 | `/opt/agentflow/entrypoint.sh`，权限 `0755` |
| CDP relay | `/opt/agentflow/cdp-relay.mjs` |
| 能力标签 | 精确为 `io.loopforge.browser="bundled-v1"` |
| 默认平台入口 | 保持 `/app/bin/agentflow` |

入口与 relay 直接复用[现有入口脚本](<../../internal/runtime/browser_assets/entrypoint.sh>)和[现有 relay](<../../internal/runtime/browser_assets/cdp-relay.mjs>)，避免两套浏览器启动实现漂移。升级 MCP 或资源时，应同步检查[旧 fallback Dockerfile](<../../internal/runtime/browser_assets/Dockerfile>)与[镜像检查脚本](<../../scripts/test-runtime-image.sh>)。

能力标签不是装饰：只有依赖、资源、权限和启动契约都满足时才可标记。标签缺失、空值、未知版本均不能触发平台浏览器入口覆盖。构建时先使用官方 apt/npm 源，出现实际网络问题后再评估镜像源或代理。

代价是平台镜像体积和首次构建时间增加；收益是下载失败发生在可重试的交付阶段，而不是用户打开浏览器时。缓存优化不能替代真实镜像验收。

## 4. 运行时选择与兼容规则

以下规则已在 `internal/runtime/browser.go` 实现。镜像选择集中在 runtime module 内，engine、HTTP handler 和 Runner 调用方不重复实现这套逻辑。

### 4.1 选择顺序

所有配置值先去除首尾空白；纯空白视为未设置。

1. **显式 `AGENTFLOW_BROWSER_IMAGE` 优先。** 本地存在则直接检查；仅显式镜像缺失时允许 pull。pull 失败直接返回错误，不能静默换成别的镜像。
2. **否则尝试本地 `AGENTFLOW_ISOLATED_IMAGE`。** 只有镜像在当前 Docker daemon 中已存在，且能力标签精确为 `bundled-v1`，才复用它。不为探测该候选而 pull。
3. **否则保留旧 fallback。** 使用嵌入资源内容哈希生成 `agentflow-browser-<hash>` 名称；本地命中缓存直接使用，缺失时按原方式构建。继续支持 `AGENTFLOW_BROWSER_NPM_REGISTRY`，该设置只影响旧 fallback 构建，不改变平台镜像的 npm 安装层。

| 场景 | 目标行为 |
|---|---|
| 显式浏览器镜像存在且标记正确 | 使用该镜像，覆盖浏览器入口 |
| 显式自定义镜像未标记或标签版本未知 | 使用该镜像，保留其原有入口；自定义镜像负责提供浏览器服务 |
| 显式镜像缺失 | pull 后重新 inspect，再根据标签决定入口 |
| 默认 isolated 候选存在且标记正确 | 直接复用，不 pull、不 build |
| isolated 未配置、缺失或标签不匹配 | 不拉取该候选，走旧 fallback |
| 上下文取消、选定镜像 pull/build 失败 | 返回失败，不继续换镜像尝试 |

**不能简单把 `AGENTFLOW_BROWSER_IMAGE` 默认设成平台镜像。** 旧平台镜像没有浏览器依赖；新平台镜像的默认入口也仍是平台进程，必须先完成标签识别和入口覆盖。

### 4.2 单次准备结果与镜像身份

- 保留现有公开 interface：`EnsureBrowserImage(ctx context.Context) (string, error)`，继续返回选定的镜像名称，兼容镜像预热调用方。
- 内部可使用 `browserImageSpec{name, id, entrypoint}`，一次 inspect 同时取得 image ID 与 labels。一次 `ensureBrowser` 的准备、复用判断和启动使用同一结果，不重复选择镜像。
- pull/build 成功后重新 inspect。选定镜像必须有有效 ID；非法 JSON、空 ID 应明确失败。`Labels: null` 是正常的“无能力标记”，不是解析失败。
- 只有精确的 `bundled-v1` 才在镜像参数前添加 `--entrypoint /opt/agentflow/entrypoint.sh`。普通自定义浏览器镜像和旧 fallback 保留原入口。
- 建议以不可变 image ID 启动，并添加 `--pull=never`，防止 tag 在 inspect 与 run 之间改变，或本地镜像被回收后隐式发起网络拉取。
- 复用已有 sidecar 时检查运行状态、容器 `.Image` 与 run 标签；不只比较 `.Config.Image` 中的可变名称。停止、镜像不同或 run 不匹配时按现有生命周期重建对应 sidecar。
- 镜像准备事件只在实际需要 pull/build 时提示下载或构建；命中本地预装镜像时不再声称“首次准备需要几分钟”。

按 ID 复用意味着：同名 tag 更新后，下次执行 `ensureBrowser` 可能重建 sidecar，并丢失旧浏览器会话状态。加载镜像本身不会重启容器；某些已运行浏览器的访问路径也不一定立即触发 ensure。不能承诺加载后立刻切换，也不能承诺旧浏览器一定持续到手动关闭。

### 4.3 Compose 与升级兼容

[基础 Compose](<../../compose.yaml>)继续把平台镜像传给 `AGENTFLOW_ISOLATED_IMAGE`，仅透传可选的 `AGENTFLOW_BROWSER_IMAGE`，默认留空。[开发 Compose](<../../compose.dev.yaml>)保留现有平台/isolated 本地 tag 配置，不强制覆盖浏览器镜像。

旧发布镜像不因源码更新而获得新能力；未带标签的旧镜像仍需 fallback。采用该方案必须同时交付浏览器依赖和新的 runtime 选择逻辑，不能只改环境变量或只新增标签。

## 5. 实施与验收清单

### 当前状态

- [x] [平台 Dockerfile](<../../Dockerfile>)已添加依赖、浏览器资源、权限与能力标签，保留默认平台入口；Go 构建阶段新增可选 `GOPROXY` 参数，默认值不变。
- [x] [基础 Compose](<../../compose.yaml>)已透传可选浏览器镜像覆盖值；[开发 Compose](<../../compose.dev.yaml>)可覆盖 `GOPROXY`。
- [x] [镜像检查脚本](<../../scripts/test-runtime-image.sh>)已扩展静态能力和工具版本检查。
- [x] 已实现本地候选检测、单次准备结果、标签门控入口和不可变镜像身份；选择逻辑集中在 `internal/runtime`，公开的 `EnsureBrowserImage` 签名不变。
- [x] 已补充严格的 fake-Docker 回归测试，`internal/runtime` 中浏览器相关用例全部通过；变异检验确认断言有效。
- [x] 已在本机构建并加载 `loopforge-platform:browser-bundled`，镜像检查脚本与端到端浏览器 smoke 均通过；真实 daemon 下确认按不可变 ID 复用、未触发 pull/build。
- [x] [基础 Compose](<../../compose.yaml>)固定平台容器 `hostname`，避免重建容器后工作区绑定失效。
- [x] 本地部署已切换到新镜像；本机执行机已更新 Runner 程序并配置 `AGENTFLOW_BROWSER_IMAGE`。操作方法见第 7 节。
- [ ] 在云端与执行机的真实对话中各打开一次浏览器，确认 sidecar 在数秒内就绪。

`internal/runtime` 全包测试仍有既有失败：`~/Library/Caches/LoopForge` 写入与 `sandbox-exec` 被本机文件沙箱拒绝，以及需要宿主 Chromium 的两个用例。后两者已在未改动的 HEAD 工作树上复现，属于既有环境限制，不是本次改动引入。

### 回归测试矩阵

通过公开镜像准备 interface 和 runtime 的 sidecar 启动入口测试实际行为。fake Docker 应记录参数，对未知命令报错，不使用“所有命令默认成功”的宽松替身。

- 显式值优先、配置空白修剪、本地显式镜像不 pull、缺失显式镜像才 pull；分别验证 pull 后的 bundled/custom 镜像。
- isolated 镜像已缓存且精确标记时不 pull/build；缺失、无标签、空标签、错误版本均 fallback，且不 pull isolated 候选。
- fallback 缓存命中不 build；未命中时构建上下文包含 Dockerfile、入口及 relay，正确传递已有 registry 配置。
- bundled 入口参数位于镜像 ID 前；custom 和 fallback 入口不被覆盖；公开 interface 仍返回镜像名称。
- 正确 sidecar 复用，停止、错误镜像、错误 run 则重建；同 tag 不同 ID 重建，不同 tag 相同 ID 可复用；现有网络、挂载、安全参数和标签不变。
- context 取消、pull/build 失败、inspect 非法 JSON 或空 ID 均失败，不静默切换选择。

### 真实镜像验收

静态检查和 fake 测试不能替代以下验证。镜像编译检查用[镜像检查脚本](<../../scripts/test-runtime-image.sh>)，浏览器端到端检查用[浏览器 smoke 脚本](<../../scripts/smoke-browser-image.sh>)，两者都只创建并清理自己的临时容器。

1. 镜像的 capability label、默认平台入口、Chromium/MCP 版本及资源权限正确；使用[镜像检查脚本](<../../scripts/test-runtime-image.sh>)在 `--network none` 下验证预装工具，无临时安装。
2. 仅创建专用临时工作区容器与浏览器 sidecar，复现共享网络命名空间、工作区挂载和安全参数，不借用现有业务容器；不发布 CDP/MCP 端口。
3. 检查 Chromium 的 `/json/version`；CDP relay 输出 `{"relay":"ready"}`，并能响应 `Browser.getVersion`。
4. 完成 MCP `initialize` 和 `tools/list`，用本地测试页面验证导航或截图。仅 HTTP 端口可连接不算完整通过。
5. 通过实际 runtime 的 ensure 路径确认使用目标 image ID、正确入口，且 bundled 路径没有 pull/build/apt/npm 安装；版本命令和手动 sidecar 启动成功也不能代替此项。
6. 记录测试架构、镜像 ID、启动结果和失败日志；未验证的平台不得声称已支持。结束时只清理本次创建的临时资源，不 prune，不操作既有容器。

## 6. 构建与本地加载

Go 工具链须满足当前 [Go module](<../../go.mod>)的版本要求。在 Docker Desktop 上构建并只加载到本机，不推送远程仓库：

```bash
# 新建独立 tag，保留既有 local/latest 标签。
# 构建机访问不到 proxy.golang.org 时传入可达的 GOPROXY；默认值不变。
docker buildx build --builder desktop-linux --load \
  --build-arg GOPROXY=https://goproxy.cn,direct \
  --tag loopforge-platform:browser-bundled .

# 镜像能力与工具版本检查（--network none，只启动临时容器）。
bash scripts/test-runtime-image.sh loopforge-platform:browser-bundled

# 端到端浏览器检查：临时工作区容器 + sidecar，验证 CDP、relay、MCP 导航与快照。
bash scripts/smoke-browser-image.sh loopforge-platform:browser-bundled
```

- 若 `desktop-linux` builder 不存在，显式选择有效 builder，不修改全局默认配置。
- buildx 需要写 `~/.docker/buildx`；在受限沙箱中可设置 `BUILDX_CONFIG` 指向可写目录。
- BuildKit 缓存被回收后，CLI 层与 Chromium apt 层会重新下载，耗时取决于到 Debian 源的网速。

**构建/加载与部署切换分开进行。** 部署若在 `.env` 中按 digest 固定了 `LOOPFORGE_IMAGE`，加载同名新 tag 不会改变它；切换方式见第 7 节。保留旧镜像引用作为回滚依据；旧镜像失去 tag 且不再被容器使用时可能被 Docker 回收，届时回滚需要重新构建。

## 7. 使用指南：在云端与执行机上打开 Agent 浏览器

Agent 浏览器总是和工作区跑在**同一台机器**上：工作区在哪里，浏览器 sidecar 就在哪里的 Docker 中启动。云端（平台执行）开箱即用；执行机（Runner）需要额外配置浏览器镜像。

### 7.1 共同前提

- **先有工作区**。普通对话没有工作区时，浏览器没有可运行的机器。
- **执行机器在对话首轮发送后锁定**。要换执行位置，新开对话，在发送前于输入框旁的「执行机器」中选好。
- **模型需要可用额度**。模型报额度或认证错误时，连工作区都不会打开，浏览器自然无从启动；换用其他可用执行器。

### 7.2 打开方式（两种执行位置相同）

1. 新开对话，在「执行机器」中选择「云端」或某台执行机。
2. 任选其一：
   - **由 AI 打开**：发送“打开工作区，用浏览器访问 https://example.com 并截图”。AI 依次调用 `workbench_workspace_open`、`workbench_browser_navigate`（浏览器未启动时自动启动）和 `workbench_browser_screenshot`。
   - **手动打开**：工作区建好后，在右侧栏「浏览器」页签点「启动浏览器」，再在地址栏输入网址。
3. 正常情况下几秒内出现画面，对应 Docker 中多出一个名称以 `-browser` 结尾、带 `agentflow.browser.run` 标签的容器。

### 7.3 云端（平台执行）

| 项目 | 说明 |
|---|---|
| 选择 | 「执行机器」选「云端」 |
| 运行位置 | 平台所在宿主机的 Docker（经挂载的 Docker socket） |
| 浏览器镜像 | Compose 自动把平台镜像传给 `AGENTFLOW_ISOLATED_IMAGE`；该镜像带 `bundled-v1` 标签时直接复用，不下载、不构建 |
| 运维前提 | 平台运行新构建的镜像；Compose 固定了 `hostname` |

切换到新镜像（示例，按实际部署目录与 `.env` 调整）：

```bash
# 查到新镜像的不可变 ID
docker image inspect --format '{{.Id}}' loopforge-platform:browser-bundled

# 备份 .env 后，把 LOOPFORGE_IMAGE 改为 loopforge-platform@<上面的 ID>；
# compose.yaml 会把同一值同时用作平台镜像与 AGENTFLOW_ISOLATED_IMAGE。
docker compose --profile platform config | grep -E 'hostname:|image: loopforge|AGENTFLOW_ISOLATED_IMAGE'

# 只重建 platform，不影响 MySQL
docker compose --profile platform up -d --no-deps platform
```

首次固定 `hostname`（或修改其值）时，已有工作区绑定会失效一次：在对应对话中继续发送消息即可重新绑定到当前实例，之后重建容器不再失效。

### 7.4 执行机（Runner）

| 项目 | 说明 |
|---|---|
| 选择 | 「执行机器」选该执行机 |
| 运行位置 | 执行机自己的 Docker |
| 浏览器镜像 | Runner 拿不到平台的 `AGENTFLOW_ISOLATED_IMAGE`，需在 Runner 进程环境中显式设置 `AGENTFLOW_BROWSER_IMAGE` |
| 运维前提 | Runner 程序包含本方案的选择逻辑；所选镜像已在该机 Docker 中 |

配置步骤：

1. **更新 Runner 程序**。平台镜像在 `/app/bin/agentflow-runner-<os>-<arch>` 带有对应版本，按执行机的系统与架构取出：

   ```bash
   docker cp <平台容器>:/app/bin/agentflow-runner-darwin-arm64 ./agentflow-runner
   ```

   先备份旧程序再替换。旧版 Runner 不识别能力标签，会把平台入口当作浏览器启动，或在现场构建旧浏览器镜像。

2. **把镜像放到执行机的 Docker 中**。执行机与平台共用同一个 Docker daemon（例如同一台机器上的 Docker Desktop）时已经具备；其他机器需要传输镜像：

   ```bash
   docker save loopforge-platform:browser-bundled | gzip > loopforge-browser.tar.gz
   # 拷贝到执行机后
   docker load < loopforge-browser.tar.gz
   ```

   架构须与执行机一致；arm64 镜像不能在 amd64 机器上运行，需按目标架构单独构建。

3. **在 Runner 的启动环境中设置**：

   ```text
   AGENTFLOW_BROWSER_IMAGE=loopforge-platform:browser-bundled
   ```

   macOS 上以 launchd 运行时写入 plist 的 `EnvironmentVariables`，systemd 写入 `Environment=`；`launchctl kickstart` 不会重新读取环境变量变更，需 `bootout` 后再 `bootstrap`（或 `systemctl daemon-reload && systemctl restart`）。

4. **确认**：Runner 重新上线后，`ps eww -p <runner pid>` 能看到该变量；打开浏览器时不应出现 `docker build -t agentflow-browser-…` 进程。

重启 Runner 会中断其上正在执行的任务，选择空闲时操作。

### 7.5 对比

| | 云端 | 执行机 |
|---|---|---|
| 浏览器运行位置 | 平台宿主机 Docker | 执行机 Docker |
| 镜像来源 | `AGENTFLOW_ISOLATED_IMAGE`（Compose 自动传入） | `AGENTFLOW_BROWSER_IMAGE`（手动配置） |
| 程序要求 | 新平台镜像 | 新版 Runner 程序 |
| 镜像需在本地 | 是 | 是（同 daemon 已有，异机需 `docker load`） |
| 未配置时的表现 | 回落为现场构建旧浏览器镜像 | 同左；网速慢时首次启动可能超过面板的 4 分钟等待 |

### 7.6 卡在“正在启动 Agent 浏览器…”的排查

面板在前 4 分钟只显示“正在启动”，不显示真实原因，需要从后台确认：

1. **工作区实际在哪**：`runs` 表 `quota_bucket` 为 `platform` 表示云端，`runner:<id>` 表示执行机；会话的执行目标保存在 `assistant_sessions.payload` 的 `executionTarget`。
2. **浏览器容器是否创建**：`docker ps -a --filter label=agentflow.browser.run`。
3. **是否在现场构建**：`pgrep -fl "docker build -t agentflow-browser-"` 有输出，说明执行位置的程序是旧版，或未配置浏览器镜像。
4. **工作区是否被当作远端**：报“工作区控制通道配置错误……AGENTFLOW_CONTROL_TOKEN”通常不是令牌问题，而是工作区仍绑定在旧主机名上。固定 Compose `hostname` 后，在对应对话中继续发送消息重新绑定。
5. **模型是否可用**：平台日志出现额度或认证错误时，换用其他执行器。
6. **执行机任务是否派发**：执行机并发上限为 1 且已有任务占用时，新工作区会一直 `waiting`；提高 Runner 的 `-concurrency` 或先释放占用的工作区。

### 7.7 已知限制

- Playwright MCP 默认拦截 `file:` 协议，AI 不能直接导航到 `file:///workspace/…`。需要打开工作区内的静态文件时，先在工作区启动 HTTP 服务（如 `python3 -m http.server 8000`），再访问 `http://localhost:8000/…`。用户在侧栏点击 `file:///workspace/…` 链接由平台原生打开，不受此限制。
- 同名 tag 指向新镜像后，已运行的浏览器 sidecar 会在下一次 ensure 时按新 image ID 重建，原浏览器会话状态不保留。

返回：[部署说明](<../deployment.md#browser-sidecars>)。
