import React from 'react';
import { Form, Input, Modal, Space, Typography } from 'antd';
import type { QuotaOptions } from '../../types/query';
import { BytesText } from '../../components/BytesText';
import { DurationText } from '../../components/DurationText';

/** 固化 SQLite 数据集清单弹窗属性 */
export interface SaveManifestModalProps {
  /** 是否打开 */
  open: boolean;
  /** 提交加载中 */
  submitting: boolean;
  /** 默认建议名称 */
  defaultName: string;
  /** 默认数据集类型 */
  datasetType: string;
  /** 当前配额 */
  quota: QuotaOptions;
  /** 预估条数 */
  estimatedRows: number;
  /** 预估大小 */
  estimatedBytes: number;
  /** 预估时长 */
  estimatedDuration: number;
  /** 取消回调 */
  onCancel: () => void;
  /** 确认固化回调 */
  onConfirm: (name: string, description: string) => void;
}

interface ManifestFormValues {
  name: string;
  description: string;
}

/** 将当前只读 SQL 结果流式固化为可 1:N 复用 SQLite 清单的弹窗 */
export const SaveManifestModal: React.FC<SaveManifestModalProps> = ({
  open,
  submitting,
  defaultName,
  datasetType,
  quota,
  estimatedRows,
  estimatedBytes,
  estimatedDuration,
  onCancel,
  onConfirm,
}) => {
  const [form] = Form.useForm<ManifestFormValues>();

  React.useEffect(() => {
    if (open) {
      form.setFieldsValue({
        name: defaultName,
        description: '',
      });
    }
  }, [open, defaultName, form]);

  return (
    <Modal
      title="固化为 SQLite 数据集清单（支持多批次反复烧录 SSD）"
      open={open}
      confirmLoading={submitting}
      okText="立即固化"
      onCancel={onCancel}
      onOk={async () => {
        const vals = await form.validateFields();
        onConfirm(vals.name.trim(), (vals.description ?? '').trim());
      }}
    >
      <div
        style={{
          background: '#fafafa',
          padding: 10,
          borderRadius: 6,
          marginBottom: 14,
          fontSize: 12,
        }}
      >
        <Space direction="vertical" size={4}>
          <div>
            预估范围：<strong className="tabular-nums">{estimatedRows.toLocaleString()}</strong> 条，
            <BytesText bytes={estimatedBytes} />，
            <DurationText seconds={estimatedDuration} />
          </div>
          <Typography.Text type="secondary">
            数据集标识：{datasetType || '自动识别'}；配额限制：
            {quota.max_total_bytes > 0 ? `容量 <= ${(quota.max_total_bytes / 1024 ** 3).toFixed(1)} GB` : '不限容量'} /
            {quota.max_total_duration_sec > 0 ? ` 时长 <= ${(quota.max_total_duration_sec / 3600).toFixed(1)} h` : ' 不限时长'} /
            {quota.max_row_count > 0 ? ` 条数 <= ${quota.max_row_count}` : ' 不限条数'}
          </Typography.Text>
        </Space>
      </div>

      <Form form={form} layout="vertical">
        <Form.Item
          label="清单名称"
          name="name"
          rules={[{ required: true, message: '请输入清单名称' }]}
        >
          <Input placeholder="例如：银河2.2_工业开关_500GB交付包" />
        </Form.Item>
        <Form.Item label="备注说明" name="description">
          <Input.TextArea rows={2} placeholder="记录筛选口径、交付对象或批次说明（可选）" />
        </Form.Item>
      </Form>
    </Modal>
  );
};
