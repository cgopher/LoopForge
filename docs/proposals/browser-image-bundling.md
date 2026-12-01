# Agent 浏览器依赖预装方案

记录日期：2026-12-01。

**状态：推荐方案已确认，尚未完整实现。** 当前仅准备了镜像打包配置、Compose 环境变量透传和镜像检查脚本；运行时自动复用逻辑与回归测试尚未完成，也未构建、加载或验证新镜像。镜像构建已暂停，等待新功能开发完成并明确确认恢复。本文记录设计与后续操作，不代表已部署能力。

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

## 4. 待实现的运行时选择与兼容规则

以下是**目标行为，不是当前运行时行为**。镜像选择集中在 runtime module 内，engine、HTTP handler 和 Runner 调用方不重复实现这套逻辑。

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

- [x] [平台 Dockerfile](<../../Dockerfile>)已添加依赖、浏览器资源、权限与能力标签，保留默认平台入口。
- [x] [基础 Compose](<../../compose.yaml>)已透传可选浏览器镜像覆盖值。
- [x] [镜像检查脚本](<../../scripts/test-runtime-image.sh>)已扩展静态能力和工具版本检查；尚未对新构建的真实镜像执行。
- [ ] 实现本地候选检测、单次准备结果、标签门控入口和不可变镜像身份。
- [ ] 补充严格的 fake-Docker 回归测试，执行相关 Go 测试并检查最终 diff。
- [ ] 在确认恢复后构建并加载本地镜像，运行镜像检查及真实浏览器 smoke test。
- [ ] 经单独确认后才切换部署；构建任务本身不重启、重建或替换现有服务。

### 回归测试矩阵

通过公开镜像准备 interface 和 runtime 的 sidecar 启动入口测试实际行为。fake Docker 应记录参数，对未知命令报错，不使用“所有命令默认成功”的宽松替身。

- 显式值优先、配置空白修剪、本地显式镜像不 pull、缺失显式镜像才 pull；分别验证 pull 后的 bundled/custom 镜像。
- isolated 镜像已缓存且精确标记时不 pull/build；缺失、无标签、空标签、错误版本均 fallback，且不 pull isolated 候选。
- fallback 缓存命中不 build；未命中时构建上下文包含 Dockerfile、入口及 relay，正确传递已有 registry 配置。
- bundled 入口参数位于镜像 ID 前；custom 和 fallback 入口不被覆盖；公开 interface 仍返回镜像名称。
- 正确 sidecar 复用，停止、错误镜像、错误 run 则重建；同 tag 不同 ID 重建，不同 tag 相同 ID 可复用；现有网络、挂载、安全参数和标签不变。
- context 取消、pull/build 失败、inspect 非法 JSON 或空 ID 均失败，不静默切换选择。

### 真实镜像验收

静态检查和 fake 测试不能替代以下验证：

1. 镜像的 capability label、默认平台入口、Chromium/MCP 版本及资源权限正确；使用[镜像检查脚本](<../../scripts/test-runtime-image.sh>)在 `--network none` 下验证预装工具，无临时安装。
2. 仅创建专用临时工作区容器与浏览器 sidecar，复现共享网络命名空间、工作区挂载和安全参数，不借用现有业务容器；不发布 CDP/MCP 端口。
3. 检查 Chromium 的 `/json/version`；CDP relay 输出 `{"relay":"ready"}`，并能响应 `Browser.getVersion`。
4. 完成 MCP `initialize` 和 `tools/list`，用本地测试页面验证导航或截图。仅 HTTP 端口可连接不算完整通过。
5. 通过实际 runtime 的 ensure 路径确认使用目标 image ID、正确入口，且 bundled 路径没有 pull/build/apt/npm 安装；版本命令和手动 sidecar 启动成功也不能代替此项。
6. 记录测试架构、镜像 ID、启动结果和失败日志；未验证的平台不得声称已支持。结束时只清理本次创建的临时资源，不 prune，不操作既有容器。

## 6. 恢复后的本地交付步骤（目前不执行）

先确认新功能代码已就绪，再完成上述运行时改造与测试。Go 工具链须满足当前 [Go module](<../../go.mod>)的版本要求；若借助构建容器测试，应在同一 builder 中使用相同 cache mounts 运行测试，不能假定 `--target build --load` 会把 BuildKit 的 Go module/build cache 一并导入镜像。

下面仅为 Docker Desktop 上的操作示例，**不是已执行记录**。恢复后先核实 daemon context、可用 builder 和待构建代码；若 `desktop-linux` builder 不存在，应显式选择有效 builder，不修改全局默认配置。

```bash
# 新建独立 tag，保留既有 local/latest 标签；仅加载到本机，不 push。
docker buildx build --builder desktop-linux --load \
  --tag loopforge-platform:browser-bundled .

# 构建成功后再执行；此脚本会启动临时检查容器。
bash scripts/test-runtime-image.sh loopforge-platform:browser-bundled
```

之后完成上一节的真实浏览器验收，交付本地 tag、不可变 image ID、验证范围和结果。`loopforge-platform:browser-bundled` 是建议的新 tag，目前尚未由本任务构建。

**构建/加载与部署切换分开授权。** 不推送远程仓库，不自动执行 Compose up/recreate，不修改私有部署文件。部署若固定了旧 digest，加载新 tag 不会改变它；获准切换时，应检查实际部署引用，让平台及其 `AGENTFLOW_ISOLATED_IMAGE` 指向同一经过验证的新镜像，并核对是否存在显式浏览器覆盖值。保留旧镜像引用作为回滚依据。

返回：[部署说明](<../deployment.md#browser-sidecars>)。
