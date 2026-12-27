import React from 'react';
import { Alert, Button, Modal, Space, Table, Tag, message } from 'antd';
import { PlusOutlined, ReloadOutlined } from '@ant-design/icons';
import type { ColumnsType } from 'antd/es/table';
import { registerDisk, scanVolumes } from '../../api/diskApi';
import { fetchSettings } from '../../api/settingsApi';
import type { DetectedVolume } from '../../types/disk';
import { BytesText } from '../../components/BytesText';

/** 扫描 OS 挂载卷弹窗属性 */
export interface DetectedVolumesModalProps {
  /** 是否打开 */
  open: boolean;
  /** 关闭回调 */
  onClose: () => void;
  /** 注册成功回调 */
  onRegistered: () => void;
}

const DEFAULT_RESERVE = 5 * 1024 * 1024 * 1024;

/** 生成稳定的一键注册默认备注名：Linux 跳过易变的 /dev/sdX 块设备路径，改用介质+挂载目录名 */
function buildDefaultDiskLabel(vol: DetectedVolume): string {
  const isHDD = vol.media_type === 'HDD';
  const prefix = isHDD ? 'HDD' : 'SSD';
  const existingLabel = (vol.identity?.label ?? '').trim();
  if (existingLabel && !existingLabel.startsWith('/dev/')) {
    return existingLabel;
  }
  const devName = (vol.device_name ?? '').trim();
  // Linux 的 device_name 是 /dev/sdX 等内核块设备名，重启/热插拔极易变化，不写入固定备注名
  if (devName && !devName.startsWith('/dev/')) {
    return `${devName} (${vol.mount_point})`;
  }
  const trimmedMount = vol.mount_point.replace(/[\\/]+$/, '');
  const segments = trimmedMount.split(/[\\/]/).filter(Boolean);
  const leaf = segments[segments.length - 1] || trimmedMount.replace(/[:\\/]/g, '');
  return `${prefix}-${leaf || 'disk'}`;
}

