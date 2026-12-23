# 06 React 前端页面与组件规范

本册定义基于 React `18` + TypeScript `5` + Vite `5` + Ant Design `5` + CodeMirror `6` + TanStack Table/Virtual + Zustand 的前端工程规范，所有界面文案使用简体中文，面向局域网高速运维与高密度数据筛选场景设计。

---

## 一、前端工程目录与业务模块划分

```text
web/src/
├── main.tsx                           # 入口：挂载 Ant Design ConfigProvider (zhCN)
├── App.tsx                            # 侧栏/顶栏统一导航骨架、SSE 全局连接初始化与一键安全退出控制
├── types/                             # 与 Go model 一一对应的强类型接口（严禁 any）
│   ├── common.ts                      # ApiResponse<T>, PageResult<T>
│   ├── settings.ts                    # RuntimeSettingsView, ConnectionTestResult 等
│   ├── query.ts                       # PgTableMeta, SqlTemplate, SqlPreviewResult 等
│   ├── manifest.ts                    # ManifestSummary, ManifestDetail, ManifestItem
│   ├── disk.ts                        # DetectedVolume, RegisteredDiskView, DownloadPlanPreview
│   ├── download.ts                    # DownloadRunSummary, DownloadRunItemView
│   ├── checker.ts                     # CheckerTableStats, CheckJobSummary
│   └── telemetry.ts                   # TelemetryFrame, ActiveRunTelemetry, DiskTelemetry
├── api/                               # 基于 fetch 的强类型请求模块
│   ├── http.ts                        # 统一请求封装、超时、错误提示解析
│   ├── settingsApi.ts
│   ├── queryApi.ts
│   ├── manifestApi.ts
│   ├── diskApi.ts
│   ├── downloadApi.ts
│   └── checkerApi.ts
├── stores/
│   ├── telemetryStore.ts              # 接收 SSE 500ms 帧，提供按盘选择器减少重渲染
│   └── appStore.ts                    # 全局默认设置与菜单状态
├── components/                        # 跨页面复用组件
│   ├── BytesText.tsx                  # 字节自动换算（KB/MB/GB/TB）等宽展示
│   ├── DurationText.tsx               # 秒数格式化（HH:MM:SS 或 XX.X 秒）
│   ├── StatusTag.tsx                  # 下载/核查/磁盘状态枚举统一着色标签
│   └── VirtualDataTable.tsx           # 基于 TanStack Table + Virtual 的高性能虚拟滚动表
└── pages/
    ├── query-workbench/               # 页面 1：SQL 查询与模板工作台
    │   ├── QueryWorkbenchPage.tsx
    │   ├── TemplateSidebar.tsx        # 内置/自定义 SQL 模板 + PG 表字段浏览器
    │   ├── SqlEditorPanel.tsx         # CodeMirror 6 PostgreSQL 编辑器与自动补全
    │   ├── QuotaFilterBar.tsx         # 凑容量(GB)/凑时长(h)/凑条数 + 快捷模板筛选表单
    │   ├── PreviewResultGrid.tsx      # 强类型矩阵虚拟表 + 契约列校验徽章
    │   └── SaveManifestModal.tsx      # 固化 SQLite 数据集清单弹窗
    ├── manifests/                     # 页面 2：SQLite 数据集清单库
    │   ├── ManifestListPage.tsx
    │   ├── ManifestDetailDrawer.tsx   # 查看 task_group 分布与明细分页
    │   └── CreateRunModal.tsx         # 选择目标 SSD + 分盘预演(Dry-Run) + 启动新批次
    ├── downloads/                     # 页面 3：多盘下载实时监控大屏
    │   ├── DownloadsPage.tsx
    │   ├── DisconnectAlertBanner.tsx  # 掉盘等待倒计时/无可用盘挂起顶部高亮告警条
    │   ├── DiskStatusCard.tsx         # 单盘速率、剩余水位、在线状态、单盘暂停/恢复与切盘/重连按钮
    │   ├── LiveTuningDrawer.tsx       # 实时热调优抽屉（一键预设、多 Episode/大小文件并发、单盘启停与热改流数）
    │   └── RunItemsTable.tsx          # 分页/筛选明细（支持查看错误原因与重试失败）
    ├── disks/                         # 页面 4：跨平台磁盘管理与测速
    │   ├── DisksPage.tsx
    │   ├── DetectedVolumesModal.tsx   # 扫描 OS 挂载卷并勾选注册（系统盘禁用置灰）
    │   ├── RegisterManualModal.tsx    # 手动输入目录路径注册
    │   └── DiskConfigModal.tsx        # 配置预留空间、单盘并发流数、数据子目录
    └── checker-settings/              # 页面 5：PG 核查中心与系统设置
        ├── CheckerCenterPage.tsx      # 银河2.1/2.2 核查表状态卡片 + 启动/停止/历史记录
        └── SettingsPage.tsx           # PG / MinIO / 400MB调优参数编辑与连通性测试
```

