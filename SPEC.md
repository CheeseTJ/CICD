# Spec：UI 改版为「CI/CD 管理平台」风格

参考图：深色 CI/CD 控制台（左侧导航 + 顶部工具条 + 统计卡 + 应用卡片网格）。

## 1. 目标

把现有的单页（顶部按钮 + 卡片网格）改造成参考图的控制台布局与视觉风格，**只做真实存在的功能**，不为对齐视觉而新增虚假入口。

## 2. 布局

```
┌────────────┬─────────────────────────────────────────┐
│  侧边导航   │  顶部工具条（搜索 / 刷新 / 添加应用）        │
│  240px     ├─────────────────────────────────────────┤
│  品牌       │  页面标题 + 副标题                        │
│  应用 (n)   │  统计卡 ×4                                │
│  设置       │  分区头（列表标题 + 筛选 + 排序）           │
│            │  应用卡片网格                             │
└────────────┴─────────────────────────────────────────┘
```

## 3. 侧边导航

| 项 | 图标 | 说明 |
|---|---|---|
| 应用 | box | 主视图，右侧显示 App 数量徽标，默认激活 |
| 设置 | gear | 展示服务配置状态（不回显任何密钥值） |

激活态：蓝色半透明底 + 蓝色描边 + 白色文字。

## 4. 顶部工具条

- 搜索框「搜索应用名称...」：实时按仓库名/描述过滤
- 刷新按钮：重新拉取 `/api/repos`
- 添加应用（主按钮，＋）：打开仓库勾选弹窗

## 5. 统计卡（4 张，数据全部来自 `/api/repos` 实时计算）

| 卡片 | 取值 |
|---|---|
| 应用 | `is_app` 数量 |
| 已同步 | 存在 `last_synced_tag` 的数量 |
| 自动同步 | `auto_sync` 为真的数量 |
| 蒲公英已关联 | `pgyer_linked` 为真的数量 |

每张：图标块 + 标签 + 大号数字 + 右侧 ›。**不使用「成功率」等无数据来源的指标。**

## 6. 应用卡片

```
┌──────────────────────────────────────────────────┐
│ [渐变图标块] 仓库名                        ⋮      │
│              描述                                │
│  ● 已同步                                        │
│  v1.1.1  →  v1.1.2                               │
│  🕐 10 分钟前同步                                 │
│  [进度条 · 仅同步中显示]                           │
│  自动同步 [开关]              [同步]              │
└──────────────────────────────────────────────────┘
```

- **图标块**：按仓库主语言映射图标，按仓库名 hash 选取蓝色系渐变
- **状态徽标**：已同步（绿）/ 待同步（灰）/ 已停止（仓库已归档，灰）
- **版本行**：左 = 蒲公英当前版本（muted），右 = GitHub 最新 tag（加粗）；未同步时左显示 `—`
- **时间行**：由后端返回的 `last_synced_at_unix` 前端换算相对时间
- **⋮ 菜单**：查看 GitHub Release / 打开蒲公英下载页 / 移除
- **同步按钮**：即「同步到蒲公英」，沿用异步任务 + 进度条
- 同步失败：卡片内仅显示「同步失败」+ 详情链接，完整错误走弹窗（悬停也可看）

## 7. 分区头

- 左侧：`应用列表` + `共 N 个应用`
- 右侧：筛选 pills（全部 / 已同步 / 未同步）+ 排序下拉（最近更新 / 名称 / 最新发布）

## 8. 设置视图

只读展示：GITHUB_TOKEN 是否配置、PGYER_API_KEY 是否配置、自动同步间隔、数据文件路径、GITHUB_OWNER。密钥一律只显示「已配置 / 未配置」。

## 9. 视觉规范