/** 实时扫描 Windows 盘符 / Linux 挂载点并一键注册（系统盘锁定置灰） */
export const DetectedVolumesModal: React.FC<DetectedVolumesModalProps> = ({
  open,
  onClose,
  onRegistered,
}) => {
  const [volumes, setVolumes] = React.useState<DetectedVolume[]>([]);
  const [loading, setLoading] = React.useState(false);
  const [submittingMount, setSubmittingMount] = React.useState('');
  const [defaultReserveBytes, setDefaultReserveBytes] = React.useState(DEFAULT_RESERVE);
  const [defaultConc, setDefaultConc] = React.useState(4);
  const [serialWriteMode, setSerialWriteMode] = React.useState('auto');

  const doScan = React.useCallback(async () => {
    setLoading(true);
    try {
      const list = await scanVolumes();
      setVolumes(list);
      const rebound = list.filter((v) => v.auto_rebound).length;
      if (rebound > 0) {
        message.info(`检测到 ${rebound} 块已注册 SSD 盘符/挂载点变化，已自动重绑`);
        onRegistered();
      }
    } catch (err) {
      message.error(err instanceof Error ? err.message : '扫描系统磁盘失败');
    } finally {
      setLoading(false);
    }
  }, [onRegistered]);

  React.useEffect(() => {
    if (open) {
      void doScan();
      void fetchSettings()
        .then((s) => {
          setDefaultReserveBytes(s.download_tuning.default_reserve_bytes ?? DEFAULT_RESERVE);
          setDefaultConc(s.download_tuning.default_disk_concurrency ?? 4);
          setSerialWriteMode(s.download_tuning.serial_write_mode || 'auto');
        })
        .catch(() => {
          // 读取失败时沿用内置默认值
        });
    }
  }, [open, doScan]);

  const handleQuickRegister = async (vol: DetectedVolume) => {
    setSubmittingMount(vol.mount_point);
    try {
      const isHDD = vol.media_type === 'HDD';
      const label = buildDefaultDiskLabel(vol);
      // 仅在显式关闭串行写缓冲时机械盘才退回单流，避免大内存缓冲池饿死断流
      const recommendedConc = isHDD && serialWriteMode === 'off' ? 1 : defaultConc;
      const registered = await registerDisk({
        mount_point: vol.mount_point,
        label,
        data_subdir: vol.identity?.data_subdir || 'minio_data',
        reserve_bytes: defaultReserveBytes,
        max_concurrency: recommendedConc,
        enabled: true,
        force_overwrite_identity: false,
      });
      const appliedItems = registered.write_tuning?.applied_list ?? [];
      const tuneSuffix =
        registered.write_tuning?.applied && appliedItems.length > 0
          ? ` · 已自动调优: ${appliedItems.join(', ')}`
          : '';
      message.success(`已注册磁盘 ${vol.mount_point}（${registered.max_concurrency} 路并发${tuneSuffix}）`, 5);
      onRegistered();
      await doScan();
    } catch (err) {
      message.error(err instanceof Error ? err.message : '注册磁盘失败');
    } finally {
      setSubmittingMount('');
    }
  };

  const columns: ColumnsType<DetectedVolume> = [
    { title: '挂载点 / 盘符', dataIndex: 'mount_point', key: 'mount_point', width: 130 },
    { title: '卷标 / 设备', dataIndex: 'device_name', key: 'device_name', width: 140, ellipsis: true },
    {
      title: '介质 / 文件系统',
      key: 'fs_media',
      width: 135,
      render: (_, v) => (
        <Space size={4} wrap>
          {v.media_type === 'HDD' ? (
            <Tag color="gold" style={{ marginInlineEnd: 0 }}>HDD</Tag>
          ) : v.media_type === 'SSD' ? (
            <Tag color="cyan" style={{ marginInlineEnd: 0 }}>SSD</Tag>
          ) : null}
          <span>{v.file_system || '-'}</span>
        </Space>
      ),
    },
    {
      title: '可用 / 总容量',
      key: 'cap',
      width: 170,
      render: (_, v) => (
        <span className="tabular-nums">
          <BytesText bytes={v.free_bytes} /> / <BytesText bytes={v.total_bytes} />
        </span>
      ),
    },
    {
      title: '状态与身份标识',
      key: 'status',
      render: (_, v) => (
        <Space wrap size={4}>
          {v.is_system_disk ? <Tag color="red">系统盘受保护</Tag> : null}
          {v.is_read_only ? <Tag color="orange">只读挂载</Tag> : null}
          {v.registered_uuid ? (
            <Tag color="green">已注册 ({v.registered_uuid.slice(0, 8)})</Tag>
          ) : v.identity ? (
            <Tag color="cyan">检测到历史身份文件 ({v.identity.label})</Tag>
          ) : !v.is_system_disk ? (
            <Tag>未注册</Tag>
          ) : null}
          {v.auto_rebound ? <Tag color="blue">已自动重绑</Tag> : null}
        </Space>
      ),
    },
    {
      title: '操作',
      key: 'action',
      width: 120,
      render: (_, v) => {
        const disabled = v.is_system_disk || v.is_read_only || Boolean(v.registered_uuid);
        return (
          <Button
            size="small"
            type="primary"
            icon={<PlusOutlined />}
            disabled={disabled}
            loading={submittingMount === v.mount_point}
            onClick={() => void handleQuickRegister(v)}
          >
            {v.registered_uuid ? '已注册' : v.is_system_disk ? '禁止选用' : '注册'}
          </Button>
        );
      },
    },
  ];

  return (
    <Modal
      title="扫描操作系统挂载卷"
      width={880}
      open={open}
      onCancel={onClose}
      footer={[
        <Button key="rescan" icon={<ReloadOutlined />} loading={loading} onClick={() => void doScan()}>
          重新扫描
        </Button>,
        <Button key="close" type="primary" onClick={onClose}>
          完成
        </Button>,
      ]}
    >
      <Alert
        type="info"
        showIcon
        style={{ marginBottom: 12 }}
        message="Windows 系统盘 (C:\) 与 Linux 系统分区 (/、/boot、/home 等) 默认锁定保护禁止注册；重插 SSD 盘符变化时系统将根据 .minio_dl_disk.json 自动重绑。"
      />
      <Table
        size="small"
        rowKey="mount_point"
        loading={loading}
        columns={columns}
        dataSource={volumes}
        pagination={false}
      />
    </Modal>
  );
};