---

## 二、核心页面布局与关键交互流

### 1. 页面 1：SQL 查询与模板工作台（默认首页）
- **三栏布局**：
  - **左侧栏（260px 可折叠）**：上方为「SQL 模板」（银河2.2、银河2.1、综合表、新动力 + 用户自定义保存），下方为「PG 表与字段树」（点击表名或字段名直接插入编辑器）。
  - **右上编辑器区**：
    - 模式切换标签：「快捷筛选模式」（对内置模板提供任务名关键字、时间范围、`check_status='normal'` 下拉生成 SQL） / 「自由 SQL 模式」（CodeMirror 6 编辑器，实时挂载 `schema` 自动补全）。
    - 工具栏：「执行预览」、「配额截断条件」（输入最大 GB、最大小时、最大条数）、「另存为模板」、「**保存为 SQLite 清单**」（契约校验未通过时禁用并明确列出缺失必填列）。
  - **右下预览区**：
    - 顶部展示标准列契约检查条（绿色高亮已识别的 `episode_id`、`bucket`/`minio_prefix`、`task_group`、`sub_task_group`、`expected_size`、`duration`，红色列出缺失必填项）；
    - 下方 `VirtualDataTable` 渲染强类型 `columns` + `rows` 矩阵，支持分页与总大小/总时长预估展示。

### 2. 页面 2：SQLite 数据集清单库（1:N 复用中心）
- 表格展示所有固化在 SQLite 中的清单快照：清单名、来源数据集、条数、`task_group` 数、预估总大小、总时长、创建时间、历史已执行批次数。
- **核心操作「发起下载批次」** -> 打开 `CreateRunModal`：
  1. 填写批次名称、掉盘等待原盘恢复秒数（默认 `30s`，快捷选项：`0s 立即切盘` / `30s 等待重连` / `无限等待`）；
  2. 勾选参与本批次的已注册在线 SSD，支持拖拽或上下箭头调整盘优先级；
  3. 点击「分盘预演」调用 `POST /downloads/plan`，实时渲染每块盘将分配多少 `episode`、多少 GB、整组同盘率（%）以及哪些组发生拆分或空间不足缺口；
  4. 确认后点击「创建并启动」，自动跳转至多盘下载监控大屏。

### 3. 页面 3：多盘下载实时监控大屏
- **顶部全局告警条（`DisconnectAlertBanner`）**：
  - 当任一绑定 SSD 处于 `WAITING_RECONNECT` 时，醒目显示盘名、剩余等待倒计时秒数，并提供「立即切到下一块盘」按钮；
  - 当批次处于 `PAUSED_WAIT_DISK` 时，红色常驻提示插入新 SSD 后点击「恢复并重分配」。
- **概览 KPI 区**：当前总瞬时速率（`MB/s`，带 `400 MB/s` 目标刻度参考）、已完成 / 总条数（另注空目录跳过数、失败数）、已写字节 / 预估字节、预计剩余时间 ETA。
- **多盘状态卡片网格**：每块 SSD 一张卡片，展示备注名、挂载点、在线状态标签、瞬时 `MB/s`、活跃流数、剩余空间与预留警戒条，支持按指定盘独立「暂停 / 恢复工作」（暂停仅停该盘并保留队列，不影响其他盘）。
- **实时热调优抽屉（`LiveTuningDrawer`）**：支持一键预设、运行中零中断热更新单盘并发 Episode 数、大小文件并发槽与分流阈值、逐文件 `f.Sync()` 开关以及各盘大文件并发流数（`1~16`）。
- **底部明细表**：按状态（全部 / 进行中 / 已完成 / 空目录跳过 / 失败）、所属 SSD、`task_group` 过滤；支持一键「重试失败项」。

