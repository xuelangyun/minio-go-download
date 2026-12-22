# 06 React 前端页面与组件规范

本册定义基于 React `18` + TypeScript `5` + Vite `5` + Ant Design `5` + CodeMirror `6` + TanStack Table/Virtual + Zustand 的前端工程规范，所有界面文案使用简体中文，面向局域网高速运维与高密度数据筛选场景设计。

---

## 一、前端工程目录与业务模块划分

```text
web/src/
├── main.tsx                           # 入口：挂载 Ant Design ConfigProvider (zhCN)
├── App.tsx                            # 侧栏/顶栏统一导航骨架与 SSE 全局连接初始化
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
    │   ├── SpeedTrendChart.tsx        # ECharts 实时总速率与单盘速率折线（最近 60 秒）
    │   ├── DiskStatusCard.tsx         # 单盘速率、剩余水位、在线状态、立即切盘/重连按钮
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
- **实时速率曲线**：保留最近 120 个采样点（60 秒窗口），总速率与各盘曲线同图展示，便于直观观察是否某块 SSD 掉速或触及 USB2.0 瓶颈。
- **多盘状态卡片网格**：每块 SSD 一张卡片，展示备注名、挂载点、在线状态标签、瞬时 `MB/s`、并发活跃文件数、剩余空间与 `5GB` 预留警戒条。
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
  - 全局下载调优（默认预留空间、默认单盘并发、单大文件多 Range 分段开关与分片数、默认掉盘等待秒数）。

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