| 项 | 值 |
|---|---|
| 页面底色 | `#070b16`（右下角叠一层蓝色径向光晕） |
| 侧栏底色 | `#0a0f1e` |
| 卡片底色 | `#0d1424` |
| 描边 | `#1c2438` |
| 主色 | `#3b82f6` / 深 `#2563eb` |
| 成功绿 | `#22c55e` |
| 失败红 | `#ef4444` |
| 主文字 | `#e8ecf5` |
| 次文字 | `#8b93a8` |
| 圆角 | 卡片 14px / 按钮·输入框 10px / 图标块 12px |
| 图标 | 线性 SVG，`stroke-width: 1.8`，`currentColor` |

## 10. 后端改动（尽量小）

1. `GHRepo` 增加 `language` 字段
2. `RepoState` 增加 `last_synced_at_unix`
3. `repoView` 增加 `language`、`last_synced_at_unix`
4. `/api/health` 增加 `auto_sync_interval`、`data_file`
5. 复用现有 `/api/repos/mark` 实现「移除」

## 11. 明确不做

- 不新增无实现支撑的导航与视图（「前端站点」有 Cloudflare Pages API 数据支撑，见第 12 节）
- 不做「成功率」等无数据来源的指标
- 不做列表/网格视图切换、通知铃铛、头像等无功能装饰

## 12. 前端站点（Cloudflare Pages，只读）

数据来源：Cloudflare Pages API
（`GET /accounts/{account_id}/pages/projects` 与 `GET /accounts/{account_id}/pages/projects/{name}/deployments?per_page=6`），
后端聚合为 `GET /api/pages`，「前端站点」视图展示每个站点的最近部署：

- 状态徽标：成功 / 失败 / 构建中 / 排队中 / 已跳过（CF 的 `latest_stage.status` 归一化为 GitHub 运行态后复用「部署」视图的配色）
- meta 行：环境（生产 / 预览）· 分支 · commit 短 hash · 最后阶段名
- commit 首行信息、相对时间与耗时（`created_on` → `modified_on`）
- 最近 6 次部署的状态点；⋮ 菜单可打开站点 / Cloudflare 控制台 / 该次部署
- 统计卡：站点 / 最近成功 / 最近失败 / 构建中；支持按名称与域名搜索、按状态筛选

约束与环境变量：

- **只读**：不触发构建、不改动 Pages 配置，CF 侧的 push 自动构建保持原样
- `CLOUDFLARE_API_TOKEN`：Cloudflare API Token，权限 `Pages:Read` 即可；未配置时 `/api/pages` 返回 `configured=false`，视图给出提示而不是报错
- `CLOUDFLARE_ACCOUNT_ID`：Cloudflare 账号 ID
- `CF_PAGES_PROJECTS`：可选，逗号分隔的项目白名单，留空表示展示账号下全部 Pages 项目

## 13. 平台徽章与卡片图标（检测「主体在哪」，单徽章）

每张卡片底部展示**一个**平台徽章，标明该对象的主体部署位置；不展示多平台组合，
不展示「生产环境/私有」等与环境无关的标签。当前平台：蒲公英 / Cloudflare / OCI。

卡片左上角图标表达**对象类型**（而非部署平台）：部署视图=后端服务 → 芯片（cpu，
含 music-worker 这类跑在 Cloudflare Workers 的 API）、前端站点 → 云（cloud）、
应用 → 手机（smartphone）。真实平台由底部徽章标注。不用 GitHub 仓库主语言映射
图标——它按字节数统计（内嵌大 HTML 的 Go 仓库会被判成 HTML），看起来没有逻辑。

| 卡片 | 判定规则 | 平台 |
|---|---|---|
| 前端站点 | 对象本身就是 Cloudflare Pages 项目 | Cloudflare |
| 部署 / 应用 | 仓库 workflow 原文出现 `self-hosted`（优先） | OCI |
| 部署 / 应用 | workflow 出现 `wrangler` / `api.cloudflare.com` / `cloudflare/pages` | Cloudflare |
| 部署 / 应用 | 以上都没有，但状态文件里有同步记录（`last_synced_tag` / `identifier` / `pgyer_shortcut_url`） | 蒲公英 |
| 部署 / 应用 | 都判断不出 | 不显示徽章 |

