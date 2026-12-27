# MinIO 下载存储与内核 I/O 性能排查与优化总结

## 存储与总线 I/O 架构特征

| 维度 | 物理与文件系统特征 | 对读写吞吐的关键影响 |
| --- | --- | --- |
| 源端对象存储（28 块 SATA HDD） | 16TB 企业盘，划分为 `data1~14` 与 `data15~28` 两组 `14 盘 EC:2` 纠删码池，ext4 挂载（`noatime`）；单盘已用 `89% ~ 90%`（`12.5 TB / 14.7 TB`） | `.mcap` 约占数据字节 `90%`，单分片 `part.N` 约 `8.74 MB` 且走内核 VFS 缓冲读；高水位下大量对象位于机械盘内圈慢速磁道，读性能受组内最慢盘尾延迟制约 |
| 内置阵列卡与背板 | 无板载缓存（`0 MB` DRAM）的 `SAS3408`（`RAID 530-8i`）JBOD 直通模式，双 `4 × 12Gb/s` 背板（`EID 64` 挂载 5 块目标盘 + 7 块源盘，`EID 65` 挂载其余源盘） | 控制器硬限制 `max_hw_sectors_kb=256`（读写均受限于驱动上限）；34 块盘同卡并发共享中断与拆包能力；盘体写缓存开启且支持 `FUA=1` |
| 外置 USB 通道 | 主板 `Intel C620 xHCI` 4 个独立根端口直连 `USB 3.0 UAS`（`5000M`），单设备单通道无 Hub 争抢 | 桥接层暴露 `max_hw_sectors_kb=512`（同样吞吐下写 IOPS 仅为内置 SAS3 的约一半），默认 `nr_requests=60`、`fua=0`（日志提交退化为显式全盘 `FLUSH`） |
| 目标盘文件系统 | XFS（18TB/20TB 划分 `17` 个物理 Allocation Group，每 AG 约 `1.06 TB`）；外置 SSD 使用内核原生 `exfat`（旧方案 `ntfs-3g` 为用户态 FUSE） | 并发新建多个 Episode 目录会分散到盘面不同 AG，易引发磁头跨数 TB 寻道；默认挂载 `relatime` 与 `logbsize=32k` 会增加元数据写开销 |
| 内存与页缓存拓扑 | 双路 NUMA 节点，总内存约 `251 GiB` | 一次性流式读取大量 `.mcap` 会囤积 `150+ GiB` 页缓存；默认 `vm.min_free_kbytes=90112` 与 `vm.vfs_cache_pressure=100` 易冲刷 `dentry`/`inode` 并触发同步直接回收停顿 |

## 全链路 I/O 瓶颈排查与优化效果汇总