### 4. 页面 4：跨平台磁盘管理与测速
- 展示已注册 SSD 列表：UUID 短码、备注名、挂载点、在线状态、总容量 / 剩余 / 安全预留水位、单盘并发流数、最近一次顺序写测速值（`< 100 MB/s` 标橙提醒检查 USB3 线缆或接口）。
- 「扫描挂载盘」弹窗列出操作系统探测到的全部卷，系统盘（Windows `C:\` / Linux `/` 等）默认锁死禁止勾选。
- 支持一键「顺序写测速」与「手动添加目录路径」。

### 5. 页面 5：PG 核查中心与系统设置
- **PG 核查中心**（Tab 1）：
  - 并列展示银河2.2 (`minio_galbot_scene_task_jobs_check`) 与 银河2.1 (`minio_kupasi_scene_task_check`) 当前 `normal` / `missing_mcap` / `missing_video` / `partial_other` / `empty` / `error` 状态统计；
  - 启动核查表单：选择数据集、模式（增量 / 超期复检 / 强制重刷）、时间范围、并发数（默认 12）、是否重试历史 error、银河2.1 可选是否包含 `del_flag=1`；
  - 运行中核查任务实时进度条（通过同一条 SSE `active_check` 驱动）与「优雅停止」按钮。
- **系统设置**（Tab 2）：
  - PG 连接配置 + 一键连通性测试；
  - MinIO 连接配置 + 一键测试并展示可见桶列表；
  - 全局下载调优（支持「仅热更新下载参数」零连接抖动保存，涵盖单盘并发 Episode 数、大小文件独立并发槽与分流阈值、逐文件 `f.Sync()` 开关、默认单盘并发 `1~16`、多 Range 分段开关与掉盘等待秒数，所有参数均附带中文说明与生效时机标签）。

---

## 三、强类型 TypeScript 接口与防重渲染性能要点

### 1. 前端强类型定义示例（`web/src/types/query.ts`）
```ts
/** SQL 预览列定义元数据 */
export interface SqlPreviewColumn {
  /** 列名称 */
  name: string;
  /** PG 字段类型名称 */
  data_type: string;
  /** 契约角色标识 */
  contract_role: string;
}

/** SQL 预览单个单元格值 */
export interface SqlPreviewCell {
  /** 是否为 SQL NULL */
  is_null: boolean;
  /** 格式化显示文本 */
  text: string;
}