视图归属：已在「应用」视图展示的仓库（is_app，如 music-flutter）不再出现在
「部署」视图，避免同一仓库出现在两个分组；应用列表加载完成后会重渲染部署视图。

合并卡片：应用卡片的版本/时间行下方合并展示该仓库的 Actions 构建状态
（「构建成功 · Release #39 · master · 1 小时前」，悬浮看 commit 与耗时，
点击打开运行日志）与最近几次运行的状态点；⋮ 菜单含「查看构建日志」。
数据与「部署」视图同源（/api/deployments），加载完成后重渲染应用卡片。

注意：`Music-flutter`、`CICD` 的 workflow 只是把 `PGYER_API_KEY` 传给构建，
真正上传蒲公英由本控制台完成，所以检测蒲公英不看 `pgyer` 字样、只看同步状态。

检测失败（读不到 workflow）不报错、不阻断展示，只是该卡片少一个徽章。

## 14. 服务监控（浏览器直连探测）

探测在**浏览器端**完成，服务端只提供「要监控谁」的清单。

### 为什么不用服务端轮询

| 方案 | 缺点 |
|---|---|
| 服务端定时轮询 | 没人看时也在发请求（持续占用上行带宽）；需要额外的空闲停机逻辑；看到的是服务器网络而非你自己的 |
| 浏览器直连 | 不打开本页就零请求；看到的就是你当前网络能否访问该服务；无需定时器 |

服务端唯一保留的「探测」是**跨域能力预判**：带 `Origin` 头发一次 GET，看对方是否回显
`Access-Control-Allow-Origin`。这是浏览器做不到的（浏览器读到响应前就被拦住），
且结果随清单下发，前端据此避免把 CORS 失败误报成服务宕机。

### 配置

| 变量 | 说明 |
|---|---|
| `HEALTH_TARGETS` | `名称=健康接口URL`，逗号/分号/换行分隔；只写 URL 时名称取域名。留空=监控视图提示未配置 |
| `PUBLIC_ORIGIN` | 本控制台对外地址（如 `https://cicd.example.com`），跨域预判时用作 `Origin` |

### 状态判定（`web/index.html: classifyProbe`，与 `monitor.go` 一致）

| 状态 | 条件 | 展示 |
|---|---|---|
| up | 2xx/3xx 且响应体无关闭标记 | 正常（绿） |
| paused | 503，或 JSON `open=false` | 暂停开放（橙），带 `reason`/`detail` 文案 |
| down | 网络错误/超时/其它 4xx·5xx，或 JSON `ok=false` | 不可用（红），带错误摘要 |
| cors | `fetch` 抛 TypeError（跨域被拦），或服务端预判该目标不可直连 | 跨域受限（黄），**不代表服务故障** |

`cors` 是本方案的关键区分：多数服务会返回 `Access-Control-Allow-Origin`，
但 imgbed / wordrush / music-worker / 本控制台自身不返回。若把这类失败混进「不可用」，
会长期显示假告警。对预判不可直连的目标**不做盲探**，直接标为跨域受限并给出原因。

### 接口

`GET /api/monitor`（需登录）返回：

- `client_side: true`、`public_origin`、`refresh_interval`（默认 15 秒）
- `targets[]`：`key` / `name` / `url` / `cross_origin`（浏览器能否直连）

不提供历史与「可用率」：浏览器端留不住历史，不编造无数据来源的百分比。

### 前端行为

- 侧栏与移动端 Tab 新增「监控」；卡片展示状态徽标、延迟、HTTP 码、探测时间与提示文案
- 状态排序：不可用 → 暂停 → 跨域受限 → 正常；筛选 pills 同上，支持搜索
- **仅在本页可见时探测**：进入视图立即探一轮，之后每 15 秒；切走视图、切到后台标签
  或关闭页面立即停止 `setInterval`，不产生任何请求
