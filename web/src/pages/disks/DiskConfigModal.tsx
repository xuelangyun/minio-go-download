import React from 'react';
import { Form, Input, InputNumber, Modal, Switch, message } from 'antd';
import { updateDisk } from '../../api/diskApi';
import type { RegisteredDiskView } from '../../types/disk';

/** 编辑磁盘配置弹窗属性 */
export interface DiskConfigModalProps {
  /** 待编辑磁盘（为 null 时关闭） */
  disk: RegisteredDiskView | null;
  /** 关闭回调 */
  onClose: () => void;
  /** 保存成功回调 */
  onSaved: () => void;
}

interface DiskConfigForm {
  label: string;
  data_subdir: string;
  reserve_gb: number;
  max_concurrency: number;
  enabled: boolean;
}

const GB_BYTES = 1024 * 1024 * 1024;

/** 修改单盘预留空间、并发写流数、数据子目录与启用开关的弹窗 */
export const DiskConfigModal: React.FC<DiskConfigModalProps> = ({ disk, onClose, onSaved }) => {
  const [form] = Form.useForm<DiskConfigForm>();
  const [saving, setSaving] = React.useState(false);

  React.useEffect(() => {
    if (disk) {
      form.setFieldsValue({
        label: disk.label,
        data_subdir: disk.data_subdir,
        reserve_gb: Number((disk.reserve_bytes / GB_BYTES).toFixed(2)),
        max_concurrency: disk.max_concurrency,
        enabled: disk.enabled,
      });
    }
  }, [disk, form]);

  const handleSave = async () => {
    if (!disk) return;
    const vals = await form.validateFields();
    setSaving(true);
    try {
      await updateDisk(disk.disk_uuid, {
        label: (vals.label ?? '').trim() || disk.label,
        data_subdir: (vals.data_subdir ?? '').trim() || 'minio_data',
        reserve_bytes: Math.round((vals.reserve_gb ?? 5) * GB_BYTES),
        max_concurrency: vals.max_concurrency ?? 4,
        enabled: Boolean(vals.enabled),
      });
      message.success('磁盘配置已保存并热更新到运行中的下载批次');
      onSaved();
      onClose();
    } catch (err) {
      message.error(err instanceof Error ? err.message : '更新磁盘配置失败');
    } finally {
      setSaving(false);
    }
  };

  return (
    <Modal
      title={disk ? `配置磁盘：${disk.label} (${disk.mount_point})` : '配置磁盘'}
      open={Boolean(disk)}
      confirmLoading={saving}
      onCancel={onClose}
      onOk={() => void handleSave()}
    >
      <Form form={form} layout="vertical">
        <Form.Item label="磁盘备注名" name="label" rules={[{ required: true, message: '请输入备注名' }]}>
          <Input />
        </Form.Item>
        <Form.Item label="盘内数据子目录" name="data_subdir" rules={[{ required: true }]}>
          <Input />
        </Form.Item>
        <Form.Item
          label="安全预留空间 (GB)"
          name="reserve_gb"
          extra="该盘剩余空间低于此水位时自动停止写入并溢出改派到其他健康盘（支持运行中热更新）。"
        >
          <InputNumber min={0} max={500} step={1} style={{ width: '100%' }} />
        </Form.Item>
        <Form.Item
          label="单盘大文件并发流数 (1~16)"
          name="max_concurrency"
          extra="控制该盘同时拉取的大文件（>= 分流阈值）流数，保存后立即热生效无需暂停批次。28 盘机械阵列场景 3 盘下载推荐 4~6。"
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
