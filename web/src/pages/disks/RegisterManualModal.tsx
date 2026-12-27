import React from 'react';
import { Form, Input, InputNumber, Modal, Switch, message } from 'antd';
import { registerDisk } from '../../api/diskApi';
import { fetchSettings } from '../../api/settingsApi';

/** 手动添加目录路径弹窗属性 */
export interface RegisterManualModalProps {
  /** 是否打开 */
  open: boolean;
  /** 关闭回调 */
  onClose: () => void;
  /** 注册成功回调 */
  onRegistered: () => void;
}

interface ManualDiskForm {
  mount_point: string;
  label: string;
  data_subdir: string;
  reserve_gb: number;
  max_concurrency: number;
  enabled: boolean;
}

const GB_BYTES = 1024 * 1024 * 1024;

/** 手动输入挂载目录路径注册为下载目标盘的弹窗 */
export const RegisterManualModal: React.FC<RegisterManualModalProps> = ({
  open,
  onClose,
  onRegistered,
}) => {
  const [form] = Form.useForm<ManualDiskForm>();
  const [submitting, setSubmitting] = React.useState(false);

  React.useEffect(() => {
    if (open) {
      form.setFieldsValue({
        mount_point: '',
        label: '',
        data_subdir: 'minio_data',
        reserve_gb: 5,
        max_concurrency: 4,
        enabled: true,
      });
      void fetchSettings()
        .then((s) => {
          form.setFieldsValue({
            reserve_gb: Number((s.download_tuning.default_reserve_bytes / GB_BYTES).toFixed(2)),
            max_concurrency: s.download_tuning.default_disk_concurrency || 4,
          });
        })
        .catch(() => {
          // 忽略配置拉取失败，保留表单默认值
        });
    }
  }, [open, form]);

  const handleSubmit = async () => {
    const vals = await form.validateFields();
    setSubmitting(true);
    try {
      const mountPoint = (vals.mount_point ?? '').trim();
      const registered = await registerDisk({
        mount_point: mountPoint,
        label: (vals.label ?? '').trim() || mountPoint,
        data_subdir: (vals.data_subdir ?? '').trim() || 'minio_data',
        reserve_bytes: Math.round((vals.reserve_gb ?? 5) * GB_BYTES),
        max_concurrency: vals.max_concurrency ?? 4,
        enabled: Boolean(vals.enabled),
        force_overwrite_identity: false,
      });
      const appliedItems = registered.write_tuning?.applied_list ?? [];
      const tuneSuffix =
        registered.write_tuning?.applied && appliedItems.length > 0
          ? `，已自动调优: ${appliedItems.join(', ')}`
          : '';
      message.success(`手动目录已注册并写入身份文件${tuneSuffix}`, 5);
      onRegistered();
      onClose();
    } catch (err) {
      message.error(err instanceof Error ? err.message : '注册失败');
    } finally {
      setSubmitting(false);
    }
  };

  return (
    <Modal
      title="手动添加目录路径"
      open={open}
      confirmLoading={submitting}
      onCancel={onClose}
      onOk={() => void handleSubmit()}
    >
      <Form form={form} layout="vertical">
        <Form.Item
          label="目标盘符或挂载目录路径"
          name="mount_point"
          rules={[{ required: true, message: '请输入已存在的本地目录路径' }]}
        >
          <Input placeholder="Windows 如 E:\ 或 D:\ssd_mount；Linux 如 /mnt/ssd1" />
        </Form.Item>
        <Form.Item label="磁盘备注名" name="label" rules={[{ required: true, message: '请输入备注名称' }]}>
          <Input placeholder="例如：SSD-A (4T 交付盘)" />
        </Form.Item>
        <Form.Item label="盘内数据子目录" name="data_subdir">
          <Input placeholder="默认 minio_data" />
        </Form.Item>
        <Form.Item label="安全预留空间 (GB)" name="reserve_gb">
          <InputNumber min={0} max={500} style={{ width: '100%' }} />
        </Form.Item>
        <Form.Item
          label="单盘大文件并发流数 (1~16)"
          name="max_concurrency"
          extra="单盘同时拉取的大文件流数（默认 4，后续可在磁盘配置或监控页实时热调）。"
        >
          <InputNumber min={1} max={16} style={{ width: '100%' }} />
        </Form.Item>
        <Form.Item label="启用参与下载调度" name="enabled" valuePropName="checked">
          <Switch />
        </Form.Item>
      </Form>
    </Modal>
  );
};
