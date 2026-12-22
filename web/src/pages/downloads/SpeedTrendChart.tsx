import React from 'react';
import * as echarts from 'echarts';
import { Card } from 'antd';
import type { SpeedSamplePoint } from '../../stores/telemetryStore';
import type { DiskTelemetry } from '../../types/telemetry';

/** 实时速率折线图组件属性 */
export interface SpeedTrendChartProps {
  /** 最近 60 秒（120 点）采样历史 */
  history: SpeedSamplePoint[];
  /** 当前绑定磁盘列表（用于映射图例名称） */
  disks: DiskTelemetry[];
}

/** 基于 ECharts 的实时总写入速率与单盘速率折线图（含 400 MB/s 目标参考线） */
export const SpeedTrendChart: React.FC<SpeedTrendChartProps> = ({ history, disks }) => {
  const containerRef = React.useRef<HTMLDivElement | null>(null);
  const chartRef = React.useRef<echarts.ECharts | null>(null);

  React.useEffect(() => {
    if (!containerRef.current) return;
    const inst = echarts.init(containerRef.current);
    chartRef.current = inst;
    const onResize = () => inst.resize();
    window.addEventListener('resize', onResize);
    return () => {
      window.removeEventListener('resize', onResize);
      inst.dispose();
      chartRef.current = null;
    };
  }, []);

  React.useEffect(() => {
    const inst = chartRef.current;
    if (!inst) return;

    const labels = history.map((h) => h.label);
    const totalSeries: echarts.SeriesOption = {
      name: '总速率 (4s平滑)',
      type: 'line',
      showSymbol: false,
      smooth: false,
      lineStyle: { width: 2.5, color: '#1677ff' },
      areaStyle: { color: 'rgba(22, 119, 255, 0.10)' },
      data: history.map((h) => h.totalSpeed),
      markLine: {
        silent: true,
        symbol: 'none',
        lineStyle: { type: 'dashed', color: '#52c41a' },
        label: { formatter: 'USB3 目标 400 MB/s' },
        data: [{ yAxis: 400 }],
      },
    };

    const diskSeries: echarts.SeriesOption[] = disks.map((d) => ({
      name: d.label,
      type: 'line',
      showSymbol: false,
      smooth: false,
      lineStyle: { width: 1.5 },
      data: history.map((h) => h.diskSpeeds[d.disk_uuid] ?? 0),
    }));

    inst.setOption(
      {
        animation: false,
        tooltip: {
          trigger: 'axis',
          valueFormatter: (val: unknown): string => `${Number(val ?? 0).toFixed(1)} MB/s`,
        },
        legend: { top: 0, right: 8 },
        grid: { top: 32, left: 48, right: 18, bottom: 24 },
        xAxis: {
          type: 'category',
          boundaryGap: false,
          data: labels,
          axisLabel: { fontSize: 11 },
        },
        yAxis: {
          type: 'value',
          name: 'MB/s',
          min: 0,
          splitLine: { lineStyle: { color: '#f0f0f0' } },
        },
        series: [totalSeries, ...diskSeries],
      },
      true,
    );
  }, [history, disks]);

  return (
    <Card size="small" title="实时写入吞吐曲线（最近 60 秒 / 4s 滑动窗口平滑）">
      <div ref={containerRef} style={{ width: '100%', height: 210 }} />
    </Card>
  );
};