- 单卡「探测」与刷新按钮可手动立即探测

## 15. 脚本监听（运维脚本视图）

侧边栏新增「脚本」视图，把 `SCRIPTS_DIR`（默认 `/home/ubuntu/scripts`）下的运维脚本
纳入同一面板管理。

### 数据来源

脚本各自在写日志（cron 的 `cron.log`、`run.sh` 的 `logs/run-YYYYMMDD.log`），
面板**直接读这些文件**，不改脚本、不加接口：

| 目录 | 日志 | 调度 |
|---|---|---|
| `qyx-monitor` | `cron.log` | cron 每小时 |
| `DividendWatch` | `logs/run-*.log` | cron 工作日 01:00 UTC |
| `SZBaozuWatch` | `logs/run-*.log` | cron 每天 02:00 UTC |

常驻/容器服务（`Mail-api`、`speak-eval`、`server-keeper`）没有逐行运行日志，
**不解析日志、只探测可用性**：

| 服务 | 探测方式 |
|---|---|
| `Mail-api` | `GET /internal/mail/health`（带网关 token，401/403 视为在线但需鉴权） |
| `speak-eval` | systemd 单元 `speak-eval.service` 的 cgroup + `127.0.0.1:8100/health` |
| `server-keeper` | systemd 单元 `cpu-limit.service` / `memory-limit.service` 的 cgroup |

探测配置在 `scripts.go` 的 `serviceProbes`。cgroup 路径由 `CGROUP_ROOT` 指定
（容器内只读挂载宿主机的 `/sys/fs/cgroup/system.slice`），timer 则看
`SYSTEMD_WANTS_DIR`（默认 `/hostsystemd-wants`）下有没有启用链接。

### 接口

- `GET /api/scripts`（需登录）：返回 `configured` / `root` / `scripts[]`
  - 每项：`name` / `kind`(watch/monitor/service/docker) / `description` / `state`
    (ok/warn/fail/unknown) / `last_run_at` / `last_run_at_unix` / `summary`
    / `log_file` / `log_size` / `stale` / `warning`
  - 探测型服务另有 `probe` 与 `probe_detail[]`（每个 systemd 单元 / 健康接口一行）
- `GET /api/scripts/log?name=xxx&lines=N`（需登录）：返回日志尾部（默认 60 行，上限 500）
  - `name` 只允许一级目录名，拒绝 `/`、`..` 与前导 `.`

### 状态判定

- `run.sh` 风格：只取最后一个 `===== 时间 =====` 块，按块末 `exit=N` 判定
  （0=ok，2=warn，其它=fail）
- 逐行 cron 日志：只取最后一个时间戳对应的那一段（无 `=====` 分隔符）
- 没有退出码时按明确错误标记（`[error]` / `[run error]` / `Traceback`）判定，
  带 `[retry]` 前缀的行忽略；默认 ok
- `exit=2`（脚本约定的「部分失败」）展示为「注意」而非「异常」
- 最近一次运行距今 > 26 小时：`stale=true`，`ok` 降级为 `warn` 并提示「可能 cron 已停」
- 探测型服务（`serviceProbes` 里登记的）：有任一 systemd 单元 inactive 或健康接口非 2xx
  → fail；任一 ok → ok；全都探不到（如未挂 cgroup）→ unknown 并给出原因

### 前端行为

- 侧栏与移动端 Tab 新增「脚本」，卡片展示状态徽标、摘要、最近运行时间、类型与日志入口
- 统计卡：脚本数 / 正常 / 异常 / 未知
- 筛选 pills：全部 / 正常 / 异常·注意 / 未知；支持搜索
- 「查看日志」弹窗展示最近 120 行（等宽、保留原样）；**没有日志的探测型服务
  不显示查看日志按钮与菜单项**，只展示可用性结果（`probe_detail` 多行）
- 进入视图时读取一次，不做轮询；刷新按钮可强制重读