| 问题现象 | 根因定位 | 对应改进方法 | 实测效果 |
| --- | --- | --- | --- |
| 三块 18TB HDD 单盘仅 `80 ~ 128 MB/s`，总速率约 `277 MB/s` | 目录与文件全串行引发断流气泡；单文件预读队列被锁在 `160 MB`；唯一写盘协程内同步执行 `SYNC_FILE_RANGE_WAIT_BEFORE\|WAIT_AFTER` 阻塞；顺序写调用 `fallocate` 触发 XFS `unwritten extent` 转换寻道 | 将页缓存等待与释放卸载至后台异步协程（[writeback_linux.go](file:///d:/go-download/internal/disk/writeback_linux.go)）；Linux 顺序流跳过 `fallocate`（[prealloc_linux.go](file:///d:/go-download/internal/disk/prealloc_linux.go)）；动态放大单文件预读深度（[serial_writer.go](file:///d:/go-download/internal/downloader/serial_writer.go)）；调整 `disk_mem_buffer_mb=1536`、`serial_flush_chunk_mb=64`、`write_buffer_bytes=16MB` | 缓冲突破 `160 MB` 上限（达 `504 ~ 528 MB`），三盘均速由 **`276.9 MB/s`** 升至 **`450 ~ 453 MB/s`**（`+62%`） |
| 并发调大后仍徘徊在 `445 ~ 480 MB/s`，目标盘繁忙度仅 `52% ~ 58%` | 28 块 MinIO 源盘默认 `read_ahead_kb=128`，平均读块仅 `93 KB`，高并发引发频繁随机寻道 | 对 28 块源盘开展在线 `read_ahead_kb` A/B 测试，先调至 `1024 KB` 验证收益 | 目标盘物理实写从 **`411.0 MB/s`** 升至 **`626.9 MB/s`**（`+52.5%`），源盘平均读块从 `93 KB` 升至 `165 ~ 177 KB` |
| 外置 NTFS 移动固态仅 `32 ~ 41 MB/s`，停机排空脏页耗时长达十余分钟 | 内核无内核态 `ntfs3` 模块，退化至用户态 FUSE `ntfs-3g`（4KB 拆包写、高 CPU 占用、未带 `big_writes`/`noatime`）且无脏页硬上限，停机前积压约 `25 GB` 脏页 | 重挂 `rw,noatime,big_writes,delay_mtime=60,allow_other`；限制 `bdi/*fuseblk*` 的 `max_ratio=1`、`strict_limit=1`；`serial_write_mode` 改为 `"auto"`（SSD 直写） | 消除 FUSE 脏页无上限积压；裸盘直读验证 USB 3.0 链路达 `443 MB/s`；改用内核原生 `exfat` 后稳态无缓冲直写达 `105 ~ 130.4 MB/s` |
| 三块 HDD 多目录交错写寻道、偶发 FLUSH 阻塞及全局回收队头阻塞隐患 | 并发目录分散在 `17` 个 XFS AG，FIFO 队列每 `64 MB` 切盘并穿插跨目录小文件；`32 MiB` 回写滑窗偏小；全局固定回收协程存在慢盘阻塞快盘风险 | 目标 XFS 启用 `noatime,nodiratime`（保留 `wbt_lat_usec=75000`）；按设备 `st_dev` 隔离后台回收协程（[writeback_evict.go](file:///d:/go-download/internal/disk/writeback_evict.go)）；串行写增加同超大文件与同目录粘性亲和调度并扩大回写滑窗至 `128 MiB`（[serial_writer.go](file:///d:/go-download/internal/downloader/serial_writer.go)） | 3 盘 HDD 稳态由 **`480 ~ 491 MB/s`** 升至 **`561.0 MB/s`**（叠加 SSD 总下载达 `666 MB/s`）；采样期 `0` 次 FLUSH 阻塞；缓冲水位由 `53% ~ 72%` 降至 `13% ~ 34%` |
| 5 盘拓扑下总实写仅 `651.5 MB/s`，HDD 断流率 `13% ~ 39%`，SSD 仅 `49 ~ 88 MB/s` | MinIO `.mcap` 单分片 `part.N` 为 `8.74 MB`，`read_ahead_kb=1024` 单分片需 9 次往返寻道；`mq-deadline` 默认 `fifo_batch=16`、`read_expire=500ms` 频繁打断连续读；目标盘并发偏低 | 源盘调优为 `read_ahead_kb=4096`、`fifo_batch=32`、`read_expire=1500`；目标盘启用 `noatime,nodiratime`；HDD 并发提至 `6`、SSD 提至 `8` | 整机物理实写由 **`651.5 MB/s`** 升至 **`808.6 MB/s`**（`+24.1%`），`ra_ratio=1.006` 零读放大；4 块 HDD 断流率全部降至 **`0.0%`**，SSD 升至 `130.4 MB/s` |
| 列目录占用并发槽位、小文件队头阻塞及 HTTP 代理协程开销 | 占槽后才同步列举对象；单循环同步派发使小文件等待大文件信号量；`Client.GetObject` 额外存在中转协程与逐次 `Read` 互斥锁 | 连接池扩容并改用 `minio.Core.GetObject` 原生直读流（[client.go](file:///d:/go-download/internal/minioext/client.go)、[episode_transfer.go](file:///d:/go-download/internal/downloader/episode_transfer.go)）；拆分大小文件双协程并行派发；新增异步预列举流水线（[episode_prefetch.go](file:///d:/go-download/internal/downloader/episode_prefetch.go)）；放宽单盘目录并发上限至 `16` | 单块空盘外圈顺写速率由 **`163.7 MB/s`** 升至 **`217.9 MB/s`**（`+33.1%`），物理实写 **`222.4 MB/s`**、`w_await=6.5ms`、断流率 `0.0%` |
| 扩展至 9 盘后新增盘断流 `55% ~ 84%`，内置盘队列受限且内核频繁同步直接回收 | 新增盘默认 `max_concurrency=1` 导致串行写池饥饿；内置 `SAS3408` 盘 `wbt_lat_usec=75000` 降档压制在途写（`wb_background=4`）；USB 盘 `nr_requests=60`；一次性页缓存冲刷目录缓存并触发 `131,760` 次 `allocstall` | 对齐 9 盘 `max_concurrency=6`；目标盘放宽 `wbt_lat_usec=250000`（保持开启）与 `fifo_batch=64`，USB 盘 `nr_requests=128`；源盘 `fifo_batch` 调为 `48`（`12 MB` 单批完整覆盖 `8.74 MB` 分片）；`sysctl` 调整 `min_free_kbytes=1048576`、`watermark_scale_factor=50`、`vfs_cache_pressure=15` | 20s 稳态 `allocstall` 降至 **`0`**、源盘读放大降至 **`1.004`**；9 盘总物理实写稳定在 **`1,192 ~ 1,283 MiB/s`**（持续均速约 `1.20 GiB/s`），触及 28 块机械源盘总供数天花板 |
| 单盘写满收尾后总吞吐跌至 `1,056 MiB/s`，伴随 `ListObjects` 45s 超时及空闲盘保留缓冲内存 | 活跃盘 `9→8` 减少总拉流槽位，剩余 8 盘出现 `20% ~ 40%` 断流；MinIO `data15~28` 组偏斜繁忙（`80% ~ 89%`、`r_await 100 ~ 324 ms`）；`ep=3` 叠加后台预列举加重元数据随机寻道；写完任务的空闲 `ONLINE` 盘未释放 `freeSlabs`，内存红线分母计入了历史离线盘 | 源码改进：[disk_worker.go](file:///d:/go-download/internal/downloader/disk_worker.go) 空闲无任务盘自动回收 `SerialDiskWriter` 缓冲池、机械盘预列举并发由 `2` 降至 `1` 并收敛前瞻窗口；[manager.go](file:///d:/go-download/internal/downloader/manager.go) 内存红线仅统计活跃盘；[episode_transfer.go](file:///d:/go-download/internal/downloader/episode_transfer.go) 对未命中预列举的前缀增加退避重试 | 消除空闲盘无谓占内存与小内存机器配额稀释隐患，减半机械盘后台目录元数据寻道并发，提升高延迟源盘下前缀列举抗抖动能力 |

## 关键子系统 I/O 深度结论

### 源盘预读与 `mq-deadline` A/B 实测

| `read_ahead_kb` | 源盘 `fifo_batch` / `read_expire` | 目标盘总物理实写 | 源盘总读 | 源盘平均读块 | 源盘平均 `%util` | 源盘平均 `r_await` | 读放大 `read_bytes/rchar` |
| --- | --- | --- | --- | --- | --- | --- | --- |
| `128 KB`（默认） | `16` / `500 ms` | `411.0 MB/s`（3 盘） | `400.2 MB/s` | `93 KB` | `38.1%` | `18.1 ms` | - |
| `512 KB` | `16` / `500 ms` | `587.1 MB/s`（3 盘） | `713.7 MB/s` | `177 KB` | `42.9%` | `32.0 ms` | - |
| `1024 KB` | `16` / `500 ms` | `651.5 MB/s`（5 盘） | `665.2 MB/s` | `132 KB` | `73.1%` | `50.9 ms` | - |
| `2048 KB` | `32` / `1500 ms` | `724.4 MB/s`（5 盘） | `672.9 MB/s` | `139 KB` | `76.4%` | `48.6 ms` | - |
| **`4096 KB`（推荐）** | **`32 ~ 48` / `1500 ms`** | **`808.6 MB/s`（5 盘）/ `1.20+ GiB/s`（9 盘）** | **`791.7 ~ 1313.8 MB/s`** | **`151 ~ 186 KB`** | **`77.7% ~ 81.5%`** | **`59.9 ~ 101.4 ms`** | **`1.004 ~ 1.006`** |
| `8192 KB`（回退） | `32` / `1500 ms` | `718.7 MB/s`（5 盘） | `743.9 MB/s` | `140 KB` | `79.0%` | `62.8 ms` | - |

- **分片对齐原则**：`14 盘 EC:2` 下 `.mcap` 单分片为 `8.74 MB`（`35` 个 `256 KB` 请求），`fifo_batch=32`（`8 MB`）会截断分片末尾 `3` 个请求，调至 `48`（`12 MB`）可单批扫完完整分片。
- **纠删码组偏斜与尾延迟**：两组 `14 盘 EC:2` 盘面均已用 `89% ~ 90%`（内圈慢速区），实测热点集中在 `data15~28` 组（繁忙度 `80% ~ 88.8%`、`r_await 100 ~ 150 ms`、极值 `324.3 ms`），而 `data1~14` 组仅 `43% ~ 49%`（`r_await 25 ~ 36 ms`）。因每次纠删码读取受最慢分片拖累，源盘整体读吞吐天花板锁定在约 `1.20 ~ 1.30 GiB/s`。

### 控制器限制、背板共享与 `FUA` 刷盘实测

- **`max_hw_sectors_kb=256` 对读与写的影响**：`SAS3408`（JBOD）对卡上全部 34 块盘（含 28 块源盘与 5 块内置目标盘）统一暴露 `256 KB` 上限。源盘读靠 28 盘并联摊薄（单盘约 `45 MiB/s`）未直接受限；内置目标盘在 5 盘时期也能跑出 `174 ~ 218 MiB/s`，扩展至 9 盘后单盘均值自然按源端总供数 `÷ 9` 分摊至 `~135 MiB/s`。
- **`FUA=1` 与 USB 显式 `FLUSH` 耗时几乎一致**：核查 `/proc/diskstats` 刷盘计数，内置 `SAS` 盘（`fua=1`）写入 `13.17 TB` 触发 `8,359` 次刷盘、耗时 `728s`（占总繁忙时间 **`1.03%`**）；外置 `USB` 盘（`fua=0`，退化为显式 `PREFLUSH/POSTFLUSH`）写入 `14.44 TB` 触发 `14,062` 次刷盘、耗时 `741s`（占总繁忙时间 **`1.22%`**）。严禁为消除 `FUA` 关闭盘体写缓存（否则单盘写入暴跌 `70%+`）。
- **硬件扩展根治方向**：若要彻底消除无缓存阵列卡（`0 MB` DRAM）同时处理 `9,800+ IOPS` 的中断延迟与 `256 KB` 拆包限制，可在维护窗口加装纯 IT 直通 HBA 卡（如 `SAS 9300/9400-8i`，`mpt3sas` 驱动上限 `1024 ~ 4096 KB`）分流目标盘背板，或接入主板闲置原生 `C620 AHCI SATA` 控制器；不建议在无缓存 `RAID 530-8i` 上建单盘 `RAID0`（默认强制 `WriteThrough` 会更慢且丧失直读兼容性）。

### 目标盘自动写入参数与并发策略

- **注册与上线自动调优矩阵**（实现于 [write_tune.go](file:///d:/go-download/internal/disk/write_tune.go)、[write_tune_linux.go](file:///d:/go-download/internal/disk/write_tune_linux.go)），兼容现场裸执行 `mount` 不带参数：

| 识别组合 | 挂载层在线重挂 | `scheduler` | `fifo_batch` | `wbt_lat_usec` | `nr_requests` | `max_sectors_kb` |
| --- | --- | --- | --- | --- | --- | --- |
| `HDD` + `SAS-SATA` | 补齐 `noatime,nodiratime` | 切至 `mq-deadline` | `<64` 升至 `64` | `>0` 且 `<250000` 调至 `250000` | `<256` 升至 `256` | `min(1024, max_hw_sectors_kb)` |
| `HDD` + `USB` | 补齐 `noatime,nodiratime` | 切至 `mq-deadline` | `<64` 升至 `64` | `>0` 且 `<250000` 调至 `250000` | `<128` 升至 `128` | 保持驱动协商值不动 |
| `SSD` + `NVMe`/`SAS-SATA` | 补齐 `noatime,nodiratime` | 保持原值 | 保持原值 | `>0` 且 `<20000` 调至 `20000` | `<256` 升至 `256` | `min(1024, max_hw_sectors_kb)` |
| `SSD` + `USB` | 补齐 `noatime,nodiratime` | 保持原值 | 保持原值 | `>0` 且 `<20000` 调至 `20000` | `<128` 升至 `128` | 保持驱动协商值不动 |

- **串行写缓冲与目录并发建议**：
  - 启用 `serial_write_mode="auto"` 时，机械盘注册默认并发应与 `default_disk_concurrency`（推荐 `6`）一致，避免单流饿死。
  - 当源盘已处 `80%+` 高水位与高延迟区时，推荐将 `episode_concurrency_per_disk` 控制在 **`2`**，既避免目标机械盘跨 XFS AG 频繁寻道，也避免压垮源盘导致 `ListObjects` 45s 超时空占槽位。
  - `DiskMemPool` 空闲 `ONLINE` 盘在队列排空后自动回收 `freeSlabs`，内存安全红线仅按当前真实活跃消费盘数折算。

### 已验证的负向调优避坑清单

- **禁止将目标机械盘 `wbt_lat_usec` 设为 `0`**：关闭 WBT 后，`64 MB` 异步突发写会瞬间灌满 32 槽硬件队列，导致 `w_await` 从 `7 ms` 飙升至 `327 ms` 且吞吐反降。
- **不要将 MinIO 源盘 `read_ahead_kb` 盲目设为 `8192`**：高于 `4096 KB` 后在多流随机交错读下吞吐反降且平均读延迟恶化。
- **不要在高水位源盘下盲目拉高 `episode_concurrency_per_disk`**：`ep=3` 相比 `ep=2` 在高水位源盘上使 `ListObjects` 45s 超时频次明显上升，反而拉低有效传输流数。
- **不要在无内核 `ntfs3` 的 Linux 5.14 上使用 `ntfs-3g`（FUSE）写高速大文件**：优先使用内核原生 `exfat`、`xfs` 或 `ext4`。

## I/O 在线调优与参考命令

### MinIO 28 块源盘预读与电梯参数（排除 PG 盘）

```bash
DEVS=$(findmnt -rn -o TARGET,SOURCE | awk '$1 ~ /^\/mnt\/minio\/data([1-9]|1[0-9]|2[0-8])$/ {print $2}' | sed 's|^/dev/||; s|[0-9]*$||' | sort -u)
for d in $DEVS; do
  echo 4096 > /sys/block/$d/queue/read_ahead_kb
  echo 48 > /sys/block/$d/queue/iosched/fifo_batch
  echo 1500 > /sys/block/$d/queue/iosched/read_expire
done
```

### 目标盘在线挂载与块层队列参数

```bash
# 在线无中断补齐 noatime,nodiratime（新盘卸载重挂 XFS 时可额外加 logbufs=8,logbsize=256k 降低日志 FUA 频次）
for m in /mnt/temdata*; do
  mountpoint -q "$m" && mount -o remount,noatime,nodiratime "$m"
done

# 仅针对目标盘调整（保持 wbt_lat_usec 开启，USB 盘 nr_requests=128，内置盘保持 256）
for d in <TGT_DEV_LIST>; do
  echo 250000 > /sys/block/$d/queue/wbt_lat_usec
  echo 64 > /sys/block/$d/queue/iosched/fifo_batch
done
```

### 内核 VFS 缓存与内存回收水位

```bash
sysctl -w vm.min_free_kbytes=1048576
sysctl -w vm.watermark_scale_factor=50
sysctl -w vm.vfs_cache_pressure=15
```

### FUSE `ntfs-3g` 脏页限流（仅兜底使用）

```bash
ntfs-3g /dev/<PART> /mnt/<DIR> -o rw,noatime,big_writes,delay_mtime=60,allow_other
for b in /sys/class/bdi/*fuseblk*; do
  echo 1 > "$b/max_ratio"
  echo 1 > "$b/strict_limit"
done
```

### 持久化参考（按磁盘型号匹配，避免误伤其他盘）

```bash
cat << 'EOF' > /etc/udev/rules.d/99-minio-readahead.rules
ACTION=="add|change", KERNEL=="sd[a-z]*", ENV{DEVTYPE}=="disk", ATTRS{model}=="MG08ACA16TE*", ATTR{queue/read_ahead_kb}="4096"
EOF
udevadm control --reload-rules && udevadm trigger --subsystem-match=block --action=change

# 新 XFS 目标机械盘挂载推荐（需在初次挂载时指定 logbsize=256k）
mount -t xfs -o noatime,nodiratime,logbufs=8,logbsize=256k /dev/<PART> /mnt/<DIR>
```

## AI 快速定位与排查锚点

### 服务端拓扑与安全红线

- **核心进程与路径**：服务端地址 `10.20.100.10`，运行目录 `/opt/700-go`，二进制进程名 `minio-downloader-linux-amd64`（HTTP API 监听 `http://127.0.0.1:8080`，SQLite 位于 `/opt/700-go/downloader.db`）；同机 MinIO 进程名 `minio`（监听 `127.0.0.1:9000`，源盘挂载点 `/mnt/minio/data1..28`）；目标下载盘挂载前缀 `/mnt/temdata*`。
- **关键隔离红线**：
  - `/mnt/minio/data29` 是 PostgreSQL 数据库盘（绝非 MinIO 源盘），调整源盘 `read_ahead_kb` 或调度器时必须严格只匹配 `data1..28`。
  - 重启或热插拔后 `/dev/sdX` 盘符会漂移，排查与调优脚本必须通过 `findmnt -rn -o TARGET,SOURCE` 或 `/sys/dev/block/<major>:<minor>` 动态回溯物理整盘，严禁硬编码 `/dev/sdX`。
  - 远程排查统一使用 `python3 - << 'PYEOF'` 内存标准输入执行，严禁在 `/opt/700-go` 或 `/tmp` 留存脚本或临时文件；SQLite 为 WAL 模式，查询批次与失败明细优先走只读 HTTP API。
- **总线、控制器与调试节点**：
  - 内置阵列卡：`0000:5e:00.0` `RAID 530-8i`（`SAS3408`，`megaraid_sas` 驱动，`0 MB` 缓存，只读拓扑命令 `/opt/MegaRAID/storcli/storcli64 /c0/eall show`），`EID 64`（12 盘背板 `Port 0-3 x4 12Gb/s`）与 `EID 65`（24 盘背板 `Port 4-7 x4 12Gb/s`）。
  - 外置 USB 控制器：`0000:00:14.0` `Intel C620 xHCI`（`Bus 002`，`uas 5000M`），用 `lsusb -tv` 核验各盘是否直连独立根端口而非共享 Hub。
  - 主板闲置原生 SATA 控制器：`0000:00:17.0` / `0000:00:11.5`（`ahci`）。
  - 内核 WBT 实时配额路径：`/sys/kernel/debug/block/<dev>/rqos/wbt`（关注 `wb_background`、`wb_normal`、`inflight`）。

### 源码核心 I/O 模块索引

| 模块文件 | 核心符号 | 职责与排查关注点 |
| --- | --- | --- |
| [disk_worker.go](file:///d:/go-download/internal/downloader/disk_worker.go) | `DiskWorker`、`acquireSerialWriter`、`releaseSerialWriterIfIdle`、`isActiveBufferConsumer`、`prefetchWorkerCount`、`feedPrefetcher`、`SampleTelemetry` | 单盘并发信号量（`episodeSem`/`largeFileSem`/`smallFileSem`）、空闲盘缓冲自动回收、HDD/SSD 预列举并发与前瞻窗口 |
| [manager.go](file:///d:/go-download/internal/downloader/manager.go) | `activeRun.activeBufferDiskCount`、`startRunByID`、`attachNewDisksAndReassign`、`reassignItemsFromDisk` | 活跃缓冲盘分母折算、运行中加盘、满盘溢出改派 |
| [serial_writer.go](file:///d:/go-download/internal/downloader/serial_writer.go) | `DiskMemPool`、`SerialDiskWriter`、`clampDiskBufferBytes`、`effectiveFlushSlabs`、`effectiveMaxInFlightChunks`、`popNextAffineJob`、`serialAffinityGroup` | `4 MiB` Slab 与小文件双轨有界内存池、防死锁早刷、同超大文件与同 Episode 目录 XFS AG 粘性调度 |
| [episode_transfer.go](file:///d:/go-download/internal/downloader/episode_transfer.go) | `TransferEpisodeAtomic`、`openMinioObjectStream`、`ListEpisodeRemoteObjects`、`listEpisodeRemoteObjectsWithRetry` | `minio.Core.GetObject` 直读无锁流、大小文件双协程并行派发、未命中预取列举退避重试、`.staging` 原子 `Rename` |
| [episode_prefetch.go](file:///d:/go-download/internal/downloader/episode_prefetch.go) | `episodePrefetcher` | 后台有界单飞 `ListObjectsV2` 预取缓存（失败不缓存，自动回退同步重试） |
| [client.go](file:///d:/go-download/internal/minioext/client.go) | `NewClient`、`Core` | 高并发 HTTP 连接池（`512/256/256`） |
| [writeback_linux.go](file:///d:/go-download/internal/disk/writeback_linux.go)、[writeback_evict.go](file:///d:/go-download/internal/disk/writeback_evict.go) | `FileWriteback`、`SerialWritebackWindowBytes`、`evictDispatcher` | `128 MiB` `SYNC_FILE_RANGE_WRITE` 非阻塞回写；按 `st_dev` 物理盘隔离后台 `SYNC_FILE_RANGE_WAIT_BEFORE` + `FADV_DONTNEED` 页缓存回收 |
| [prealloc_linux.go](file:///d:/go-download/internal/disk/prealloc_linux.go) | `PreallocateSequentialFile` | Linux 顺序写跳过 `fallocate`，规避 XFS `unwritten extent` 转换寻道 |
| [write_tune.go](file:///d:/go-download/internal/disk/write_tune.go)、[write_tune_linux.go](file:///d:/go-download/internal/disk/write_tune_linux.go)、[manager.go](file:///d:/go-download/internal/disk/manager.go) | `OptimizeDiskWriteParams`、`TuneBlockQueueDir`、`RecommendedDiskConcurrency`、`EnsureMountWriteOptimized` | 裸 `mount` 注册/上线自动补齐 `noatime,nodiratime`、按介质/总线分档调块队列及默认并发推导 |
| [iostat_linux.go](file:///d:/go-download/internal/disk/iostat_linux.go)、[benchmark.go](file:///d:/go-download/internal/disk/benchmark.go) | `readMountBlockStat`、`BenchmarkDisksConcurrent` | `/sys/block/<dev>/stat` 实时块设备 IO 采样与 `O_DIRECT` 多盘同步并发顺序写测速 |

### 只读诊断 API 与统计陷阱

- `GET /api/v1/settings`：读取 `download_tuning`（核查 `default_disk_concurrency`、`episode_concurrency_per_disk`、`small_file_concurrency`、`serial_write_mode`、`disk_mem_buffer_mb`、`serial_flush_chunk_mb`）。
- `GET /api/v1/disks`：读取目标盘 `online`、`enabled`、`max_concurrency`、`usable_bytes`、实时 `io` 与 `write_tuning`。
- `GET /api/v1/downloads/runs` 与 `GET /api/v1/downloads/runs/<run_id>/items?status=FAILED&page=1&page_size=10`：查看批次状态与失败明细（注意路径含 `/downloads` 前缀，不是 `/api/v1/runs`）。
- `GET /api/v1/telemetry/stream`：500ms SSE 遥测流。**聚合统计陷阱**：同挂载点换过满盘后，`active_runs[].disks[]` 会同时保留历史 `OFFLINE`/`FULL` 的旧 `disk_uuid` 与当前 `ONLINE` 的新 `disk_uuid`，统计实时速率、缓冲水位和断流率时**必须过滤 `runtime_state == "ONLINE"` 或按 `disk_uuid` 分组**，切勿直接按 `mount_point` 平均。

### 四类典型 I/O 瓶颈判定矩阵

| 瓶颈类型 | 关键判据 | 首选处置方向 |
| --- | --- | --- |
| 目标盘供数饥饿（拉流不足） | 目标盘 `%util < 65%`、`zero_pend_pct >= 20%`、`buf_used_mb` 低位、源盘平均 `%util < 70%` | 检查 `max_concurrency` 是否偏低（如仍为 `1`）、是否刚写完停盘导致总拉流通道减少、或源端 `ListObjects` 超时空占槽位 |
| 目标盘物理写满载（寻道/桥接） | 目标盘 `%util >= 85%`、`zero_pend_pct ≈ 0%`、`buf_used_mb` 高位（`> 60%`）、源盘平均 `%util < 70%` | 检查 `noatime,nodiratime`、`wbt_lat_usec`（是否误降档至 `wb_background=4` 或误设 `0`）、`fifo_batch=64`、降低 `episode_concurrency_per_disk` 减少跨 XFS AG 寻道 |
| MinIO 源盘纠删码组触顶或偏斜 | 源盘平均 `%util >= 78%` 或单组（如 `data15~28`）`>= 85%`、`r_await >= 70 ~ 150 ms`（极值 `> 200 ms`）、目标盘普遍低水位断流 | 核查 `read_ahead_kb=4096`、`fifo_batch=48`、`read_expire=1500`、`ra_ratio` 是否接近 `1.00`；收敛 `episode_concurrency_per_disk` 至 `2` 止住 `ListObjects` 45s 超时 |
| 内核回收抖动或 FUSE 脏页失控 | `/proc/vmstat` 的 `allocstall_movable`/`pgscan_direct` 持续增长，或 `Dirty` 数 GB 以上且 `ntfs-3g` 进程高 CPU | 在线调整 `vm.min_free_kbytes=1048576`、`vm.watermark_scale_factor=50`、`vm.vfs_cache_pressure=15`；FUSE 限流 `bdi/*fuseblk*` 或改用原生 `exfat`/`xfs` |

### 零残留 15 秒联合采样只读脚本模板

通过 SSH 执行 `python3 - << 'PYEOF'` 传入以下只读脚本，一次采集 SSE 在线盘水位、源盘分纠删码组 `data1..14` 与 `data15..28` 的 `diskstats`、目标盘 `diskstats`、读放大比及 `allocstall` 增量：

```python
import time, os, json, subprocess, urllib.request

def sh(cmd):
    return subprocess.check_output(cmd, shell=True, stderr=subprocess.STDOUT).decode("utf-8", "replace").strip()

def read_proc_io(pid):
    return {k: int(v) for line in open(f"/proc/{pid}/io") for k, v in [line.strip().split(": ")]}

def read_ds():
    out = {}
    for line in open("/proc/diskstats"):
        p = line.split()
        if len(p) >= 14:
            out[p[2]] = tuple(int(p[i]) for i in (3, 5, 6, 7, 9, 10, 12))
    return out

def read_vm():
    keys = {"allocstall_normal", "allocstall_movable", "pgscan_direct"}
    return {ps[0]: int(ps[1]) for l in open("/proc/vmstat") for ps in [l.split()] if len(ps) == 2 and ps[0] in keys}

mp_src = {l.split()[0]: l.split()[1] for l in sh("findmnt -rn -o TARGET,SOURCE").splitlines() if len(l.split()) >= 2}
blk = lambda s: os.path.basename(os.path.realpath(s)).rstrip("0123456789")
g1 = sorted({blk(mp_src[f"/mnt/minio/data{i}"]) for i in range(1, 15) if f"/mnt/minio/data{i}" in mp_src})
g2 = sorted({blk(mp_src[f"/mnt/minio/data{i}"]) for i in range(15, 29) if f"/mnt/minio/data{i}" in mp_src})
tgt = {blk(v): k for k, v in mp_src.items() if k.startswith("/mnt/temdata") and v.startswith("/dev/")}

mpid = sh("pgrep -x minio").split()[0]
dpid = sh("ps -C minio-downloader-linux-amd64 -o pid=").split()[0]
m0, s0, v0, t0 = read_proc_io(mpid), read_ds(), read_vm(), time.time()
DUR = 15.0
tel = {}
req = urllib.request.urlopen("http://127.0.0.1:8080/api/v1/telemetry/stream", timeout=DUR + 10)
while time.time() - t0 < DUR:
    line = req.readline().decode("utf-8", "replace").strip()
    if line.startswith("data:"):
        for r in json.loads(line[5:].strip()).get("active_runs", []):
            for dk in r.get("disks", []):
                if dk.get("runtime_state") == "ONLINE":
                    tel.setdefault(dk["mount_point"], []).append((
                        dk.get("speed_mbps", 0.0),
                        dk.get("serial_pending_jobs", 0),
                        dk.get("buffer_used_bytes", 0) / 1048576.0,
                    ))
req.close()
m1, s1, v1, dt = read_proc_io(mpid), read_ds(), read_vm(), max(time.time() - t0, 0.001)

def grp_stat(devs):
    rows = []
    for b in devs:
        r_ios, r_sec, r_ms, _, _, _, io_ms = [s1[b][i] - s0[b][i] for i in range(7)]
        rows.append((io_ms / (dt * 10.0), (r_ms / r_ios) if r_ios else 0.0, r_sec * 512 / dt / 1048576.0))
    return {
        "n": len(rows),
        "r_mb": round(sum(x[2] for x in rows), 1),
        "avg_util": round(sum(x[0] for x in rows) / max(len(rows), 1), 1),
        "max_util": round(max((x[0] for x in rows), default=0.0), 1),
        "avg_r_await": round(sum(x[1] for x in rows) / max(len(rows), 1), 1),
    }

m_rc = (m1["rchar"] - m0["rchar"]) / dt / 1048576.0
m_rb = (m1["read_bytes"] - m0["read_bytes"]) / dt / 1048576.0
print("MINIO_RA:", {"rchar": round(m_rc, 1), "read_bytes": round(m_rb, 1), "ra_ratio": round(m_rb / m_rc, 3) if m_rc else 0})
print("SRC_G1_1..14:", grp_stat(g1), "SRC_G2_15..28:", grp_stat(g2))
print("VM_DELTA:", {k: v1[k] - v0[k] for k in v0})
tot_w = 0.0
for b, mp in sorted(tgt.items(), key=lambda kv: kv[1]):
    _, _, _, w_ios, w_sec, w_ms, io_ms = [s1[b][i] - s0[b][i] for i in range(7)]
    w_mb = w_sec * 512 / dt / 1048576.0
    tot_w += w_mb
    arr = tel.get(mp, [])
    zpct = round(100.0 * sum(1 for x in arr if x[1] == 0) / len(arr), 0) if arr else -1
    bmb = round(sum(x[2] for x in arr) / len(arr), 1) if arr else -1
    print(f"TGT {mp}({b}): w_mb={w_mb:.1f} util={io_ms/(dt*10):.1f}% w_await={(w_ms/w_ios if w_ios else 0):.1f}ms zero_pend={zpct}% buf_mb={bmb}")
print("TOT_TGT_W_MBPS:", round(tot_w, 1))
```