/** SQL 流式配额截断配置（0 表示不限制） */
export interface QuotaOptions {
  /** 最大累计字节数 */
  max_total_bytes: number;
  /** 最大累计时长秒数 */
  max_total_duration_sec: number;
  /** 最大条数 */
  max_row_count: number;
  /** 是否跳过空路径记录 */
  skip_empty_path: boolean;
}
```

### 2. 高频遥测防卡顿规范
- **单一 SSE 连接**：在 `App.tsx` 顶层仅维护一个 `EventSource('/api/v1/telemetry/stream')` 实例，断线后指数退避自动重连（`1s -> 2s -> 5s`）。
- **细粒度 Zustand 选择器**：各 `DiskStatusCard` 使用 `useTelemetryStore((s) => s.diskByUuid[uuid])` 精确订阅单盘对象，避免 `500ms` 遥测帧刷新导致整个监控页面或 SQL 编辑器重渲染。
- **大表虚拟滚动**：`PreviewResultGrid` 与 `RunItemsTable` 超过 100 行时使用 `@tanstack/react-virtual` 固定行高虚拟滚动，保持浏览器内存与帧率稳定。
- **视觉规范**：使用等宽数字字体（`font-variant-numeric: tabular-nums`）展示速率、字节大小、进度与时长，防止每秒数值变化引发文字左右抖动。

---

## 四、Modern Web Guidance 前端工程规范（Baseline 2024+）

参考 Google Chrome 官方 [Modern Web Guidance](https://developer.chrome.com/docs/modern-web-guidance)（MWG 1.0），本项目前端代码审查、组件新增与迭代重构必须遵循以下 5 项平台工程基线：

### 1. Baseline 兼容目标与原生优先
- **Baseline 目标**：本项目定位为桌面端运维控制台，Baseline 目标为 **Baseline 2024+（现代 Chromium / Edge / Firefox / Safari）**。
- **平台原生优先**：能用标准 HTML/CSS/Web Platform API 实现的交互与布局，不额外引入重型 JS 依赖或手写脆弱的事件兼容层；引入 Newly Available 特性时必须保留无损渐进增强或降级路径。

### 2. 性能、包体积与缓存策略（Performance / INP / LCP）
- **按页代码分割**：`App.tsx` 中各业务页面使用 `React.lazy` + `<Suspense>` 懒加载，避免首屏一次性加载 CodeMirror 6 等大型模块。
- **容器尺寸监听**：自适应面板优先使用原生 `ResizeObserver`（配合 `requestAnimationFrame` 合并重排），禁止仅靠 `window.addEventListener('resize')`（侧栏折叠不会触发 `window.resize`）。
- **静态资源缓存与 bfcache**：`internal/webembed/embed.go` 对带内容哈希的 `/assets/*` 返回 `Cache-Control: public, max-age=31536000, immutable`；对 `index.html` 与 SPA 回退返回 `Cache-Control: no-cache`（**严禁使用 `no-store`**，以保留浏览器前进/后退缓存 bfcache）。

### 3. 可访问性与原生 HTML 语义（Accessibility）
- **原生交互元素**：所有可点击的列表项、插入操作、图标按钮必须使用原生 `<button type="button">`（或 Ant Design `<Button>`），禁止使用无键盘支持的 `<div onClick>` / `<span onClick>`；纯图标按钮必须补充 `aria-label`。
- **地标与标题层级**：页面必须提供跳至主内容的 Skip Link（`#main-content`）、规范的 `<main>` 地标与真实 `<h1>` 标题（禁止用 `<span>`/`<div>` 伪装主标题）。
- **虚拟表格 ARIA 语义**：`VirtualDataTable` 等基于 `<div>` 的虚拟滚动表必须声明 `role="table"`、`role="rowgroup"`、`role="row"`、`role="columnheader"`、`role="cell"` 以及 `aria-rowcount` / `aria-rowindex`。
- **焦点可见性与减弱动效**：全局样式必须提供高对比度 `:focus-visible` 焦点轮廓（与相邻背景对比度 ≥ 3:1），并在 `@media (prefers-reduced-motion: reduce)` 下关闭非必要过渡动画；动态状态提示区使用 `aria-live="polite"`。

### 4. 用户体验、主题适配与现代 CSS（UX & Visual Design）
- **三态主题系统**：深浅色模式必须支持 **`system`（跟随系统）/ `light` / `dark`** 三态，严禁只提供无法恢复系统默认值的二态开关；同步 `<html data-theme>`、`color-scheme` 与 Ant Design 主题算法，并通过 `matchMedia('(prefers-color-scheme: dark)')` 与 `storage` 事件实现跨标签页实时同步。
- **现代滚动与防布局抖动**：容器内局部滚动使用 `overscroll-behavior: contain` 隔离滚轮链，搭配 `scrollbar-gutter: stable` 与语义化 CSS 变量，避免暗色模式失效或滚动条出现引发布局偏移（CLS）。
- **表单空值与异步状态同步**：表单提交前所有可选字符串字段统一采用 `(val ?? '').trim()` 防御 `undefined`；SSE 驱动的监控页在任务脱离活跃列表时必须自动重拉持久化详情，避免界面停留在过期状态。

### 5. 安全基线（Security）
- **DOM XSS 防御**：严禁使用 `innerHTML`、`outerHTML` 与 `dangerouslySetInnerHTML`；如未来确需渲染外部富文本，须优先采用原生 Sanitizer API 并按需懒加载 `DOMPurify` 回退。
- **基础安全响应头**：静态资源处理器统一附带 `X-Content-Type-Options: nosniff`、`Referrer-Policy: same-origin`、`X-Frame-Options: SAMEORIGIN`。

